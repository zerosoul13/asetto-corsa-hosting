package servercfg

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The fixture's race rules as read: RACE_OVER_TIME=180, the race open, the
// rest absent.
func fixtureRules() *RaceRules { return &RaceRules{RaceOpen: 1, OverTimeSeconds: 180} }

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
		"RESULT_SCREEN_TIME": "60", "REVERSED_GRID_RACE_POSITIONS": "-1", "RACE_EXTRA_LAP": "1",
		"QUALIFY_MAX_WAIT_PERC": "120", "START_RULE": "2", "RACE_PIT_WINDOW_START": "3", "RACE_PIT_WINDOW_END": "7",
	} {
		doc.Set("SERVER", key, value)
	}
	doc.Set("RACE", "IS_OPEN", "2")
	want := RaceRules{RaceOpen: 2, OverTimeSeconds: 180, ResultScreenSeconds: 60, ReversedGrid: -1, ExtraLap: true,
		QualifyWaitPercent: 120, StartRule: 2, PitWindowStart: 3, PitWindowEnd: 7}
	if got := server.Config().Rules; *got != want {
		t.Fatalf("Rules = %+v, want %+v", *got, want)
	}
}

func TestConfigReadsPracticeOnlyAsFreeRoam(t *testing.T) {
	server, err := Load("testdata")
	if err != nil {
		t.Fatal(err)
	}
	server.ConfigDocument().removeSection("QUALIFY")
	server.ConfigDocument().removeSection("RACE")
	got := server.Config().Match
	if got.Mode != ModeFreeRoam {
		t.Fatalf("Mode = %q, want %q", got.Mode, ModeFreeRoam)
	}
	// With no race, the rules show the open race a new [RACE] gets.
	if got.Rules.RaceOpen != 1 {
		t.Fatalf("RaceOpen = %d without [RACE], want 1", got.Rules.RaceOpen)
	}
	server.ConfigDocument().removeSection("PRACTICE")
	if got := server.Config().Mode; got != ModeRaceWeekend {
		t.Fatalf("Mode with no session = %q, want %q", got, ModeRaceWeekend)
	}
}

func TestConfigRefusesARaceRuleThatIsNotANumber(t *testing.T) {
	for _, c := range []struct{ section, key string }{
		{"SERVER", "RACE_OVER_TIME"}, {"SERVER", "START_RULE"}, {"RACE", "IS_OPEN"},
	} {
		t.Run(c.key, func(t *testing.T) {
			dir := t.TempDir()
			doc := Parse(readFixture(t, "server_cfg.ini"))
			doc.Set(c.section, c.key, "soon")
			writeTestFile(t, dir, "server_cfg.ini", doc.Bytes())
			writeTestFile(t, dir, "entry_list.ini", readFixture(t, "entry_list.ini"))
			if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), c.key) {
				t.Fatalf("Load with %s=soon: error = %v, want one naming the key", c.key, err)
			}
		})
	}
}

func writeTestFile(t *testing.T, dir, name string, data []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
		t.Fatal(err)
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
	match.Rules = &RaceRules{RaceOpen: 2, OverTimeSeconds: 120, ExtraLap: true, StartRule: 1}
	server.SetMatch(match, skinOf)

	want := string(readFixture(t, "server_cfg.ini"))
	for _, r := range [][2]string{
		{"RACE_OVER_TIME=180\r\n", "RACE_OVER_TIME=120\r\n"},
		{"LEGAL_TYRES=SV\r\n\r\n", "LEGAL_TYRES=SV\r\n\r\nSTART_RULE=1\r\nRACE_EXTRA_LAP=1\r\n"},
		{"WAIT_TIME=60\r\nIS_OPEN=1\r\n", "WAIT_TIME=60\r\nIS_OPEN=2\r\n"},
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
	rules := RaceRules{RaceOpen: 0, OverTimeSeconds: 90, ResultScreenSeconds: 45, ReversedGrid: 8, ExtraLap: true,
		QualifyWaitPercent: 150, StartRule: 2, PitWindowStart: 2, PitWindowEnd: 4}
	match.Rules = &rules
	server.SetMatch(match, skinOf)
	if got := server.Config().Rules; *got != rules {
		t.Fatalf("Rules = %+v, want %+v", *got, rules)
	}
	if v, _ := server.ConfigDocument().Get("RACE", "IS_OPEN"); v != "0" {
		t.Fatalf("[RACE] IS_OPEN = %q, want 0", v)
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

func TestSetMatchWithoutModeOrRulesKeepsTheirKeys(t *testing.T) {
	server, err := Load("testdata")
	if err != nil {
		t.Fatal(err)
	}
	doc := server.ConfigDocument()
	doc.Set("SERVER", "LOOP_MODE", "0")
	doc.Set("SERVER", "RACE_OVER_TIME", "999")
	doc.Set("RACE", "IS_OPEN", "2")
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
	server.ConfigDocument().Set("SERVER", "LOOP_MODE", "0")
	server.ConfigDocument().Set("SERVER", "LOCKED_ENTRY_LIST", "1")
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
	for _, kv := range [][3]string{
		{"PRACTICE", "INFINITE", "1"}, {"SERVER", "LOOP_MODE", "1"},
		{"SERVER", "PICKUP_MODE_ENABLED", "1"}, {"SERVER", "LOCKED_ENTRY_LIST", "0"},
	} {
		if v, _ := doc.Get(kv[0], kv[1]); v != kv[2] {
			t.Fatalf("[%s] %s = %q, want %q", kv[0], kv[1], v, kv[2])
		}
	}
	if got := server.Config().Mode; got != ModeFreeRoam {
		t.Fatalf("Mode read back = %q", got)
	}

	match.Mode, match.Race = ModeRaceWeekend, &RaceSession{Laps: 5, WaitSeconds: 60}
	match.Rules = &RaceRules{RaceOpen: 2}
	server.SetMatch(match, skinOf)
	if v, _ := doc.Get("PRACTICE", "INFINITE"); v != "0" {
		t.Fatalf("[PRACTICE] INFINITE = %q after going back to a race weekend, want 0", v)
	}
	if v, _ := doc.Get("RACE", "IS_OPEN"); v != "2" {
		t.Fatalf("new [RACE] IS_OPEN = %q, want the rule's 2", v)
	}
	if got := server.Config().Mode; got != ModeRaceWeekend {
		t.Fatalf("Mode read back = %q", got)
	}
}

func TestSetMatchRaceWeekendLeavesAbsentInfiniteAbsent(t *testing.T) {
	server, err := Load("testdata")
	if err != nil {
		t.Fatal(err)
	}
	server.ConfigDocument().Set("SERVER", "LOOP_MODE", "0")
	match := server.Config().Match
	server.SetMatch(match, skinOf)
	if _, ok := server.ConfigDocument().Get("PRACTICE", "INFINITE"); ok {
		t.Fatal("race weekend wrote INFINITE=0 where there was none")
	}
	if v, _ := server.ConfigDocument().Get("SERVER", "LOOP_MODE"); v != "1" {
		t.Fatalf("LOOP_MODE = %q, want 1", v)
	}
}

func TestRaceRulesProblems(t *testing.T) {
	var none *RaceRules
	if got := none.Problems(); got != nil {
		t.Fatalf("nil rules: %v", got)
	}
	ok := RaceRules{RaceOpen: 2, OverTimeSeconds: MaxRaceOverTime, ResultScreenSeconds: MaxResultScreenTime, ReversedGrid: -1,
		QualifyWaitPercent: MaxQualifyWaitPercent, StartRule: 2, PitWindowStart: 0, PitWindowEnd: MaxPitWindow}
	if got := ok.Problems(); len(got) != 0 {
		t.Fatalf("rules at their bounds: %v", got)
	}
	for _, c := range []struct {
		rules RaceRules
		want  string
	}{
		{RaceRules{RaceOpen: 3}, "Joining the race must be 0, 1 or 2."},
		{RaceRules{RaceOpen: -1}, "Joining the race must be 0, 1 or 2."},
		{RaceRules{RaceOpen: 1, OverTimeSeconds: -1}, fmt.Sprintf("Time after the winner finishes must be a whole number from 0 to %d seconds.", MaxRaceOverTime)},
		{RaceRules{RaceOpen: 1, OverTimeSeconds: MaxRaceOverTime + 1}, fmt.Sprintf("Time after the winner finishes must be a whole number from 0 to %d seconds.", MaxRaceOverTime)},
		{RaceRules{RaceOpen: 1, ResultScreenSeconds: MaxResultScreenTime + 1}, fmt.Sprintf("Results screen time must be a whole number from 0 to %d seconds.", MaxResultScreenTime)},
		{RaceRules{RaceOpen: 1, ReversedGrid: -2}, fmt.Sprintf("Reversed grid positions must be a whole number from -1 to %d.", MaxReversedGrid)},
		{RaceRules{RaceOpen: 1, ReversedGrid: MaxReversedGrid + 1}, fmt.Sprintf("Reversed grid positions must be a whole number from -1 to %d.", MaxReversedGrid)},
		{RaceRules{RaceOpen: 1, QualifyWaitPercent: MaxQualifyWaitPercent + 1}, fmt.Sprintf("Qualify wait must be a whole number from 0 to %d %%.", MaxQualifyWaitPercent)},
		{RaceRules{RaceOpen: 1, StartRule: 3}, "Jump start penalty must be 0, 1 or 2."},
		{RaceRules{RaceOpen: 1, PitWindowStart: -1, PitWindowEnd: 2}, fmt.Sprintf("Pit window opens must be a whole number from 0 to %d.", MaxPitWindow)},
		{RaceRules{RaceOpen: 1, PitWindowEnd: MaxPitWindow + 1}, fmt.Sprintf("Pit window closes must be a whole number from 0 to %d.", MaxPitWindow)},
		{RaceRules{RaceOpen: 1, PitWindowStart: 5, PitWindowEnd: 5}, PitWindowProblem},
		{RaceRules{RaceOpen: 1, PitWindowStart: 5}, PitWindowProblem},
	} {
		if got := c.rules.Problems(); !slices.Contains(got, c.want) || len(got) != 1 {
			t.Errorf("%+v: Problems() = %q, want only %q", c.rules, got, c.want)
		}
	}
	if got := (&RaceRules{RaceOpen: 1, PitWindowEnd: 3}).Problems(); len(got) != 0 {
		t.Fatalf("a window from the start: %v", got)
	}
}

func TestMatchModeProblems(t *testing.T) {
	practice, race := &TimedSession{Minutes: 10}, &RaceSession{Laps: 5}
	for _, c := range []struct {
		name  string
		match Match
		want  []string
	}{
		{"no mode", Match{}, nil},
		{"weekend with race", Match{Mode: ModeRaceWeekend, Race: race}, nil},
		{"weekend without race", Match{Mode: ModeRaceWeekend, Practice: practice}, []string{RaceWeekendProblem}},
		{"free roam", Match{Mode: ModeFreeRoam, Practice: practice}, nil},
		{"free roam without practice", Match{Mode: ModeFreeRoam}, []string{FreeRoamPracticeProblem}},
		{"free roam with race", Match{Mode: ModeFreeRoam, Practice: practice, Race: race}, []string{FreeRoamSessionsProblem}},
		{"free roam with qualify", Match{Mode: ModeFreeRoam, Practice: practice, Qualify: practice}, []string{FreeRoamSessionsProblem}},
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
	got := (&RaceRules{RaceOpen: 2, OverTimeSeconds: 120, ResultScreenSeconds: 60, ReversedGrid: -1, ExtraLap: true,
		QualifyWaitPercent: 120, StartRule: 1, PitWindowStart: 3, PitWindowEnd: 6}).Summary()
	want := []string{
		"Joining the race: open until 20 s before the start",
		"Time after the winner finishes: 120 s",
		"Results screen: 60 s",
		"Reversed grid: all positions",
		"Extra lap after a timed race: yes",
		"Qualify wait: 120 % of the best lap",
		"Jump start penalty: teleport to the pits",
		"Pit window: 3 to 6",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("Summary() =\n%q\nwant\n%q", got, want)
	}
	got = (&RaceRules{RaceOpen: 0, ReversedGrid: 4}).Summary()
	for _, line := range []string{"Joining the race: closed", "Reversed grid: top 4", "Extra lap after a timed race: no", "Jump start penalty: car locked until the start", "Pit window: none"} {
		if !slices.Contains(got, line) {
			t.Errorf("Summary() = %q, want %q", got, line)
		}
	}
	// A value past the known words reads as the number itself.
	got = (&RaceRules{RaceOpen: 3, StartRule: -1}).Summary()
	for _, line := range []string{"Joining the race: 3", "Jump start penalty: -1"} {
		if !slices.Contains(got, line) {
			t.Errorf("Summary() = %q, want %q", got, line)
		}
	}
	got = (&RaceRules{RaceOpen: 1, StartRule: 2}).Summary()
	for _, line := range []string{"Joining the race: open", "Reversed grid: off", "Jump start penalty: drive-through"} {
		if !slices.Contains(got, line) {
			t.Errorf("Summary() = %q, want %q", got, line)
		}
	}
}

func TestModeLabel(t *testing.T) {
	for mode, want := range map[string]string{ModeRaceWeekend: "Race weekend", ModeFreeRoam: "Free roam", "": "", "x": ""} {
		if got := ModeLabel(mode); got != want {
			t.Errorf("ModeLabel(%q) = %q, want %q", mode, got, want)
		}
	}
}
