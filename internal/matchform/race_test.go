package matchform_test

import (
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/matchform"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

// raceValues is values() with the session mode and race rules fieldset.
func raceValues(mode string) url.Values {
	v := values()
	v.Set("race_form", "1")
	v.Set("session_mode", mode)
	for key, value := range map[string]string{
		"IS_OPEN": "2", "RACE_OVER_TIME": "120", "RESULT_SCREEN_TIME": "60", "REVERSED_GRID_RACE_POSITIONS": "-1",
		"QUALIFY_MAX_WAIT_PERC": "120", "START_RULE": "1", "RACE_PIT_WINDOW_START": "0", "RACE_PIT_WINDOW_END": "0",
	} {
		v.Set(matchform.RuleName(key), value)
	}
	v.Set(matchform.ExtraLapName, "on")
	return v
}

var formRules = servercfg.RaceRules{RaceOpen: 2, OverTimeSeconds: 120, ResultScreenSeconds: 60, ReversedGrid: -1,
	ExtraLap: true, QualifyWaitPercent: 120, StartRule: 1}

func TestParseReadsTheModeAndRaceRules(t *testing.T) {
	m, problems := matchform.FromValues(raceValues(servercfg.ModeRaceWeekend)).Parse(catalog)
	if len(problems) != 0 {
		t.Fatalf("problems = %v", problems)
	}
	if m.Mode != servercfg.ModeRaceWeekend || m.Rules == nil || *m.Rules != formRules {
		t.Fatalf("mode %q, rules %+v; want %+v", m.Mode, m.Rules, formRules)
	}
	if m.Race == nil || m.Practice == nil {
		t.Fatalf("sessions = %+v, %+v", m.Practice, m.Race)
	}
}

func TestParseFreeRoamDropsQualifyAndRace(t *testing.T) {
	v := raceValues(servercfg.ModeFreeRoam)
	v.Set("qualify_minutes", "10")
	m, problems := matchform.FromValues(v).Parse(catalog)
	if len(problems) != 0 {
		t.Fatalf("problems = %v", problems)
	}
	if m.Mode != servercfg.ModeFreeRoam || m.Practice == nil || m.Qualify != nil || m.Race != nil {
		t.Fatalf("match = mode %q, %+v, %+v, %+v", m.Mode, m.Practice, m.Qualify, m.Race)
	}
	if m.ModeProblems() != nil {
		t.Fatalf("a parsed free roam does not fit its mode: %v", m.ModeProblems())
	}
}

func TestParseModeNeedsItsSessions(t *testing.T) {
	for _, c := range []struct {
		name, mode, field, text string
		edit                    func(url.Values)
	}{
		{"weekend without race", servercfg.ModeRaceWeekend, matchform.FieldRace, servercfg.RaceWeekendProblem, func(v url.Values) { v.Set("race_length", "0") }},
		{"free roam without practice", servercfg.ModeFreeRoam, matchform.FieldPractice, servercfg.FreeRoamPracticeProblem, func(v url.Values) { v.Set("practice_minutes", "0") }},
		{"no mode", "", matchform.FieldMode, matchform.ModeProblem, func(url.Values) {}},
		{"unknown mode", "drift", matchform.FieldMode, matchform.ModeProblem, func(url.Values) {}},
	} {
		t.Run(c.name, func(t *testing.T) {
			v := raceValues(c.mode)
			c.edit(v)
			_, problems := matchform.FromValues(v).Parse(catalog)
			want := []matchform.Problem{{Field: c.field, Text: c.text}}
			if !reflect.DeepEqual(problems, want) {
				t.Fatalf("problems = %+v, want %+v", problems, want)
			}
		})
	}
}

// A session that is already wrong is not also told it is missing.
func TestParseModeProblemIsNotAddedToABadSession(t *testing.T) {
	v := raceValues(servercfg.ModeRaceWeekend)
	v.Set("race_length", "999")
	_, problems := matchform.FromValues(v).Parse(catalog)
	if len(problems) != 1 || problems[0].Field != matchform.FieldRace || problems[0].Text == servercfg.RaceWeekendProblem {
		t.Fatalf("problems = %+v, want only the bad race length", problems)
	}
}

func TestParseBoundsTheRaceRules(t *testing.T) {
	v := raceValues(servercfg.ModeRaceWeekend)
	v.Set(matchform.RuleName("RACE_OVER_TIME"), "soon")
	v.Set(matchform.RuleName("START_RULE"), "5")
	v.Set(matchform.RuleName("RACE_PIT_WINDOW_START"), "6")
	v.Set(matchform.RuleName("RACE_PIT_WINDOW_END"), "4")
	_, problems := matchform.FromValues(v).Parse(catalog)
	var texts []string
	for _, p := range problems {
		if p.Field != matchform.FieldRules {
			t.Errorf("problem %q filed under %q", p.Text, p.Field)
		}
		texts = append(texts, p.Text)
	}
	for _, want := range []string{
		"Time after the winner finishes must be a whole number from 0 to 3600 seconds.",
		"Jump start penalty must be 0, 1 or 2.",
		servercfg.PitWindowProblem,
	} {
		if !slices.Contains(texts, want) {
			t.Errorf("problems %q lack %q", texts, want)
		}
	}
	if len(texts) != 3 {
		t.Fatalf("problems = %q, want 3", texts)
	}
}

// Without the fieldset (hostd too old, or an older page) the match carries
// no mode and no rules, so hostd keeps what it has.
func TestParseWithoutTheRaceFieldsetSendsNoModeOrRules(t *testing.T) {
	v := raceValues(servercfg.ModeFreeRoam)
	v.Del("race_form")
	m, problems := matchform.FromValues(v).Parse(catalog)
	if len(problems) != 0 {
		t.Fatalf("problems = %v", problems)
	}
	if m.Mode != "" || m.Rules != nil || m.Race == nil {
		t.Fatalf("match = mode %q, rules %+v, race %+v; want the legacy sessions only", m.Mode, m.Rules, m.Race)
	}
}

func TestFromMatchThenParseKeepsModeAndRules(t *testing.T) {
	rules := formRules
	rules.PitWindowStart, rules.PitWindowEnd = 2, 5
	for _, want := range []servercfg.Match{
		{Name: "Cup", Track: "magione", Cars: []string{"ks_mazda_miata"}, MaxClients: 8, Mode: servercfg.ModeRaceWeekend, Rules: &rules,
			Qualify: &servercfg.TimedSession{Minutes: 5}, Race: &servercfg.RaceSession{Laps: 7, WaitSeconds: 60}},
		{Name: "Cruise", Track: "magione", Cars: []string{"ks_mazda_miata"}, MaxClients: 8, Mode: servercfg.ModeFreeRoam,
			Rules: &servercfg.RaceRules{RaceOpen: 1}, Practice: &servercfg.TimedSession{Minutes: 120, Open: true}},
	} {
		got, problems := matchform.FromMatch(want).Parse(catalog)
		if len(problems) != 0 || !reflect.DeepEqual(got, want) {
			t.Fatalf("round trip = %+v (rules %+v), %v", got, got.Rules, problems)
		}
	}
}

func TestFromMatchWithoutRulesShowsDefaults(t *testing.T) {
	f := matchform.FromMatch(servercfg.Match{Race: &servercfg.RaceSession{Laps: 3}})
	if f.RulesPresent || f.Mode != servercfg.ModeRaceWeekend || f.Rules["IS_OPEN"] != "1" || f.Rules["RACE_OVER_TIME"] != "0" {
		t.Fatalf("form = present %t, mode %q, rules %v", f.RulesPresent, f.Mode, f.Rules)
	}
}

func TestRuleFieldsCarryEveryRule(t *testing.T) {
	f := matchform.FromValues(raceValues(servercfg.ModeRaceWeekend))
	got := url.Values{}
	for _, field := range f.RuleFields() {
		got.Set(field.Name, field.Value)
	}
	for _, b := range servercfg.RuleBounds {
		if got.Get(matchform.RuleName(b.Key)) != raceValues("").Get(matchform.RuleName(b.Key)) {
			t.Errorf("%s not carried: %v", b.Key, got)
		}
	}
	if !strings.HasPrefix(matchform.RuleName("START_RULE"), "rule_") {
		t.Fatal("rule names share the rule_ prefix")
	}
}

func TestRuleOptionsMarkTheCurrentChoice(t *testing.T) {
	f := matchform.FromValues(raceValues(servercfg.ModeRaceWeekend))
	open, start := f.RaceOpenOptions(), f.StartRuleOptions()
	if len(open) != 3 || len(start) != 3 {
		t.Fatalf("options = %+v, %+v", open, start)
	}
	for i, o := range open {
		if o.Value != strconv.Itoa(i) || o.Selected != (i == 2) || o.Label == "" {
			t.Errorf("race open option %d = %+v", i, o)
		}
	}
	for i, o := range start {
		if o.Selected != (i == 1) {
			t.Errorf("start rule option %d = %+v", i, o)
		}
	}
}
