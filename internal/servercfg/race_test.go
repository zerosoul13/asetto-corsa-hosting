package servercfg

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The fixture's race rules as read: the race open, the rest absent.
func fixtureRules() *RaceRules { return &RaceRules{RaceOpen: 1} }

func writeTestFile(t *testing.T, dir, name string, data []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestConfigReadsSessionModeAndRaceRules(t *testing.T) {
	server, err := Load("testdata")
	if err != nil {
		t.Fatal(err)
	}
	got := server.Config().Match
	if got.Mode != ModeRaceWeekend {
		t.Fatalf("Mode = %q, want %q", got.Mode, ModeRaceWeekend)
	}
	if got.Rules == nil || *got.Rules != *fixtureRules() {
		t.Fatalf("Rules = %+v, want %+v", got.Rules, fixtureRules())
	}

	doc := server.ConfigDocument()
	for key, value := range map[string]string{
		"RACE_EXTRA_LAP": "1", "START_RULE": "2", "RACE_PIT_WINDOW_START": "3", "RACE_PIT_WINDOW_END": "7",
	} {
		doc.Set("SERVER", key, value)
	}
	doc.Set("RACE", "IS_OPEN", "0")
	want := RaceRules{RaceOpen: 0, ExtraLap: true, StartRule: 2, PitWindowStart: 3, PitWindowEnd: 7}
	if got := server.Config().Rules; *got != want {
		t.Fatalf("Rules = %+v, want %+v", *got, want)
	}
}

// AssettoServer 0.0.54 reads a flag as on unless it is "0" or empty, so
// IS_OPEN=2, true or yes are all open.
func TestConfigReadsFlagsAsAssettoServerDoes(t *testing.T) {
	for _, c := range []struct {
		value string
		open  int
		extra bool
	}{{"1", 1, true}, {"2", 1, true}, {"true", 1, true}, {"yes", 1, true}, {"0", 0, false}, {"", 0, false}} {
		server, err := Load("testdata")
		if err != nil {
			t.Fatal(err)
		}
		server.ConfigDocument().Set("RACE", "IS_OPEN", c.value)
		server.ConfigDocument().Set("SERVER", "RACE_EXTRA_LAP", c.value)
		if got := server.Config().Rules; got.RaceOpen != c.open || got.ExtraLap != c.extra {
			t.Errorf("IS_OPEN and RACE_EXTRA_LAP = %q: rules %+v", c.value, *got)
		}
	}
}

func TestConfigReadsPracticeOnlyByItsInfiniteFlag(t *testing.T) {
	server, err := Load("testdata")
	if err != nil {
		t.Fatal(err)
	}
	doc := server.ConfigDocument()
	doc.removeSection("QUALIFY")
	doc.removeSection("RACE")
	got := server.Config().Match
	if got.Mode != ModeRaceWeekend {
		t.Fatalf("practice only, not infinite: Mode = %q, want %q", got.Mode, ModeRaceWeekend)
	}
	// With no race, the rules show the open race a new [RACE] gets.
	if got.Rules.RaceOpen != 1 {
		t.Fatalf("RaceOpen = %d without [RACE], want 1", got.Rules.RaceOpen)
	}
	doc.Set("PRACTICE", "INFINITE", "1")
	if got := server.Config().Mode; got != ModeFreeRoam {
		t.Fatalf("infinite practice only: Mode = %q, want %q", got, ModeFreeRoam)
	}
	doc.Set("QUALIFY", "TIME", "10")
	if got := server.Config().Mode; got != ModeRaceWeekend {
		t.Fatalf("infinite practice and a qualify: Mode = %q, want %q", got, ModeRaceWeekend)
	}
}

// A rule value AssettoServer would not parse must not make the config
// unloadable: it reads as 0 and stays as it is until the owner changes it.
func TestUnparsableRuleLoadsAndStaysUntouched(t *testing.T) {
	dir := t.TempDir()
	doc := Parse(readFixture(t, "server_cfg.ini"))
	doc.Set("SERVER", "START_RULE", "soon")
	doc.Set("SERVER", "RACE_PIT_WINDOW_END", "x")
	doc.Set("RACE", "IS_OPEN", "true")
	writeTestFile(t, dir, "server_cfg.ini", doc.Bytes())
	writeTestFile(t, dir, "entry_list.ini", readFixture(t, "entry_list.ini"))
	for _, load := range []func(string) (*Server, error){Load, func(dir string) (*Server, error) {
		writeTestFile(t, dir, "server_cfg.ini.bak", doc.Bytes())
		writeTestFile(t, dir, "entry_list.ini.bak", readFixture(t, "entry_list.ini"))
		return LoadBackup(dir)
	}} {
		if _, err := load(dir); err != nil {
			t.Fatalf("load with unparsable rules: %v", err)
		}
	}
	server, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	before := string(server.ConfigDocument().Bytes())
	match := server.Config().Match
	if *match.Rules != (RaceRules{RaceOpen: 1}) {
		t.Fatalf("Rules = %+v", *match.Rules)
	}
	server.SetMatch(match, skinOf)
	if got := string(server.ConfigDocument().Bytes()); got != before {
		t.Fatalf("saving the rules as read changed the file:\n%q", got)
	}
	match.Rules.StartRule = 1
	server.SetMatch(match, skinOf)
	if v, _ := server.ConfigDocument().Get("SERVER", "START_RULE"); v != "1" {
		t.Fatalf("START_RULE = %q after a change, want 1", v)
	}
}

// Golden: the rules change only their own lines; every other line stays as
// it was, byte for byte, and an absent key that stays 0 stays absent.
func TestSetMatchRaceRulesChangeOnlyTheirLines(t *testing.T) {
	server, err := Load("testdata")
	if err != nil {
		t.Fatal(err)
	}
	match := server.Config().Match
	match.Rules = &RaceRules{RaceOpen: 0, ExtraLap: true, StartRule: 1}
	server.SetMatch(match, skinOf)

	want := string(readFixture(t, "server_cfg.ini"))
	for _, r := range [][2]string{
		{"LEGAL_TYRES=SV\r\n\r\n", "LEGAL_TYRES=SV\r\n\r\nSTART_RULE=1\r\nRACE_EXTRA_LAP=1\r\n"},
		{"WAIT_TIME=60\r\nIS_OPEN=1\r\n", "WAIT_TIME=60\r\nIS_OPEN=0\r\n"},
	} {
		if !strings.Contains(want, r[0]) {
			t.Fatalf("fixture lacks %q", r[0])
		}
		want = strings.Replace(want, r[0], r[1], 1)
	}
	if got := string(server.ConfigDocument().Bytes()); got != want {
		t.Fatalf("server_cfg.ini =\n%q\nwant\n%q", got, want)
	}
	if got := server.Config().Rules; *got != *match.Rules {
		t.Fatalf("Rules read back = %+v, want %+v", *got, *match.Rules)
	}
}

func TestSetMatchWritesEveryRaceRule(t *testing.T) {
	server, err := Load("testdata")
	if err != nil {
		t.Fatal(err)
	}
	match := server.Config().Match
	rules := RaceRules{RaceOpen: 0, ExtraLap: true, StartRule: 2, PitWindowStart: 2, PitWindowEnd: 4}
	match.Rules = &rules
	server.SetMatch(match, skinOf)
	if got := server.Config().Rules; *got != rules {
		t.Fatalf("Rules = %+v, want %+v", *got, rules)
	}
	match.Rules = &RaceRules{RaceOpen: 1}
	server.SetMatch(match, skinOf)
	if v, ok := server.ConfigDocument().Get("SERVER", "RACE_EXTRA_LAP"); !ok || v != "0" {
		t.Fatalf("RACE_EXTRA_LAP = %q, %t; want an existing key set to 0", v, ok)
	}
	if got := server.Config().Rules; *got != (RaceRules{RaceOpen: 1}) {
		t.Fatalf("Rules after clearing = %+v", *got)
	}
}

// Keys that do nothing on AssettoServer 0.0.54 are never written: whatever
// the owner has stays.
func TestSetMatchLeavesKeysThatDoNothingAlone(t *testing.T) {
	server, err := Load("testdata")
	if err != nil {
		t.Fatal(err)
	}
	doc := server.ConfigDocument()
	doc.Set("SERVER", "LOOP_MODE", "0")
	doc.Set("SERVER", "LOCKED_ENTRY_LIST", "1")
	doc.Set("SERVER", "QUALIFY_MAX_WAIT_PERC", "120")
	match := server.Config().Match
	match.Mode, match.Qualify, match.Race = ModeFreeRoam, nil, nil
	match.Rules = &RaceRules{RaceOpen: 1, StartRule: 1}
	server.SetMatch(match, skinOf)
	for key, want := range map[string]string{"LOOP_MODE": "0", "LOCKED_ENTRY_LIST": "1", "PICKUP_MODE_ENABLED": "1", "RACE_OVER_TIME": "180", "QUALIFY_MAX_WAIT_PERC": "120"} {
		if v, _ := doc.Get("SERVER", key); v != want {
			t.Errorf("%s = %q, want %q kept", key, v, want)
		}
	}
}

func TestSetMatchWithoutModeOrRulesKeepsTheirKeys(t *testing.T) {
	server, err := Load("testdata")
	if err != nil {
		t.Fatal(err)
	}
	doc := server.ConfigDocument()
	doc.Set("SERVER", "START_RULE", "2")
	doc.Set("RACE", "IS_OPEN", "0")
	doc.Set("PRACTICE", "INFINITE", "1")
	before := string(doc.Bytes())
	match := server.Config().Match
	match.Mode, match.Rules = "", nil
	server.SetMatch(match, skinOf)
	if got := string(server.ConfigDocument().Bytes()); got != before {
		t.Fatalf("a match from an older sender changed the file:\n%q\nwant\n%q", got, before)
	}
}

func TestSetMatchFreeRoamRemovesQualifyAndRace(t *testing.T) {
	server, err := Load("testdata")
	if err != nil {
		t.Fatal(err)
	}
	match := server.Config().Match
	match.Mode, match.Qualify, match.Race = ModeFreeRoam, nil, nil
	server.SetMatch(match, skinOf)

	text := string(server.ConfigDocument().Bytes())
	for _, gone := range []string{"[QUALIFY]", "[RACE]"} {
		if strings.Contains(text, gone) {
			t.Fatalf("%s is still in the file:\n%s", gone, text)
		}
	}
	doc := server.ConfigDocument()
	if v, _ := doc.Get("PRACTICE", "INFINITE"); v != "1" {
		t.Fatalf("[PRACTICE] INFINITE = %q, want 1", v)
	}
	if got := server.Config().Mode; got != ModeFreeRoam {
		t.Fatalf("Mode read back = %q", got)
	}

	match.Mode, match.Race = ModeRaceWeekend, &RaceSession{Laps: 5, WaitSeconds: 60}
	match.Rules = &RaceRules{RaceOpen: 0}
	server.SetMatch(match, skinOf)
	if v, _ := doc.Get("PRACTICE", "INFINITE"); v != "0" {
		t.Fatalf("[PRACTICE] INFINITE = %q after going back to a race weekend, want 0", v)
	}
	if v, _ := doc.Get("RACE", "IS_OPEN"); v != "0" {
		t.Fatalf("new [RACE] IS_OPEN = %q, want the rule's 0", v)
	}
	if got := server.Config().Mode; got != ModeRaceWeekend {
		t.Fatalf("Mode read back = %q", got)
	}
}

func TestSetMatchRaceWeekendAsReadChangesNothing(t *testing.T) {
	server, err := Load("testdata")
	if err != nil {
		t.Fatal(err)
	}
	before := string(server.ConfigDocument().Bytes())
	server.SetMatch(server.Config().Match, skinOf)
	if got := string(server.ConfigDocument().Bytes()); got != before {
		t.Fatalf("a race weekend as read changed the file:\n%q", got)
	}
}

func TestRaceRulesProblems(t *testing.T) {
	var none *RaceRules
	if got := none.Problems(); got != nil {
		t.Fatalf("nil rules: %v", got)
	}
	ok := RaceRules{RaceOpen: 1, StartRule: 2, PitWindowStart: 0, PitWindowEnd: MaxPitWindow}
	if got := ok.Problems(); len(got) != 0 {
		t.Fatalf("rules at their bounds: %v", got)
	}
	for _, c := range []struct {
		rules RaceRules
		want  string
	}{
		{RaceRules{RaceOpen: 2}, "Joining the race must be 0 (closed) or 1 (open)."},
		{RaceRules{RaceOpen: -1}, "Joining the race must be 0 (closed) or 1 (open)."},
		{RaceRules{StartRule: 3}, "Jump start penalty must be 0, 1 or 2."},
		{RaceRules{StartRule: -1}, "Jump start penalty must be 0, 1 or 2."},
		{RaceRules{PitWindowStart: -1, PitWindowEnd: 2}, "Pit window opens must be a whole number from 0 to 240."},
		{RaceRules{PitWindowEnd: MaxPitWindow + 1}, "Pit window closes must be a whole number from 0 to 240."},
		{RaceRules{PitWindowStart: 5, PitWindowEnd: 5}, PitWindowProblem},
		{RaceRules{PitWindowStart: 5}, PitWindowProblem},
	} {
		if got := c.rules.Problems(); !slices.Contains(got, c.want) || len(got) != 1 {
			t.Errorf("%+v: Problems() = %q, want only %q", c.rules, got, c.want)
		}
	}
	if got := (&RaceRules{PitWindowEnd: 3}).Problems(); len(got) != 0 {
		t.Fatalf("a window from the start: %v", got)
	}
}

func TestMatchModeProblems(t *testing.T) {
	open, closed, race := &TimedSession{Minutes: 10, Open: true}, &TimedSession{Minutes: 10}, &RaceSession{Laps: 5}
	for _, c := range []struct {
		name  string
		match Match
		want  []string
	}{
		{"no mode", Match{}, nil},
		{"weekend with race", Match{Mode: ModeRaceWeekend, Race: race}, nil},
		{"weekend with practice and qualify", Match{Mode: ModeRaceWeekend, Practice: closed, Qualify: closed}, nil},
		{"weekend with qualify only", Match{Mode: ModeRaceWeekend, Qualify: closed}, nil},
		{"weekend without sessions", Match{Mode: ModeRaceWeekend}, []string{RaceWeekendProblem}},
		{"free roam", Match{Mode: ModeFreeRoam, Practice: open}, nil},
		{"free roam without practice", Match{Mode: ModeFreeRoam}, []string{FreeRoamPracticeProblem}},
		{"free roam closed", Match{Mode: ModeFreeRoam, Practice: closed}, []string{FreeRoamOpenProblem}},
		{"free roam with race", Match{Mode: ModeFreeRoam, Practice: open, Race: race}, []string{FreeRoamSessionsProblem}},
		{"free roam with qualify", Match{Mode: ModeFreeRoam, Practice: open, Qualify: closed}, []string{FreeRoamSessionsProblem}},
		{"unknown", Match{Mode: "drift"}, []string{`Unknown session mode "drift".`}},
	} {
		if got := c.match.ModeProblems(); !slices.Equal(got, c.want) {
			t.Errorf("%s: ModeProblems() = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestRaceRulesSummary(t *testing.T) {
	var none *RaceRules
	if got := none.Summary(); got != nil {
		t.Fatalf("nil rules summary = %v", got)
	}
	got := (&RaceRules{RaceOpen: 1, ExtraLap: true, StartRule: 1, PitWindowStart: 3, PitWindowEnd: 6}).Summary()
	want := []string{
		"Joining the race: open",
		"Extra lap after a timed race: yes",
		"Jump start penalty: teleport to the pits",
		"Pit window: 3 to 6",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("Summary() =\n%q\nwant\n%q", got, want)
	}
	got = (&RaceRules{RaceOpen: 0, StartRule: 2}).Summary()
	for _, line := range []string{"Joining the race: closed, no one joins until the server restarts", "Extra lap after a timed race: no",
		"Jump start penalty: drive-through", "Pit window: none"} {
		if !slices.Contains(got, line) {
			t.Errorf("Summary() = %q, want %q", got, line)
		}
	}
	// A value past the known words reads as the number itself.
	got = (&RaceRules{RaceOpen: 2, StartRule: -1}).Summary()
	for _, line := range []string{"Joining the race: 2", "Jump start penalty: -1"} {
		if !slices.Contains(got, line) {
			t.Errorf("Summary() = %q, want %q", got, line)
		}
	}
	if got := (&RaceRules{StartRule: 0}).Summary(); !slices.Contains(got, "Jump start penalty: car locked until the start") {
		t.Errorf("Summary() = %q", got)
	}
}

func TestModeLabel(t *testing.T) {
	for mode, want := range map[string]string{ModeRaceWeekend: "Race weekend", ModeFreeRoam: "Free roam", "": "", "x": ""} {
		if got := ModeLabel(mode); got != want {
			t.Errorf("ModeLabel(%q) = %q, want %q", mode, got, want)
		}
	}
}
