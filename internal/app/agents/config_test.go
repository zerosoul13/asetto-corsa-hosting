package agents_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/configapply"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

func (r *rig) hasConfig() func() bool {
	return func() bool { _, ok := r.svc.Config(r.id); return ok }
}

func (p *rawPeer) config(t *testing.T, c agent.Config) {
	t.Helper()
	p.send(t, agent.Frame{Type: agent.TypeConfig, Config: &c})
}

func sampleConfig(version string) agent.Config {
	return agent.Config{
		Match:   servercfg.Match{Name: "VanCity", Track: "magione", Cars: []string{"bmw_m3_e30"}, MaxClients: 18},
		Version: version, PasswordSet: true,
		Last: &agent.ConfigOutcome{Phase: "Restarted"},
	}
}

func TestConfigIsKeptAndTheLatestWins(t *testing.T) {
	r := newRig(t, agents.Options{})
	p := r.peer(t)
	p.config(t, sampleConfig("v1"))
	eventually(t, "config", r.hasConfig())
	p.config(t, sampleConfig("v2"))
	eventually(t, "latest config", func() bool { c, _ := r.svc.Config(r.id); return c.Version == "v2" })
	got, _ := r.svc.Config(r.id)
	if got.Match.Name != "VanCity" || !got.PasswordSet || got.AdminPasswordSet || got.Last.Phase != "Restarted" || got.ReportedAt.IsZero() {
		t.Fatalf("config = %+v", got)
	}
}

func TestConfigIsDroppedOnDisconnect(t *testing.T) {
	r := newRig(t, agents.Options{})
	p := r.peer(t)
	p.config(t, sampleConfig("v1"))
	eventually(t, "config", r.hasConfig())
	_ = p.conn.Close()
	eventually(t, "disconnect", func() bool { return !r.svc.Connected(r.id) })
	if _, ok := r.svc.Config(r.id); ok {
		t.Fatal("config survived the disconnect")
	}
	p2 := r.peer(t)
	p2.alive(t)
	if _, ok := r.svc.Config(r.id); ok {
		t.Fatal("a reconnect inherited the old config")
	}
}

func TestConfigIsBoundedOnReceipt(t *testing.T) {
	r := newRig(t, agents.Options{})
	p := r.peer(t)
	c := sampleConfig("v1")
	c.Last = &agent.ConfigOutcome{Phase: strings.Repeat("p", 600), Detail: strings.Repeat("é", 900)}
	p.config(t, c)
	eventually(t, "config", r.hasConfig())
	got, _ := r.svc.Config(r.id)
	if len(got.Last.Phase) > agent.MaxInventoryStringBytes || len(got.Last.Detail) > agent.MaxConfigDetailBytes {
		t.Fatalf("outcome not clipped: %d, %d bytes", len(got.Last.Phase), len(got.Last.Detail))
	}
}

func TestMalformedOrOversizedConfigIsIgnoredAndTheSessionLives(t *testing.T) {
	r := newRig(t, agents.Options{})
	p := r.peer(t)
	p.raw(t, `{"type":"config"}`)
	p.raw(t, `{"type":"config","config":"nope"}`)
	p.raw(t, `{"type":"config","config":{"version":"v","match":{"cars":[`+strings.Repeat(`"c",`, agent.MaxApplyCars)+`"c"]}}}`)
	p.raw(t, `{"type":"config","config":{"version":"`+strings.Repeat("v", agent.MaxVersionBytes+1)+`"}}`)
	p.alive(t)
	if _, ok := r.svc.Config(r.id); ok {
		t.Fatal("a malformed config frame was accepted")
	}
	p.config(t, sampleConfig("good"))
	eventually(t, "good config", r.hasConfig())
	p.raw(t, `{"type":"config","config":{"version":"bad","match":{"cars":[`+strings.Repeat(`"c",`, agent.MaxApplyCars)+`"c"]}}}`)
	p.alive(t)
	if got, _ := r.svc.Config(r.id); got.Version != "good" {
		t.Fatalf("a bad frame replaced the good config: %+v", got)
	}
}

func TestConfigLogsNeverEchoPasswordFields(t *testing.T) {
	logs := &syncBuf{}
	r := newRig(t, agents.Options{Log: slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))})
	p := r.peer(t)
	secret := strings.Repeat("pw", 6)
	p.raw(t, `{"type":"config","config":{"password":"`+secret+`"}}`)
	p.config(t, sampleConfig("v1"))
	eventually(t, "config", r.hasConfig())
	info, _ := r.svc.Config(r.id)
	if out := logs.String() + fmt.Sprintf("%v %+v", info, info); strings.Contains(out, secret) {
		t.Fatalf("a password reached the logs:\n%s", out)
	}
}

// hostdConfig is hostd's config source over a config directory, as cmd/hostd
// builds it.
func hostdConfig(dir string, applier *configapply.Applier) func() (agent.Config, bool) {
	return func() (agent.Config, bool) {
		server, version, err := servercfg.LoadVersioned(dir)
		if err != nil {
			return agent.Config{}, false
		}
		cfg := agent.Config{Match: server.Config().Match, Version: version}
		if rep := applier.Report(); rep.Phase != configapply.Idle {
			cfg.Last = &agent.ConfigOutcome{Phase: rep.Phase.String(), At: rep.At}
		}
		return cfg, true
	}
}

func TestApplyIfVersionOverTheRealChannel(t *testing.T) {
	r := newRig(t, agents.Options{})
	applier, dir := newTestApplier(t, r)
	r.connect(t, func(c *agent.Client) { c.Applier, c.Config = applier, hostdConfig(dir, applier) })
	eventually(t, "config", r.hasConfig())
	before, _ := r.svc.Config(r.id)
	if before.Version == "" || before.Match.Track != "magione" {
		t.Fatalf("config = %+v", before)
	}

	match := matchFromApplier(t, applier)
	res, err := r.svc.ApplyIfVersion(t.Context(), r.id, match, before.Version, true)
	if err != nil || !res.OK {
		t.Fatalf("apply = %+v, %v", res, err)
	}
	// The new config reaches appd ahead of the answer, with no polling.
	after, _ := r.svc.Config(r.id)
	if after.Version == before.Version || after.Match.Track != "monza" || after.Last == nil || after.Last.Phase != "Saved" {
		t.Fatalf("config right after the apply = %+v", after)
	}

	// The old version is stale now, and nothing is written.
	stale := match
	stale.Track = "imola"
	res, err = r.svc.ApplyIfVersion(t.Context(), r.id, stale, before.Version, true)
	if err != nil || res.OK || len(res.Problems) != 1 || res.Problems[0] != agent.StaleProblem {
		t.Fatalf("stale apply = %+v, %v; want the stale problem", res, err)
	}
	if server, loadErr := servercfg.Load(dir); loadErr != nil || server.Config().Track != "monza" {
		t.Fatalf("a stale apply changed the files: %v", loadErr)
	}

	// An apply with no base still works.
	if res, err = r.svc.Apply(t.Context(), r.id, stale); err != nil || !res.OK {
		t.Fatalf("apply without a base = %+v, %v", res, err)
	}
}

func TestEditOnTheHostReachesAppd(t *testing.T) {
	r := newRig(t, agents.Options{})
	applier, dir := newTestApplier(t, r)
	r.connect(t, func(c *agent.Client) { c.Applier, c.Config = applier, hostdConfig(dir, applier) })
	eventually(t, "config", r.hasConfig())
	before, _ := r.svc.Config(r.id)
	path := filepath.Join(dir, "server_cfg.ini")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(data, "; edited on the host\n"...), 0o600); err != nil {
		t.Fatal(err)
	}
	eventually(t, "new version", func() bool { c, _ := r.svc.Config(r.id); return c.Version != before.Version })
}

func TestApplyIfVersionRefusesAnOversizedBase(t *testing.T) {
	r := newRig(t, agents.Options{})
	applier, dir := newTestApplier(t, r)
	r.connect(t, func(c *agent.Client) { c.Applier, c.Config = applier, hostdConfig(dir, applier) })
	eventually(t, "config", r.hasConfig())
	_, err := r.svc.ApplyIfVersion(t.Context(), r.id, matchFromApplier(t, applier), strings.Repeat("v", agent.MaxVersionBytes+1), true)
	if !errors.Is(err, agents.ErrBadMatch) {
		t.Fatalf("err = %v, want ErrBadMatch", err)
	}
}

func TestInventoryLayoutIDsAreKeptAndBounded(t *testing.T) {
	r := newRig(t, agents.Options{})
	p := r.peer(t)
	long := strings.Repeat("é", 200)
	p.send(t, agent.Frame{Type: agent.TypeInventory, Batch: "b", Parts: 1, Tracks: []agent.InventoryTrack{{
		ID: "ks_vallelunga", Layouts: []string{"Club"},
		Configs: []agent.InventoryLayout{{ID: "club_circuit", Name: long, Pitboxes: 4}, {ID: "x", Pitboxes: -5}, {ID: "y", Pitboxes: 1 << 30}},
	}}})
	eventually(t, "inventory", func() bool { _, ok := r.svc.Inventory(r.id); return ok })
	inv, _ := r.svc.Inventory(r.id)
	got := inv.Tracks[0].Configs
	if len(got) != 3 || got[0].ID != "club_circuit" || got[0].Pitboxes != 4 || len(got[0].Name) > agent.MaxInventoryStringBytes || got[1].Pitboxes != 0 || got[2].Pitboxes > 1000 {
		t.Fatalf("configs = %+v", got)
	}

	tooMany := make([]agent.InventoryLayout, agent.MaxInventoryLayouts+1)
	p.send(t, agent.Frame{Type: agent.TypeInventory, Batch: "c", Parts: 1, Tracks: []agent.InventoryTrack{{ID: "t", Configs: tooMany}}})
	p.alive(t)
	if again, _ := r.svc.Inventory(r.id); len(again.Tracks) != 1 || again.Tracks[0].ID != "ks_vallelunga" {
		t.Fatalf("an inventory with too many layouts replaced the good one: %+v", again.Tracks)
	}
}

func TestConfigWithUnknownFieldsIsKeptForForwardCompatibility(t *testing.T) {
	r := newRig(t, agents.Options{})
	p := r.peer(t)
	p.raw(t, `{"type":"config","config":{"version":"v9","from_the_future":{"a":1},"match":{"name":"N","track":"t"}}}`)
	eventually(t, "config", r.hasConfig())
	if got, _ := r.svc.Config(r.id); got.Version != "v9" || got.Match.Name != "N" {
		t.Fatalf("config = %+v", got)
	}
}

func TestInventoryLayoutIDsWithASlashAreRejected(t *testing.T) {
	r := newRig(t, agents.Options{})
	p := r.peer(t)
	p.send(t, agent.Frame{Type: agent.TypeInventory, Batch: "b", Parts: 1, Tracks: []agent.InventoryTrack{
		{ID: "ok", Configs: []agent.InventoryLayout{{ID: "good"}, {ID: "../evil"}, {ID: "a/b"}}},
		{ID: "has/slash", Configs: []agent.InventoryLayout{{ID: "x"}}},
	}})
	eventually(t, "inventory", func() bool { _, ok := r.svc.Inventory(r.id); return ok })
	inv, _ := r.svc.Inventory(r.id)
	if got := inv.Tracks[0].Configs; len(got) != 1 || got[0].ID != "good" {
		t.Fatalf("configs = %+v; layout ids with / must be dropped", got)
	}
	if len(inv.Tracks[1].Configs) != 0 {
		t.Fatalf("a track id with / kept its layouts: %+v", inv.Tracks[1].Configs)
	}
}

type settleCall struct {
	id, version string
	failed      bool
}

type fakeSettler struct {
	mu    sync.Mutex
	calls []settleCall
}

func (f *fakeSettler) SettleConfigVersion(_ context.Context, id, version string, failed bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, settleCall{id, version, failed})
	return nil
}

func (f *fakeSettler) got() []settleCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]settleCall(nil), f.calls...)
}

func TestFinishedApplyFramesSettleTheirVersionAndOthersDoNot(t *testing.T) {
	st := &fakeSettler{}
	r := newRig(t, agents.Options{OnConfig: agents.SettleVersions(t.Context(), slog.New(slog.DiscardHandler), st)})
	p := r.peer(t)
	for _, step := range []struct{ version, phase string }{
		{"v1", "Restarting"}, {"v1", "NotApplied"}, {"v2", "Restarted"}, {"v3", "RestartFailed"}, {"v4", "Saved"},
	} {
		c := sampleConfig(step.version)
		c.Last = &agent.ConfigOutcome{Phase: step.phase}
		p.config(t, c)
	}
	none := sampleConfig("v5")
	none.Last = nil
	p.config(t, none)
	eventually(t, "last frame", func() bool { c, _ := r.svc.Config(r.id); return c.Version == "v5" })
	want := []settleCall{{r.id, "v2", false}, {r.id, "v3", true}, {r.id, "v4", false}}
	if got := st.got(); !slices.Equal(got, want) {
		t.Fatalf("settled %+v, want %+v", got, want)
	}
}
