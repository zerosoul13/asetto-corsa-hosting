package configapply_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/configapply"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/extracfg"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

// aiEnv is an env with extra_cfg.yml in place and AI available on every layout.
func aiEnv(t *testing.T, check configapply.AICheck) *env {
	t.Helper()
	e := newEnv(t, configapply.Options{ParseExtra: configapply.ParseExtraFile, AICheck: check})
	data, err := os.ReadFile(filepath.Join("..", "extracfg", "testdata", "extra_cfg.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(e.dir, "extra_cfg.yml"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	return e
}

func available(string, string) string { return "" }

func (e *env) extra() *extracfg.File {
	e.t.Helper()
	f, err := extracfg.Parse(e.read("extra_cfg.yml"))
	if err != nil {
		e.t.Fatal(err)
	}
	return f
}

func (e *env) withAI(ai *servercfg.AISetup) servercfg.Match {
	e.t.Helper()
	m, err := e.applier.Current()
	if err != nil {
		e.t.Fatal(err)
	}
	m.AI = ai
	return m
}

func TestApplyWithAIWritesEntryListAndExtraCfg(t *testing.T) {
	e := aiEnv(t, available)
	before := e.read("entry_list.ini")
	e.apply(e.withAI(&servercfg.AISetup{Slots: 3, Difficulty: "Hard", Overtaking: true}))

	if got := strings.Count(string(e.read("entry_list.ini")), "AI=fixed"); got != 3 {
		t.Fatalf("AI=fixed slots = %d, want 3\n%s", got, e.read("entry_list.ini"))
	}
	f := e.extra()
	if v, _ := f.Get("EnableAi"); !asBool(v) {
		t.Fatal("EnableAi is not true")
	}
	if plugins, _ := f.GetList("EnablePlugins"); strings.Join(plugins, ",") != "RubberbandPlugin" {
		t.Fatalf("EnablePlugins = %v", plugins)
	}
	if v, err := f.Get("AiParams.MaxSpeedKph"); err != nil || !asInt(v, 160) {
		t.Fatalf("AiParams.MaxSpeedKph = %+v, %v; want the race value", v, err)
	}
	doc, err := f.PluginDoc("!RubberbandConfiguration")
	if err != nil {
		t.Fatalf("plugin document: %v", err)
	}
	for _, want := range []string{"Difficulty: Hard", "SmartOvertaking: true", "AdjustCarPhysics: true", "Mode: Nearest"} {
		if !strings.Contains(doc, want) {
			t.Errorf("plugin document lacks %q:\n%s", want, doc)
		}
	}
	if bytes.Equal(before, e.read("entry_list.ini")) {
		t.Fatal("entry_list.ini did not change")
	}
	got, err := e.applier.Current()
	if err != nil || got.AI == nil || *got.AI != (servercfg.AISetup{Slots: 3, Difficulty: "Hard", Overtaking: true}) {
		t.Fatalf("Current().AI = %+v, %v", got.AI, err)
	}
	if got.MaxClients != e.withAI(nil).MaxClients {
		t.Fatalf("players changed: %d", got.MaxClients)
	}
}

func asBool(v extracfg.Value) bool { b, _ := v.AsBool(); return b }
func asInt(v extracfg.Value, want int) bool {
	n, ok := v.AsInt()
	return ok && n == want
}

func TestAIOffRevertsAIAndKeepsOtherPlugins(t *testing.T) {
	e := aiEnv(t, available)
	f := e.extra()
	if err := f.SetList("EnablePlugins", []string{"OtherPlugin"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.dir, "extra_cfg.yml"), f.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	e.apply(e.withAI(&servercfg.AISetup{Slots: 2, Difficulty: "Easy"}))
	if plugins, _ := e.extra().GetList("EnablePlugins"); strings.Join(plugins, ",") != "OtherPlugin,RubberbandPlugin" {
		t.Fatalf("plugins with AI = %v", plugins)
	}
	e.apply(e.withAI(nil))

	f = e.extra()
	if v, _ := f.Get("EnableAi"); asBool(v) {
		t.Fatal("EnableAi still true")
	}
	if plugins, _ := f.GetList("EnablePlugins"); strings.Join(plugins, ",") != "OtherPlugin" {
		t.Fatalf("plugins after AI off = %v", plugins)
	}
	if strings.Contains(string(e.read("entry_list.ini")), "AI=fixed") {
		t.Fatal("AI slots are still in entry_list.ini")
	}
	if got, _ := e.applier.Current(); got.AI != nil {
		t.Fatalf("Current().AI = %+v, want nil", got.AI)
	}
}

func TestAIRefusedWritesNothing(t *testing.T) {
	for name, check := range map[string]configapply.AICheck{
		"no check":          nil,
		"plugin missing":    func(string, string) string { return "RubberbandPlugin is not installed." },
		"layout without AI": func(string, string) string { return "This layout has no AI line on the server." },
	} {
		t.Run(name, func(t *testing.T) {
			e := aiEnv(t, check)
			entry, extra := e.read("entry_list.ini"), e.read("extra_cfg.yml")
			problems, err := e.applier.Apply(t.Context(), e.withAI(&servercfg.AISetup{Slots: 2, Difficulty: "Hard"}))
			if err != nil || len(problems) != 1 {
				t.Fatalf("problems = %v, err = %v; want one problem", problems, err)
			}
			if check != nil && !strings.Contains(problems[0], check("", "")[:10]) {
				t.Fatalf("problem = %q", problems[0])
			}
			if !bytes.Equal(entry, e.read("entry_list.ini")) || !bytes.Equal(extra, e.read("extra_cfg.yml")) {
				t.Fatal("a refused apply wrote files")
			}
			if _, err = os.Stat(filepath.Join(e.dir, "extra_cfg.yml.bak")); err == nil {
				t.Fatal("a refused apply left a backup")
			}
		})
	}
}

func TestAIChangeOfDifficultyAloneIsAChangeAndSameSetupIsNot(t *testing.T) {
	e := aiEnv(t, available)
	e.apply(e.withAI(&servercfg.AISetup{Slots: 2, Difficulty: "Easy"}))
	if _, err := e.applier.Apply(t.Context(), e.withAI(&servercfg.AISetup{Slots: 2, Difficulty: "Easy"})); !errors.Is(err, configapply.ErrNoChanges) {
		t.Fatalf("same setup: err = %v, want ErrNoChanges", err)
	}
	e.apply(e.withAI(&servercfg.AISetup{Slots: 2, Difficulty: "Expert"}))
	if doc, _ := e.extra().PluginDoc("!RubberbandConfiguration"); !strings.Contains(doc, "Difficulty: Expert") {
		t.Fatalf("difficulty not updated:\n%s", doc)
	}
}

func TestRestoreBringsBackExtraCfgToo(t *testing.T) {
	e := aiEnv(t, available)
	original := e.read("extra_cfg.yml")
	e.apply(e.withAI(&servercfg.AISetup{Slots: 2, Difficulty: "Hard"}))
	if bytes.Equal(original, e.read("extra_cfg.yml")) {
		t.Fatal("AI on did not change extra_cfg.yml")
	}
	if err := e.applier.Restore(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(original, e.read("extra_cfg.yml")) {
		t.Fatal("Restore did not put extra_cfg.yml back")
	}
	if strings.Contains(string(e.read("entry_list.ini")), "AI=fixed") {
		t.Fatal("Restore left AI slots")
	}
}

func TestAIApplyKeepsTheRestartGuard(t *testing.T) {
	e := aiEnv(t, available)
	e.running()
	_, err := e.applier.ApplyWith(t.Context(), e.withAI(&servercfg.AISetup{Slots: 2, Difficulty: "Hard"}), configapply.ApplyOptions{NoRestart: true})
	if !errors.Is(err, configapply.ErrWouldRestart) {
		t.Fatalf("err = %v, want ErrWouldRestart", err)
	}
	if strings.Contains(string(e.read("entry_list.ini")), "AI=fixed") {
		t.Fatal("a refused restart wrote files")
	}
}

func TestUnchangedAIIsNotRefusedWhenTheCapabilityIsGone(t *testing.T) {
	ok := true
	e := aiEnv(t, func(string, string) string {
		if ok {
			return ""
		}
		return "RubberbandPlugin not installed"
	})
	e.apply(e.withAI(&servercfg.AISetup{Slots: 2, Difficulty: "Hard"}))
	ok = false
	m := e.withAI(&servercfg.AISetup{Slots: 2, Difficulty: "Hard"})
	m.Name = "Renamed"
	e.apply(m) // AI is unchanged: only the name moves
	if got, _ := e.applier.Current(); got.Name != "Renamed" || got.AI == nil {
		t.Fatalf("Current() = %+v", got)
	}
	if problems, err := e.applier.Apply(t.Context(), e.withAI(&servercfg.AISetup{Slots: 3, Difficulty: "Hard"})); len(problems) != 1 {
		t.Fatalf("changing AI without the capability: problems = %v, err = %v", problems, err)
	}
}

func TestADifficultyOnlyChangeMakesAnOlderBaseStale(t *testing.T) {
	e := aiEnv(t, available)
	e.apply(e.withAI(&servercfg.AISetup{Slots: 2, Difficulty: "Easy"}))
	base, err := servercfg.Version(e.dir)
	if err != nil {
		t.Fatal(err)
	}
	// A applies from base: Hard.
	if _, err = e.applier.ApplyIfVersion(t.Context(), e.withAI(&servercfg.AISetup{Slots: 2, Difficulty: "Hard"}), base); err != nil {
		t.Fatalf("A: %v", err)
	}
	// B read the same base and applies later: refused as stale, nothing written.
	after := e.read("extra_cfg.yml")
	_, err = e.applier.ApplyIfVersion(t.Context(), e.withAI(&servercfg.AISetup{Slots: 2, Difficulty: "Expert"}), base)
	if !errors.Is(err, configapply.ErrStale) || !bytes.Equal(after, e.read("extra_cfg.yml")) {
		t.Fatalf("B: err = %v, want ErrStale and no write", err)
	}
}

func TestAMissingExtraCfgDoesNotChangeTheVersionOrBlockAnApply(t *testing.T) {
	e := newEnv(t, configapply.Options{ParseExtra: configapply.ParseExtraFile, AICheck: available})
	before, _ := servercfg.Version(e.dir)
	m := e.match("imola")
	e.apply(m)
	if after, _ := servercfg.Version(e.dir); after == before {
		t.Fatal("the apply changed nothing")
	}
	if _, err := os.Stat(filepath.Join(e.dir, "extra_cfg.yml")); err == nil {
		t.Fatal("a non-AI apply created extra_cfg.yml")
	}
}

func TestHandMadeAISlotsSurviveAndRefuseOurAI(t *testing.T) {
	e := aiEnv(t, available)
	entries := string(e.read("entry_list.ini")) + "\n[CAR_18]\nMODEL=bmw_m3_e30\nSKIN=x\nAI=fixed\n\n"
	if err := os.WriteFile(filepath.Join(e.dir, "entry_list.ini"), []byte(entries), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := strings.Replace(string(e.read("server_cfg.ini")), "MAX_CLIENTS=18", "MAX_CLIENTS=19", 1)
	if err := os.WriteFile(filepath.Join(e.dir, "server_cfg.ini"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := e.applier.Current()
	if err != nil || m.AI != nil || m.MaxClients != 18 {
		t.Fatalf("Current = AI %+v players %d, %v; want no AI, 18 players", m.AI, m.MaxClients, err)
	}
	problems, err := e.applier.Apply(t.Context(), e.withAI(&servercfg.AISetup{Slots: 2, Difficulty: "Hard"}))
	if err != nil || len(problems) != 1 || problems[0] != servercfg.ForeignAIProblem {
		t.Fatalf("problems = %v, err = %v; want the hand-made refusal", problems, err)
	}
	m.Name = "Renamed"
	e.apply(m)
	got := string(e.read("entry_list.ini"))
	if strings.Count(got, "AI=fixed") != 1 {
		t.Fatalf("hand-made slot lost:\n%s", got)
	}
	if !strings.Contains(string(e.read("server_cfg.ini")), "MAX_CLIENTS=19") {
		t.Fatal("MAX_CLIENTS no longer counts the hand-made slot")
	}
}

func TestMovingAIToALayoutWithoutALineIsRefused(t *testing.T) {
	e := aiEnv(t, func(track, _ string) string {
		if track == "magione" {
			return ""
		}
		return "This layout has no AI line on the server"
	})
	m := e.match("magione")
	m.AI = &servercfg.AISetup{Slots: 2, Difficulty: "Hard"}
	e.apply(m)
	moved := e.match("imola")
	moved.AI = &servercfg.AISetup{Slots: 2, Difficulty: "Hard"}
	problems, err := e.applier.Apply(t.Context(), moved)
	if err != nil || len(problems) != 1 || problems[0] != "This layout has no AI line on the server" {
		t.Fatalf("problems = %v, err = %v", problems, err)
	}
	if e.track() != "magione" {
		t.Fatal("a refused move wrote the track")
	}
}

func TestAIIsRefusedWithoutAnExtraCfgAndNeverCreatesOne(t *testing.T) {
	e := newEnv(t, configapply.Options{ParseExtra: configapply.ParseExtraFile, AICheck: available})
	problems, err := e.applier.Apply(t.Context(), e.withAI(&servercfg.AISetup{Slots: 2, Difficulty: "Hard"}))
	if err != nil || len(problems) != 1 || !strings.Contains(problems[0], "extra_cfg.yml was not found") {
		t.Fatalf("problems = %v, err = %v", problems, err)
	}
	if _, err = os.Stat(filepath.Join(e.dir, "extra_cfg.yml")); err == nil {
		t.Fatal("a refused apply created extra_cfg.yml")
	}
}

func TestSetPluginScalarWritesEachScalarKindAndRefusesTheRest(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "extracfg", "testdata", "extra_cfg.yml"))
	if err != nil {
		t.Fatal(err)
	}
	editor, err := configapply.ParseExtraFile(data)
	if err != nil {
		t.Fatal(err)
	}
	for key, v := range map[string]any{"B": true, "I": 7, "F": 1.5, "S": "text"} {
		if err = editor.SetPluginScalar("!RubberbandConfiguration", key, v); err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		if got, ok := editor.PluginScalar("!RubberbandConfiguration", key); !ok || got == "" {
			t.Errorf("%s was not written", key)
		}
	}
	if err = editor.SetPluginScalar("!RubberbandConfiguration", "X", []int{1}); err == nil || !strings.Contains(err.Error(), "unsupported plugin value") {
		t.Fatalf("a slice was accepted: %v", err)
	}
}
