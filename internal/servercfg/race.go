package servercfg

import (
	"fmt"
	"strconv"
)

// Session modes of a match. A match with an empty Mode comes from a sender
// that does not know them, and SetMatch leaves the keys they set alone.
const (
	// ModeRaceWeekend runs the sessions it has (practice, qualify, race) in order.
	ModeRaceWeekend = "race_weekend"
	// ModeFreeRoam is one open practice that never ends: no qualify, no race.
	ModeFreeRoam = "free_roam"
)

// Why a match's sessions do not fit its mode.
const (
	RaceWeekendProblem      = "Choose at least one session: give practice, qualify or the race a length above 0."
	FreeRoamPracticeProblem = "Free roam needs a practice: give practice a length above 0."
	FreeRoamOpenProblem     = "Free roam needs players to be able to join during practice."
	FreeRoamSessionsProblem = "Free roam has no qualify and no race."
	PitWindowProblem        = "The pit window must close after it opens. Set both to 0 for no pit window."
)

// MaxPitWindow bounds the pit window: laps, or minutes in a timed race.
const MaxPitWindow = 240

// RaceRules says how a race starts. Only keys AssettoServer 0.0.54 acts on are
// here; on that version a race never ends by itself, so the keys about its
// end do nothing and are left as they are. A nil *RaceRules in a match comes
// from a sender that does not know the rules: SetMatch keeps their keys.
type RaceRules struct {
	// RaceOpen is [RACE] IS_OPEN: 0 closed, 1 open. AssettoServer 0.0.54
	// reads it as a flag (anything but "0" is open).
	RaceOpen int `json:"raceOpen"`
	// The rest are [SERVER] keys.
	ExtraLap       bool `json:"extraLap"`       // RACE_EXTRA_LAP, for a timed race
	StartRule      int  `json:"startRule"`      // START_RULE: 0 car locked, 1 teleport to pits, 2 drive-through
	PitWindowStart int  `json:"pitWindowStart"` // RACE_PIT_WINDOW_START
	PitWindowEnd   int  `json:"pitWindowEnd"`   // RACE_PIT_WINDOW_END
}

// RuleBound is one numeric race rule: where it lives in server_cfg.ini, what
// the form calls it and the values it may take. A Flag is read as
// AssettoServer reads a bool.
type RuleBound struct {
	Section, Key string
	// Problem is the sentence a value out of bounds gets.
	Problem  string
	Min, Max int
	Flag     bool
	field    func(*RaceRules) *int
}

// Of returns the rule's value in r, for reading and setting.
func (b RuleBound) Of(r *RaceRules) *int { return b.field(r) }

// read is the rule's value in doc. A missing or unparsable number reads as 0,
// so a value AssettoServer would refuse never stops the config from loading.
func (b RuleBound) read(doc *Document) int {
	raw := sectionValue(doc, b.Section, b.Key)
	if b.Flag {
		return boolInt(assettoBool(raw))
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 0
	}
	return n
}

// RuleBounds lists the numeric race rules in the order SetMatch writes them.
var RuleBounds = []RuleBound{
	{"RACE", "IS_OPEN", "Joining the race must be 0 (closed) or 1 (open).", 0, 1, true, func(r *RaceRules) *int { return &r.RaceOpen }},
	{"SERVER", "START_RULE", "Jump start penalty must be 0, 1 or 2.", 0, 2, false, func(r *RaceRules) *int { return &r.StartRule }},
	{"SERVER", "RACE_PIT_WINDOW_START", wholeNumber("Pit window opens"), 0, MaxPitWindow, false, func(r *RaceRules) *int { return &r.PitWindowStart }},
	{"SERVER", "RACE_PIT_WINDOW_END", wholeNumber("Pit window closes"), 0, MaxPitWindow, false, func(r *RaceRules) *int { return &r.PitWindowEnd }},
}

// extraLapKey is RACE_EXTRA_LAP, the race rule that is a checkbox.
const extraLapKey = "RACE_EXTRA_LAP"

func wholeNumber(label string) string {
	return fmt.Sprintf("%s must be a whole number from 0 to %d.", label, MaxPitWindow)
}

// Problems lists the rules out of bounds. A nil r has none.
func (r *RaceRules) Problems() []string {
	if r == nil {
		return nil
	}
	var found []string
	for _, b := range RuleBounds {
		if v := *b.Of(r); v < b.Min || v > b.Max {
			found = append(found, b.Problem)
		}
	}
	if r.PitWindowStart != 0 && r.PitWindowStart >= r.PitWindowEnd {
		found = append(found, PitWindowProblem)
	}
	return found
}

// ModeProblems lists why m's sessions do not fit its mode.
func (m Match) ModeProblems() []string {
	switch m.Mode {
	case "":
		return nil
	case ModeRaceWeekend:
		if m.Practice == nil && m.Qualify == nil && m.Race == nil {
			return []string{RaceWeekendProblem}
		}
	case ModeFreeRoam:
		return m.freeRoamProblems()
	default:
		return []string{fmt.Sprintf("Unknown session mode %q.", m.Mode)}
	}
	return nil
}

func (m Match) freeRoamProblems() []string {
	switch {
	case m.Practice == nil:
		return []string{FreeRoamPracticeProblem}
	case !m.Practice.Open:
		return []string{FreeRoamOpenProblem}
	case m.Qualify != nil || m.Race != nil:
		return []string{FreeRoamSessionsProblem}
	}
	return nil
}

// ModeLabel names a session mode for people; "" for an unknown one.
func ModeLabel(mode string) string {
	return map[string]string{ModeRaceWeekend: "Race weekend", ModeFreeRoam: "Free roam"}[mode]
}

var (
	raceOpenWords  = []string{"closed, no one joins until the server restarts", "open"}
	startRuleWords = []string{"car locked until the start", "teleport to the pits", "drive-through"}
)

// Summary says the rules in words, one line each, for people who cannot edit them.
func (r *RaceRules) Summary() []string {
	if r == nil {
		return nil
	}
	return []string{
		"Joining the race: " + word(raceOpenWords, r.RaceOpen),
		"Extra lap after a timed race: " + map[bool]string{true: "yes", false: "no"}[r.ExtraLap],
		"Jump start penalty: " + word(startRuleWords, r.StartRule),
		"Pit window: " + pitWindowWords(r.PitWindowStart, r.PitWindowEnd),
	}
}

// word is words[i], or the number itself when out of range.
func word(words []string, i int) string {
	if i < 0 || i >= len(words) {
		return strconv.Itoa(i)
	}
	return words[i]
}

func pitWindowWords(start, end int) string {
	if start == 0 && end == 0 {
		return "none"
	}
	return strconv.Itoa(start) + " to " + strconv.Itoa(end)
}

// modeOf is the mode the file reads as: an infinite practice alone is free
// roam, anything else a race weekend.
func modeOf(doc *Document, m Match) string {
	if m.Practice != nil && m.Qualify == nil && m.Race == nil && assettoBool(sectionValue(doc, "PRACTICE", "INFINITE")) {
		return ModeFreeRoam
	}
	return ModeRaceWeekend
}

// readRules reads the race rules. Without [RACE], RaceOpen is 1, what a new
// [RACE] gets, so a form that adds the race starts from an open one.
func readRules(doc *Document) *RaceRules {
	rules := &RaceRules{ExtraLap: assettoBool(sectionValue(doc, "SERVER", extraLapKey))}
	for _, b := range RuleBounds {
		*b.Of(rules) = b.read(doc)
	}
	if !doc.hasSection("RACE") {
		rules.RaceOpen = 1
	}
	return rules
}

// assettoBool reads a flag as AssettoServer does: anything but empty or 0 is on.
func assettoBool(value string) bool { return value != "" && value != "0" }

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// setMode writes the one key a session mode decides on AssettoServer 0.0.54:
// free roam's practice never ends.
func (d *Document) setMode(m Match) {
	if m.Mode != "" && m.Practice != nil {
		d.setChanged("PRACTICE", "INFINITE", boolValue(m.Mode == ModeFreeRoam))
	}
}

// setRules writes the race rules; [RACE] IS_OPEN only while there is a race.
// A key is written only when the value it reads as changes, so a value
// AssettoServer reads the same way (IS_OPEN=true, an unparsable number) stays.
func (d *Document) setRules(r *RaceRules) {
	if r == nil {
		return
	}
	for _, b := range RuleBounds {
		if b.Section == "RACE" && !d.hasSection("RACE") || b.read(d) == *b.Of(r) {
			continue
		}
		d.Set(b.Section, b.Key, strconv.Itoa(*b.Of(r)))
	}
	if assettoBool(sectionValue(d, "SERVER", extraLapKey)) != r.ExtraLap {
		d.Set("SERVER", extraLapKey, boolValue(r.ExtraLap))
	}
}
