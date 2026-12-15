package servercfg

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func loadFixture(t *testing.T) *Server {
	t.Helper()
	server, err := Load("testdata")
	if err != nil {
		t.Fatal(err)
	}
	server.SetAIOwned(true)
	return server
}

func TestAIProblems(t *testing.T) {
	good := &AISetup{Slots: 5, Difficulty: "Hard"}
	for name, c := range map[string]struct {
		ai                *AISetup
		players, pitboxes int
		wantProblem       string
	}{
		"nil is no AI":          {nil, 8, 20, ""},
		"valid":                 {good, 8, 20, ""},
		"exactly the pit boxes": {&AISetup{Slots: 12, Difficulty: "Easy"}, 8, 20, ""},
		"zero slots":            {&AISetup{Slots: 0, Difficulty: "Easy"}, 8, 20, "from 1 to 12"},
		"over the pit boxes":    {&AISetup{Slots: 13, Difficulty: "Easy"}, 8, 20, "from 1 to 12"},
		"bounded by the cap":    {&AISetup{Slots: 33, Difficulty: "Easy"}, 2, 64, "from 1 to 32"},
		"unknown pit boxes":     {good, 2, 0, "known pit boxes"},
		"no box left":           {good, 20, 20, "There is no pit box left for an AI car: the layout has 20 pit boxes and 20 players. Lower the number of players."},
		"unknown difficulty":    {&AISetup{Slots: 2, Difficulty: "Godlike"}, 8, 20, "Choose an AI difficulty"},
		"lower case difficulty": {&AISetup{Slots: 2, Difficulty: "hard"}, 8, 20, "Choose an AI difficulty"},
	} {
		t.Run(name, func(t *testing.T) {
			got := strings.Join(c.ai.Problems(c.players, c.pitboxes), " ")
			if c.wantProblem == "" && got != "" || !strings.Contains(got, c.wantProblem) {
				t.Fatalf("problems = %q, want %q", got, c.wantProblem)
			}
		})
	}
}

func TestSetMatchWritesAIFixedSlotsAfterThePlayers(t *testing.T) {
	server := loadFixture(t)
	match := server.Config().Match
	players := match.MaxClients
	match.AI = &AISetup{Slots: 3, Difficulty: "Hard"}
	server.SetMatch(match, skinOf)

	entries := server.EntryListDocument()
	for i := range players + 3 {
		ai, _ := entries.Get(carSection(i), "AI")
		if want := i >= players; (ai == "fixed") != want {
			t.Fatalf("CAR_%d AI = %q, want fixed=%t", i, ai, want)
		}
	}
	if got := server.Config().MaxClients; got != players {
		t.Fatalf("read-back players = %d, want %d", got, players)
	}
	if got, _ := server.ConfigDocument().Get("SERVER", "MAX_CLIENTS"); got != strconv.Itoa(players+3) {
		t.Fatalf("MAX_CLIENTS = %q, want players + AI slots", got)
	}
	if ai := server.Config().AI; ai == nil || ai.Slots != 3 {
		t.Fatalf("read-back AI = %+v, want 3 slots", ai)
	}
	if problems := server.Validate(); len(problems) != 0 {
		t.Fatalf("Validate() = %v", problems)
	}
}

func TestSetMatchWithAIOffRestoresTheFilesByteForByte(t *testing.T) {
	server := loadFixture(t)
	match := server.Config().Match
	server.SetMatch(match, skinOf) // the fixture has fewer slots than MAX_CLIENTS: start from a settled list
	config, entries := server.ConfigDocument().Bytes(), server.EntryListDocument().Bytes()
	match.AI = &AISetup{Slots: 4, Difficulty: "Easy"}
	server.SetMatch(match, skinOf)
	if bytes.Equal(server.EntryListDocument().Bytes(), entries) {
		t.Fatal("AI on changed nothing")
	}
	match.AI = nil
	server.SetMatch(match, skinOf)
	if !bytes.Equal(server.ConfigDocument().Bytes(), config) || !bytes.Equal(server.EntryListDocument().Bytes(), entries) {
		t.Fatalf("AI off did not restore the files:\n%s\n%s", server.ConfigDocument().Bytes(), server.EntryListDocument().Bytes())
	}
}

func TestSetMatchWithTheSameAIKeepsTheFiles(t *testing.T) {
	server := loadFixture(t)
	match := server.Config().Match
	match.AI = &AISetup{Slots: 2, Difficulty: "Hard"}
	server.SetMatch(match, skinOf)
	version := server.Version()
	server.SetMatch(match, skinOf)
	if server.Version() != version {
		t.Fatal("applying the same AI setup changed the files")
	}
}

func TestAISummary(t *testing.T) {
	for _, c := range []struct {
		ai   *AISetup
		want string
	}{{nil, ""}, {&AISetup{Slots: 5, Difficulty: "Hard"}, "Hard, 5 cars"}, {&AISetup{Slots: 1, Difficulty: "Easy"}, "Easy, 1 car"}} {
		if got := c.ai.Summary(); got != c.want {
			t.Errorf("Summary() = %q, want %q", got, c.want)
		}
	}
}

func TestHandMadeAISlotsAreNeverReadAsOursAndSurviveSetMatch(t *testing.T) {
	server := loadFixture(t)
	server.SetAIOwned(false)
	server.EntryListDocument().lines = Parse([]byte("[CAR_0]\nMODEL=bmw_m3_e30\nSKIN=a\n\n[CAR_1]\nMODEL=bmw_m3_e30\nSKIN=00_default\nAI=fixed\n\n")).lines
	if err := set(server.ConfigDocument(), "MAX_CLIENTS", "2"); err != nil {
		t.Fatal(err)
	}
	if got := server.Config(); got.AI != nil || got.MaxClients != 1 {
		t.Fatalf("Config = AI %+v players %d, want no AI and 1 player", got.AI, got.MaxClients)
	}
	match := server.Config().Match
	match.Name = "Renamed"
	server.SetMatch(match, skinOf)
	entries := string(server.EntryListDocument().Bytes())
	if strings.Count(entries, "AI=fixed") != 1 || !strings.Contains(entries, "[CAR_1]\nMODEL=bmw_m3_e30\nSKIN=00_default\nAI=fixed") {
		t.Fatalf("hand-made slot changed:\n%s", entries)
	}
	if got, _ := server.ConfigDocument().Get("SERVER", "MAX_CLIENTS"); got != "2" {
		t.Fatalf("MAX_CLIENTS = %q, want the hand-made slot still counted", got)
	}
	if problems := server.Validate(); len(problems) != 0 {
		t.Fatalf("Validate() = %v", problems)
	}
}

func set(d *Document, key, value string) error { d.Set("SERVER", key, value); return nil }

func TestAVersionCoversExtraCfgOnlyWhenItExists(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"server_cfg.ini", "entry_list.ini"} {
		if err := os.WriteFile(filepath.Join(dir, name), readFixture(t, name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	without, err := Version(dir)
	if err != nil {
		t.Fatal(err)
	}
	server, _ := Load(dir)
	if server.Version() != without {
		t.Fatal("Version() of a loaded server differs from Version(dir)")
	}
	if err = os.WriteFile(filepath.Join(dir, "extra_cfg.yml"), []byte("EnableAi: false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	a, _ := Version(dir)
	if a == without {
		t.Fatal("extra_cfg.yml is not part of the version")
	}
	if err = os.WriteFile(filepath.Join(dir, "extra_cfg.yml"), []byte("EnableAi: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if b, _ := Version(dir); b == a {
		t.Fatal("a change to extra_cfg.yml did not change the version")
	}
}

func TestSaveFailureOnTheThirdFilePutsAllThreeBack(t *testing.T) {
	dir := t.TempDir()
	original := map[string][]byte{"extra_cfg.yml": []byte("EnableAi: false\n")}
	for _, name := range []string{"server_cfg.ini", "entry_list.ini"} {
		original[name] = readFixture(t, name)
	}
	for name, data := range original {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	server, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	match := server.Config().Match
	match.Name = "Changed"
	server.SetMatch(match, skinOf)
	server.SetExtra([]byte("EnableAi: true\n"))

	real := writeFile
	t.Cleanup(func() { writeFile = real })
	writeFile = func(path string, data []byte, mode os.FileMode) error {
		if filepath.Base(path) == "extra_cfg.yml" {
			return errors.New("disk full")
		}
		return real(path, data, mode)
	}
	err = server.Save(dir)
	if err == nil || !strings.Contains(err.Error(), "put back") {
		t.Fatalf("Save error = %v, want a failure saying the files were put back", err)
	}
	for name, want := range original {
		got, readErr := os.ReadFile(filepath.Join(dir, name))
		if readErr != nil || !bytes.Equal(got, want) {
			t.Errorf("%s changed after the failed save", name)
		}
	}
}

func TestAIProblemsAtTheEdgesOfTheFreePitBoxes(t *testing.T) {
	for name, c := range map[string]struct {
		ai                *AISetup
		players, pitboxes int
		want              int
		wantText          string
	}{
		"one free box takes one car":  {&AISetup{Slots: 1, Difficulty: "Easy"}, 19, 20, 0, ""},
		"one free box refuses two":    {&AISetup{Slots: 2, Difficulty: "Easy"}, 19, 20, 1, "from 1 to 1"},
		"no free box":                 {&AISetup{Slots: 1, Difficulty: "Easy"}, 20, 20, 1, "the layout has 20 pit boxes and 20 players"},
		"more players than pit boxes": {&AISetup{Slots: 1, Difficulty: "Easy"}, 21, 20, 1, "the layout has 20 pit boxes and 21 players"},
		"the cap itself is allowed":   {&AISetup{Slots: MaxAISlots, Difficulty: "Easy"}, 2, 64, 0, ""},
		"negative slots":              {&AISetup{Slots: -1, Difficulty: "Easy"}, 2, 20, 1, "from 1 to 18"},
		"bad slots and difficulty":    {&AISetup{Slots: 0, Difficulty: ""}, 2, 20, 2, ""},
	} {
		t.Run(name, func(t *testing.T) {
			got := c.ai.Problems(c.players, c.pitboxes)
			if len(got) != c.want {
				t.Fatalf("Problems = %q, want %d", got, c.want)
			}
			if c.wantText != "" && !strings.Contains(strings.Join(got, " "), c.wantText) {
				t.Fatalf("Problems = %q, want %q", got, c.wantText)
			}
		})
	}
}

func TestConfigHasNoAIWhenTheEntryListHasNoAISlots(t *testing.T) {
	if ai := loadFixture(t).Config().AI; ai != nil {
		t.Fatalf("AI = %+v, want nil", ai)
	}
}

func TestTakeAISlotsKeepsTheOrderAndTheFirstSection(t *testing.T) {
	doc := Parse([]byte("[CAR_0]\nMODEL=a\nAI=fixed\n\n[CAR_1]\nMODEL=b\n\n[CAR_2]\nMODEL=c\nAI=fixed\n"))
	taken := doc.takeAISlots()
	if len(taken) != 2 || taken[0][1].text != "MODEL=a" || taken[1][1].text != "MODEL=c" {
		t.Fatalf("taken = %v, want CAR_0 then CAR_2", taken)
	}
	if got := string(doc.Bytes()); got != "[CAR_1]\nMODEL=b\n\n" {
		t.Fatalf("left %q, want only CAR_1", got)
	}
}

func TestAppendSlotsRenumbersFromFirstAndTerminatesTheLastLine(t *testing.T) {
	blocks := [][]iniLine{
		{{text: "[CAR_9]", ending: "\n"}, {text: "MODEL=a", ending: "\n"}},
		{{text: "[CAR_8]", ending: "\n"}, {text: "MODEL=b", ending: "\n"}},
	}
	doc := Parse([]byte("[CAR_0]\nMODEL=x"))
	doc.appendSlots(blocks, 4)
	if got, want := string(doc.Bytes()), "[CAR_0]\nMODEL=x\n[CAR_4]\nMODEL=a\n[CAR_5]\nMODEL=b\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	empty := Parse(nil)
	empty.appendSlots([][]iniLine{{{text: "[CAR_9]", ending: "\n"}}}, 0)
	if got := string(empty.Bytes()); got != "[CAR_0]\n" {
		t.Fatalf("empty document got %q", got)
	}
}

func TestSetMatchNumbersAISlotsAfterHandMadeOnes(t *testing.T) {
	server := loadFixture(t)
	server.SetAIOwned(false)
	server.EntryListDocument().lines = Parse([]byte("[CAR_0]\nMODEL=bmw_m3_e30\nSKIN=a\n\n[CAR_1]\nMODEL=bmw_m3_e30\nAI=fixed\n\n")).lines
	match := server.Config().Match
	match.AI = &AISetup{Slots: 2, Difficulty: "Hard"}
	players := match.MaxClients
	server.SetMatch(match, skinOf)
	entries := server.EntryListDocument()
	for i := range players + 3 {
		want := ""
		if i >= players {
			want = "fixed"
		}
		if got, _ := entries.Get(carSection(i), "AI"); got != want {
			t.Errorf("CAR_%d AI = %q, want %q", i, got, want)
		}
	}
	if _, ok := entries.Get(carSection(players+3), "MODEL"); ok {
		t.Error("an AI slot was numbered too far")
	}
	if got, _ := server.ConfigDocument().Get("SERVER", "MAX_CLIENTS"); got != strconv.Itoa(players+3) {
		t.Errorf("MAX_CLIENTS = %q, want %d", got, players+3)
	}
}

func TestSetMatchGrowsTheListByExactlyTheMissingPlayers(t *testing.T) {
	server := loadFixture(t)
	match := server.Config().Match
	have := len(server.Entries())
	match.MaxClients = have + 1
	server.SetMatch(match, skinOf)
	last := carSection(have)
	for key, want := range map[string]string{"SPECTATOR_MODE": "0", "BALLAST": "0", "RESTRICTOR": "0"} {
		if got, ok := server.EntryListDocument().Get(last, key); !ok || got != want {
			t.Errorf("%s %s = %q (present %t), want a full new slot", last, key, got, ok)
		}
	}
}

func TestRemoveSectionTakesTheFirstSectionToo(t *testing.T) {
	doc := Parse([]byte("[A]\nx=1\n[B]\ny=2\n"))
	doc.removeSection("A")
	if got := string(doc.Bytes()); got != "[B]\ny=2\n" {
		t.Fatalf("got %q", got)
	}
}

func TestAppendSectionAfterAnUnterminatedLine(t *testing.T) {
	doc := Parse([]byte("[A]\r\nx=1"))
	doc.appendSection("B", [][2]string{{"y", "2"}})
	if got, want := string(doc.Bytes()), "[A]\r\nx=1\r\n\r\n[B]\r\ny=2\r\n\r\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	empty := Parse(nil)
	empty.appendSection("B", nil)
	if got := string(empty.Bytes()); got != "[B]\n\n" {
		t.Fatalf("empty document got %q", got)
	}
}
