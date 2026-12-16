package matchform

import (
	"slices"
	"strconv"
	"strings"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

// ModeProblem is why a form with the race fieldset but no known mode is refused.
const ModeProblem = "Choose race weekend or free roam."

// ExtraLapName is the form control of RACE_EXTRA_LAP, a checkbox.
const ExtraLapName = "rule_race_extra_lap"

// RuleName is the form control of the numeric race rule with server_cfg.ini key key.
func RuleName(key string) string { return "rule_" + strings.ToLower(key) }

// RuleField is a numeric race rule as a form control: its name and its text.
type RuleField struct{ Name, Value string }

// RuleFields lists the numeric race rules as form controls, in RuleBounds order,
// for pages that carry the form in hidden fields.
func (f Form) RuleFields() []RuleField {
	out := make([]RuleField, 0, len(servercfg.RuleBounds))
	for _, b := range servercfg.RuleBounds {
		out = append(out, RuleField{Name: RuleName(b.Key), Value: f.Rules[b.Key]})
	}
	return out
}

// fromRules fills the mode and rules of a form from m. A match without rules
// (from an older hostd, or a version saved before them) shows the defaults and
// leaves the fieldset out, so applying it keeps what the server has.
func (f *Form) fromRules(m servercfg.Match) {
	rules := servercfg.RaceRules{RaceOpen: 1}
	if m.Rules != nil {
		rules, f.RulesPresent = *m.Rules, true
	}
	f.Mode = m.Mode
	if f.Mode == "" {
		f.Mode = servercfg.ModeRaceWeekend
	}
	f.ExtraLap, f.Rules = rules.ExtraLap, map[string]string{}
	for _, b := range servercfg.RuleBounds {
		f.Rules[b.Key] = strconv.Itoa(*b.Of(&rules))
	}
}

// parseRules reads the race rules when the form carries them.
func (f Form) parseRules(m *servercfg.Match, found *problems) {
	if !f.RulesPresent {
		return
	}
	rules := &servercfg.RaceRules{ExtraLap: f.ExtraLap}
	for _, b := range servercfg.RuleBounds {
		n, err := strconv.Atoi(strings.TrimSpace(f.Rules[b.Key]))
		if err != nil {
			found.add(FieldRules, "%s", b.Problem)
		}
		*b.Of(rules) = n
	}
	for _, text := range rules.Problems() {
		if !slices.Contains(*found, Problem{Field: FieldRules, Text: text}) {
			found.add(FieldRules, "%s", text)
		}
	}
	m.Rules = rules
}

// modeFields says which field a mode problem is shown next to.
var modeFields = map[string]string{
	servercfg.RaceWeekendProblem:      FieldSessions,
	servercfg.FreeRoamPracticeProblem: FieldPractice,
	servercfg.FreeRoamOpenProblem:     FieldPractice,
}

// sessionFields are the fields of the sessions; a mode problem is not added
// on top of a problem in any of them.
var sessionFields = []string{FieldPractice, FieldQualify, FieldRace, FieldSessions}

// freeRoam says the form carries the race fieldset and chose free roam.
func (f Form) freeRoam() bool { return f.RulesPresent && f.Mode == servercfg.ModeFreeRoam }

// parseMode sets the mode and checks the sessions fit it. A session already
// refused is not also called missing.
func (f Form) parseMode(m *servercfg.Match, found *problems) {
	if f.Mode != servercfg.ModeRaceWeekend && f.Mode != servercfg.ModeFreeRoam {
		found.add(FieldMode, "%s", ModeProblem)
		return
	}
	m.Mode = f.Mode
	if slices.ContainsFunc(*found, func(p Problem) bool { return slices.Contains(sessionFields, p.Field) }) {
		return
	}
	for _, text := range m.ModeProblems() {
		found.add(modeFields[text], "%s", text)
	}
}

// Option is one choice of a race rule that takes a few values.
type Option struct {
	Value, Label string
	Selected     bool
}

func options(current string, labels ...string) []Option {
	out := make([]Option, len(labels), len(labels)+1)
	known := false
	for i, label := range labels {
		value := strconv.Itoa(i)
		out[i] = Option{Value: value, Label: label, Selected: value == current}
		known = known || out[i].Selected
	}
	if !known {
		out = append(out, Option{Value: current, Label: "Current value " + current + " (out of range)", Selected: true})
	}
	return out
}

// RaceOpenOptions are the choices of [RACE] IS_OPEN.
func (f Form) RaceOpenOptions() []Option {
	return options(f.Rules["IS_OPEN"], "Closed: no one joins until the server restarts", "Open: players can join the race")
}

// StartRuleOptions are the choices of START_RULE.
func (f Form) StartRuleOptions() []Option {
	return options(f.Rules["START_RULE"], "Car locked until the start", "Teleport to the pits", "Drive-through")
}
