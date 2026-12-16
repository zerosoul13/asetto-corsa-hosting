package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/configapply"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/content"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

const entryCfg = "[CAR_0]\nMODEL=abarth500\nSKIN=red\n"

// configDirWith writes a config whose passwords are built at run time, so no
// password literal sits in the source.
func configDirWith(t *testing.T, password, admin string) (dir, cfgPath string) {
	t.Helper()
	cfg := "[SERVER]\nNAME=Friday night\nTRACK=monza\nCARS=abarth500\nMAX_CLIENTS=1\nTCP_PORT=9601\nUDP_PORT=9602\nHTTP_PORT=8082\n" +
		iniLine("PASSWORD", password) + iniLine("ADMIN_PASSWORD", admin) + "\n[RACE]\nNAME=Race\nLAPS=3\nTIME=0\nWAIT_TIME=60\n"
	dir = t.TempDir()
	cfgPath = filepath.Join(dir, "server_cfg.ini")
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "entry_list.ini"), []byte(entryCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, cfgPath
}

func TestConfigSourceReportsFlagsNeverPasswords(t *testing.T) {
	password, admin := strings.Repeat("pw", 6), strings.Repeat("ad", 6)
	dir, path := configDirWith(t, password, admin)
	applier := configapply.New(t.Context(), hostdSupervisor(t), configapply.Options{Dir: dir})
	cfg, ok := newConfigSource(path, applier)()
	if !ok {
		t.Fatal("the config was not reported")
	}
	if !cfg.PasswordSet || !cfg.AdminPasswordSet {
		t.Fatalf("flags = %t, %t; want both set", cfg.PasswordSet, cfg.AdminPasswordSet)
	}
	if want, _ := servercfg.Version(dir); cfg.Version != want {
		t.Fatalf("version = %q, want %q", cfg.Version, want)
	}
	if cfg.Match.Name != "Friday night" || cfg.Match.Track != "monza" || cfg.Match.Race == nil || cfg.Match.Race.Laps != 3 {
		t.Fatalf("match = %+v", cfg.Match)
	}
	var wire bytes.Buffer
	if err := agent.NewCodec(nil, &wire).Write(agent.Frame{Type: agent.TypeConfig, Config: &cfg}); err != nil {
		t.Fatal(err)
	}
	out := wire.String() + fmt.Sprintf("%v %+v %#v", cfg, cfg, cfg)
	for _, secret := range []string{password, admin} {
		if strings.Contains(out, secret) {
			t.Fatalf("a password reached the config frame or its formatting: %s", out)
		}
	}
	for _, key := range []string{"password", "admin_password"} {
		var raw map[string]any
		_ = json.Unmarshal(bytes.TrimSpace(wire.Bytes()), &raw)
		if _, has := raw["config"].(map[string]any)[key]; has {
			t.Errorf("the frame has a %q field", key)
		}
	}
}

func TestConfigSourceFlagsAreFalseWithoutPasswords(t *testing.T) {
	dir, path := configDirWith(t, "", "")
	applier := configapply.New(t.Context(), hostdSupervisor(t), configapply.Options{Dir: dir})
	cfg, ok := newConfigSource(path, applier)()
	if !ok || cfg.PasswordSet || cfg.AdminPasswordSet {
		t.Fatalf("config = %+v, %t", cfg, ok)
	}
}

func TestConfigSourceFollowsTheFilesAndTheLastApply(t *testing.T) {
	dir, path := configDirWith(t, "", "")
	applier := configapply.New(t.Context(), hostdSupervisor(t), configapply.Options{Dir: dir, Skin: func(string) string { return "s" }})
	source := newConfigSource(path, applier)
	first, _ := source()
	if first.Last != nil {
		t.Fatalf("a hostd that never applied reports an outcome: %+v", first.Last)
	}
	m := first.Match
	m.Track = "imola"
	if problems, err := applier.Apply(t.Context(), m); err != nil || len(problems) != 0 {
		t.Fatalf("apply = %v, %v", problems, err)
	}
	second, ok := source()
	if !ok || second.Version == first.Version || second.Match.Track != "imola" || second.Last == nil || second.Last.Phase != "Saved" {
		t.Fatalf("after the apply: %+v, %t", second, ok)
	}
}

func TestConfigSourceIsOffOrFalseWhenItCannotRead(t *testing.T) {
	dir, path := configDirWith(t, "", "")
	applier := configapply.New(t.Context(), hostdSupervisor(t), configapply.Options{Dir: dir})
	if newConfigSource("", applier) != nil || newConfigSource(path, nil) != nil {
		t.Fatal("a hostd with no server config or no applier must report none")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, ok := newConfigSource(path, applier)(); ok {
		t.Fatal("an unreadable config was reported")
	}
}

func TestConfigSourceRefusesAMatchTheChannelCannotCarry(t *testing.T) {
	dir, path := configDirWith(t, "", "")
	cfg, _ := os.ReadFile(path)
	cars := make([]string, agent.MaxApplyCars+1)
	for i := range cars {
		cars[i] = fmt.Sprintf("car%d", i)
	}
	cfg = bytes.Replace(cfg, []byte("CARS=abarth500"), []byte("CARS="+strings.Join(cars, ";")), 1)
	if err := os.WriteFile(path, cfg, 0o600); err != nil {
		t.Fatal(err)
	}
	applier := configapply.New(t.Context(), hostdSupervisor(t), configapply.Options{Dir: dir})
	if _, ok := newConfigSource(path, applier)(); ok {
		t.Fatal("a config over the channel's bounds was reported; appd would refuse the frame")
	}
}

func TestWireInventoryCarriesLayoutIDsAndPitBoxes(t *testing.T) {
	inv := wireInventory(content.Inventory{Tracks: []content.Track{
		{ID: "ks_vallelunga", Layouts: []content.Layout{{ID: "club_circuit", Name: "Club", Pitboxes: 4}, {ID: "extended_circuit"}}},
		{ID: "magione", Layouts: []content.Layout{{ID: "", Name: "Magione", Pitboxes: 18}}},
	}})
	want := []agent.InventoryLayout{{ID: "club_circuit", Name: "Club", Pitboxes: 4}, {ID: "extended_circuit"}}
	if got := inv.Tracks[0].Configs; len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("configs = %+v, want %+v", got, want)
	}
	if got := inv.Tracks[1].Configs; len(got) != 1 || got[0].ID != "" || got[0].Pitboxes != 18 {
		t.Fatalf("a single-layout track's configs = %+v", got)
	}
	if len(inv.Tracks[0].Layouts) != 2 || inv.Tracks[0].Layouts[1] != "extended_circuit" {
		t.Fatalf("the layout names older appds read changed: %+v", inv.Tracks[0].Layouts)
	}
}

func TestConfigSourceReportsTheAIThatIsOnDisk(t *testing.T) {
	dir, path := configDirWith(t, strings.Repeat("pw", 6), strings.Repeat("ad", 6))
	extra, err := os.ReadFile(filepath.Join("..", "..", "internal", "extracfg", "testdata", "extra_cfg.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "extra_cfg.yml"), extra, 0o600); err != nil {
		t.Fatal(err)
	}
	applier := configapply.New(t.Context(), hostdSupervisor(t), configapply.Options{
		Dir: dir, ParseExtra: configapply.ParseExtraFile, AICheck: func(string, string) string { return "" },
	})
	match, err := applier.Current()
	if err != nil {
		t.Fatal(err)
	}
	match.AI = &servercfg.AISetup{Slots: 3, Difficulty: "Hard", Overtaking: true}
	if problems, applyErr := applier.Apply(t.Context(), match); applyErr != nil || len(problems) != 0 {
		t.Fatalf("apply AI: %v, %v", problems, applyErr)
	}
	cfg, ok := newConfigSource(path, applier)()
	if !ok {
		t.Fatal("the config was not reported")
	}
	want := servercfg.AISetup{Slots: 3, Difficulty: "Hard", Overtaking: true}
	if cfg.Match.AI == nil || *cfg.Match.AI != want {
		t.Fatalf("reported AI = %+v, want %+v", cfg.Match.AI, want)
	}
	if cfg.Match.MaxClients != match.MaxClients {
		t.Fatalf("reported players = %d, want %d", cfg.Match.MaxClients, match.MaxClients)
	}
}

// This hostd reads and applies the session mode and race rules, and says so.
func TestConfigSourceReportsRaceSessions(t *testing.T) {
	dir, path := configDirWith(t, "", "")
	applier := configapply.New(t.Context(), hostdSupervisor(t), configapply.Options{Dir: dir})
	cfg, ok := newConfigSource(path, applier)()
	if !ok || !cfg.RaceSessions || !cfg.RaceControls {
		t.Fatalf("config = %+v, %t; want RaceSessions and RaceControls", cfg, ok)
	}
	if cfg.Match.Mode != servercfg.ModeRaceWeekend || cfg.Match.Rules == nil {
		t.Fatalf("match mode %q, rules %+v; want both reported", cfg.Match.Mode, cfg.Match.Rules)
	}
	if cfg.SessionsAside {
		t.Fatal("sessions aside without a stash")
	}
	if err := os.WriteFile(filepath.Join(dir, ".hostd-race-sessions"), []byte("[]"), 0o600); err != nil {
		t.Fatal(err)
	}
	if cfg, _ := newConfigSource(path, applier)(); !cfg.SessionsAside {
		t.Fatal("a stash was not reported as sessions aside")
	}
}
