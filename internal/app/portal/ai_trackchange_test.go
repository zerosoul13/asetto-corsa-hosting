package portal_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/configapply"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/extracfg"
	lc "github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle/lifecycletest"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

// aiHost is a hostd with a real config applier and an AI capability that a
// copy changes, the way aidetect.Copy invalidates the detector.
type aiHost struct {
	t       *testing.T
	dir     string
	applier *configapply.Applier
	mu      sync.Mutex
	cap     agent.AICapability
}

func newAIHost(t *testing.T, capability agent.AICapability) *aiHost {
	t.Helper()
	dir, _ := configDir(t)
	h := &aiHost{t: t, dir: dir, cap: capability}
	data, err := os.ReadFile(filepath.Join("..", "..", "extracfg", "testdata", "extra_cfg.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "extra_cfg.yml"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	sup := lc.New(lifecycletest.NewAdapter(t), slog.New(slog.DiscardHandler), time.Now)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { sup.Run(ctx); close(done) }()
	h.applier = configapply.New(ctx, sup, configapply.Options{
		Dir: dir, Skin: func(m string) string { return m + "_skin" },
		ParseExtra: configapply.ParseExtraFile, AICheck: h.check,
	})
	t.Cleanup(func() { cancel(); h.applier.Wait(); <-done })
	return h
}

// check is hostd's aiCheck over the capability.
func (h *aiHost) check(track, layout string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, l := range h.cap.Layouts {
		if l.Track == track && l.Layout == layout && l.Server {
			return ""
		}
	}
	return "This layout has no AI line on the server"
}

func (h *aiHost) apply(m servercfg.Match) (agents.Result, error) {
	problems, err := h.applier.Apply(context.Background(), m)
	switch {
	case err != nil:
		return agents.Result{}, err
	case len(problems) > 0:
		return agents.Result{Outcome: "Rejected", Problems: problems}, nil
	}
	return agents.Result{OK: true, Outcome: "Applied"}, nil
}

func (h *aiHost) copyAI(track, layout string) (agents.Result, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i, l := range h.cap.Layouts {
		if l.Track == track && l.Layout == layout && l.Game {
			h.cap.Layouts[i].Server = true
			return agents.Result{OK: true}, nil
		}
	}
	return agents.Result{Error: "no AI line to copy"}, nil
}

func (h *aiHost) enableAI() bool {
	h.t.Helper()
	data, err := os.ReadFile(filepath.Join(h.dir, "extra_cfg.yml"))
	if err != nil {
		h.t.Fatal(err)
	}
	f, err := extracfg.Parse(data)
	if err != nil {
		h.t.Fatal(err)
	}
	v, _ := f.Get("EnableAi")
	on, _ := v.AsBool()
	return on
}

// lagunaCapability is the owner's server: Magione's AI line is on the server,
// Laguna Seca's only in the game install, Vallelunga's nowhere.
func lagunaCapability() agent.AICapability {
	return agent.AICapability{
		Available: true, ServerVersion: "0.0.54", Plugin: "RubberbandPlugin",
		Layouts: []agent.AILayout{
			{Track: "magione", Server: true, Game: true},
			{Track: "ks_laguna_seca", Game: true},
			{Track: "ks_vallelunga", Layout: "club_circuit"},
		},
	}
}

// lagunaEnv is a portal on the owner's server, running Magione without AI.
func lagunaEnv(t *testing.T, capability agent.AICapability) *serversEnv {
	t.Helper()
	e := configEnv(t, false, "Stopped")
	inv := configInventory()
	inv.Tracks = append(inv.Tracks, agent.InventoryTrack{
		ID: "ks_laguna_seca", Name: "Laguna Seca", Origin: agent.OriginKunos, Layouts: []string{"Laguna Seca"},
		Configs: []agent.InventoryLayout{{Name: "Laguna Seca", Pitboxes: 24}},
	})
	e.channel.reportInventory("srv-1", inv)
	e.channel.reportAI("srv-1", capability)
	return e
}

// lagunaForm is the owner's post: Laguna Seca, 18 players and AI ticked.
func lagunaForm(track string) url.Values {
	f := aiForm(track)
	f.Set("max_clients", "18")
	f.Set("ai_slots", "6")
	f.Set("ai_difficulty", "Medium")
	return f
}

// The owner's report: AI ticked on a track whose AI line is only in the game
// install. The apply copies the line first, so AI is switched on with it.
func TestAIOnATrackWhoseLineIsOnlyInTheGameInstallCopiesItAndEnablesAI(t *testing.T) {
	e := lagunaEnv(t, lagunaCapability())
	host := newAIHost(t, lagunaCapability())
	e.channel.host = host
	rec := e.post(configURL, lagunaForm("ks_laguna_seca"), nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("apply = %d: %s", rec.Code, rec.Body)
	}
	copies := e.channel.copiesSent()
	if len(copies) != 1 || copies[0].Track != "ks_laguna_seca" || copies[0].Layout != "" {
		t.Fatalf("copies = %+v, want Laguna Seca's line copied", copies)
	}
	if !host.enableAI() {
		t.Fatal("extra_cfg.yml has EnableAi off after an apply with AI")
	}
}

// With no AI line anywhere the portal refuses before hostd, naming the track.
func TestAIOnATrackWithNoLineAnywhereIsRefusedWithTheReason(t *testing.T) {
	e := lagunaEnv(t, lagunaCapability())
	form := lagunaForm("ks_vallelunga/club_circuit")
	form.Set("max_clients", "2")
	form.Set("ai_slots", "2")
	rec := e.post(configURL, form, nil)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("POST = %d, want 422", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"Not applied. Fix the problems below",
		"Vallelunga · Club has no AI line on the server or in your game install, so AI cars cannot race there.",
		`href="#config-ai-title"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if len(e.channel.applied()) != 0 || len(e.channel.copiesSent()) != 0 {
		t.Fatal("a refused AI setup reached hostd")
	}
}

// A copy hostd refuses stops the apply: AI is never sent to a layout without a line.
func TestAIApplyStopsWhenTheCopyIsRefused(t *testing.T) {
	e := lagunaEnv(t, lagunaCapability())
	e.channel.answer(agents.Result{Outcome: "Rejected", Problems: []string{"No AI line for this layout in the game install."}}, nil)
	rec := e.post(configURL, lagunaForm("ks_laguna_seca"), nil)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "No AI line for this layout in the game install.") {
		t.Fatalf("POST = %d, want 422 with hostd's reason", rec.Code)
	}
	if len(e.channel.applied()) != 0 {
		t.Fatal("the match was sent after the copy failed")
	}
}

// A channel error on the copy is reported like any copy error, and nothing is applied.
func TestAIApplyStopsWhenTheCopyCannotBeSent(t *testing.T) {
	e := lagunaEnv(t, lagunaCapability())
	e.channel.answer(agents.Result{}, agents.ErrBusy)
	rec := e.post(configURL, lagunaForm("ks_laguna_seca"), nil)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "Busy: another command is still running.") {
		t.Fatalf("POST = %d, want 409 busy", rec.Code)
	}
	if len(e.channel.applied()) != 0 {
		t.Fatal("the match was sent after the copy failed")
	}
}

// A layout whose line is on the server is applied without a copy, and AI off
// never asks for one.
func TestNoCopyWhenTheServerHasTheLineOrAIIsOff(t *testing.T) {
	e := lagunaEnv(t, lagunaCapability())
	if rec := e.post(configURL, lagunaForm("magione"), nil); rec.Code != http.StatusUnprocessableEntity && rec.Code != http.StatusSeeOther {
		t.Fatalf("magione apply = %d", rec.Code)
	}
	off := configForm("ks_laguna_seca")
	off.Set("ai_form", "1")
	if rec := e.post(configURL, off, nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("AI off apply = %d: %s", rec.Code, rec.Body)
	}
	if copies := e.channel.copiesSent(); len(copies) != 0 {
		t.Fatalf("copies = %+v, want none", copies)
	}
}

// After a re-render the pit box hint and the AI controls are for the track
// the form chose, not the one the server runs.
func TestAIHintFollowsTheTrackInTheFormAfterARerender(t *testing.T) {
	e := lagunaEnv(t, lagunaCapability())
	form := lagunaForm("ks_laguna_seca")
	form.Set("name", "")
	rec := e.post(configURL, form, nil)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("POST = %d, want 422", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"Laguna Seca has 24 pit boxes. With 18 players, 6 are left for AI cars.",
		"This layout has no AI line on the server.",
		"Copy AI line from your game install",
		`name="ai_on" checked`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("re-rendered page lacks %q", want)
		}
	}
}
