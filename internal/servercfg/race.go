package servercfg

import (
	"fmt"
	"strconv"
)

// Session modes of a match. A match with an empty Mode comes from a sender
// that does not know them, and SetMatch leaves the keys they set alone.
const (
	// ModeRaceWeekend runs practice, qualify and race in order and loops.
	ModeRaceWeekend = "race_weekend"
	// ModeFreeRoam is one practice that never ends: no qualify, no race.
	ModeFreeRoam = "free_roam"
)

// Why a match's sessions do not fit its mode.
const (
	RaceWeekendProblem      = "A race weekend needs a race: give the race a length above 0."
	FreeRoamPracticeProblem = "Free roam needs a practice: give practice a length above 0."
	FreeRoamSessionsProblem = "Free roam has no qualify and no race."
	PitWindowProblem        = "The pit window must close after it opens. Set both to 0 for no pit window."
)

// Upper bounds of the race rules. AssettoServer 0.0.54 reads each as a C#
// int, short or byte (Server/Configuration/ServerConfiguration.cs); these keep
// them to values that make sense for a race.
const (
	MaxRaceOverTime       = 3600 // seconds
	MaxResultScreenTime   = 3600 // seconds
	MaxReversedGrid       = 64   // positions; -1 reverses them all
	MaxQualifyWaitPercent = 1000 // percent of the best lap
	MaxPitWindow          = 240  // laps, or minutes in a timed race
)

// RaceRules says how a race starts and ends. A nil *RaceRules in a match
// comes from a sender that does not know the rules: SetMatch keeps their keys.
type RaceRules struct {
	// RaceOpen is [RACE] IS_OPEN: 0 closed, 1 open, 2 open until 20 s before
	// the start. AssettoServer 0.0.54 reads it as a bool, so 2 means open.
	RaceOpen int `json:"raceOpen"`
	// The rest are [SERVER] keys.
	OverTimeSeconds     int  `json:"overTimeSeconds"`     // RACE_OVER_TIME
	ResultScreenSeconds int  `json:"resultScreenSeconds"` // RESULT_SCREEN_TIME
	ReversedGrid        int  `json:"reversedGrid"`        // REVERSED_GRID_RACE_POSITIONS: 0 off, -1 all, n the top n
	ExtraLap            bool `json:"extraLap"`            // RACE_EXTRA_LAP, for a timed race
	QualifyWaitPercent  int  `json:"qualifyWaitPercent"`  // QUALIFY_MAX_WAIT_PERC
	StartRule           int  `json:"startRule"`           // START_RULE: 0 car locked, 1 teleport to pits, 2 drive-through
	PitWindowStart      int  `json:"pitWindowStart"`      // RACE_PIT_WINDOW_START
	PitWindowEnd        int  `json:"pitWindowEnd"`        // RACE_PIT_WINDOW_END
}

// RuleBound is one numeric race rule: where it lives in server_cfg.ini, what
// the form calls it and the values it may take.
type RuleBound struct {
	Section, Key string
	// Problem is the sentence a value out of bounds gets.
	Problem  string
	Min, Max int
	field    func(*RaceRules) *int
}

// Of returns the rule's value in r, for reading and setting.
func (b RuleBound) Of(r *RaceRules) *int { return b.field(r) }

// RuleBounds lists the numeric race rules in the order SetMatch writes them.
var RuleBounds = []RuleBound{
	{"RACE", "IS_OPEN", "Joining the race must be 0, 1 or 2.", 0, 2, func(r *RaceRules) *int { return &r.RaceOpen }},
	{"SERVER", "RACE_OVER_TIME", wholeNumber("Time after the winner finishes", 0, MaxRaceOverTime, " seconds"), 0, MaxRaceOverTime, func(r *RaceRules) *int { return &r.OverTimeSeconds }},
	{"SERVER", "RESULT_SCREEN_TIME", wholeNumber("Results screen time", 0, MaxResultScreenTime, " seconds"), 0, MaxResultScreenTime, func(r *RaceRules) *int { return &r.ResultScreenSeconds }},
	{"SERVER", "REVERSED_GRID_RACE_POSITIONS", wholeNumber("Reversed grid positions", -1, MaxReversedGrid, ""), -1, MaxReversedGrid, func(r *RaceRules) *int { return &r.ReversedGrid }},
	{"SERVER", "QUALIFY_MAX_WAIT_PERC", wholeNumber("Qualify wait", 0, MaxQualifyWaitPercent, " %"), 0, MaxQualifyWaitPercent, func(r *RaceRules) *int { return &r.QualifyWaitPercent }},
	{"SERVER", "START_RULE", "Jump start penalty must be 0, 1 or 2.", 0, 2, func(r *RaceRules) *int { return &r.StartRule }},
	{"SERVER", "RACE_PIT_WINDOW_START", wholeNumber("Pit window opens", 0, MaxPitWindow, ""), 0, MaxPitWindow, func(r *RaceRules) *int { return &r.PitWindowStart }},
	{"SERVER", "RACE_PIT_WINDOW_END", wholeNumber("Pit window closes", 0, MaxPitWindow, ""), 0, MaxPitWindow, func(r *RaceRules) *int { return &r.PitWindowEnd }},
}

// extraLapKey is RACE_EXTRA_LAP, the one race rule that is a flag.
const extraLapKey = "RACE_EXTRA_LAP"

func wholeNumber(label string, lo, hi int, unit string) string {
	return fmt.Sprintf("%s must be a whole number from %d to %d%s.", label, lo, hi, unit)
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
		if m.Race == nil {
			return []string{RaceWeekendProblem}
		}
	case ModeFreeRoam:
		if m.Practice == nil {
			return []string{FreeRoamPracticeProblem}
		}
		if m.Qualify != nil || m.Race != nil {
			return []string{FreeRoamSessionsProblem}
		}
	default:
		return []string{fmt.Sprintf("Unknown session mode %q.", m.Mode)}
	}
	return nil
}

// ModeLabel names a session mode for people; "" for an unknown one.
func ModeLabel(mode string) string {
	return map[string]string{ModeRaceWeekend: "Race weekend", ModeFreeRoam: "Free roam"}[mode]
}

var (
	raceOpenWords  = []string{"closed", "open", "open until 20 s before the start"}
	startRuleWords = []string{"car locked until the start", "teleport to the pits", "drive-through"}
)

// Summary says the rules in words, one line each, for people who cannot edit them.
func (r *RaceRules) Summary() []string {
	if r == nil {
		return nil
	}
	return []string{
		"Joining the race: " + word(raceOpenWords, r.RaceOpen),
		"Time after the winner finishes: " + strconv.Itoa(r.OverTimeSeconds) + " s",
		"Results screen: " + strconv.Itoa(r.ResultScreenSeconds) + " s",
		"Reversed grid: " + reversedGridWords(r.ReversedGrid),
		"Extra lap after a timed race: " + map[bool]string{true: "yes", false: "no"}[r.ExtraLap],
		"Qualify wait: " + strconv.Itoa(r.QualifyWaitPercent) + " % of the best lap",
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

func reversedGridWords(n int) string {
	switch {
	case n < 0:
		return "all positions"
	case n == 0:
		return "off"
	}
	return "top " + strconv.Itoa(n)
}

func pitWindowWords(start, end int) string {
	if start == 0 && end == 0 {
		return "none"
	}
	return strconv.Itoa(start) + " to " + strconv.Itoa(end)
}

// modeOf is the mode a session set reads as: one practice alone is free roam.
func modeOf(m Match) string {
	if m.Practice != nil && m.Qualify == nil && m.Race == nil {
		return ModeFreeRoam
	}
	return ModeRaceWeekend
}

// readRules reads the race rules. Without [RACE], RaceOpen is 1, what a new
// [RACE] gets, so a form that adds the race starts from an open one.
func readRules(doc *Document) (*RaceRules, error) {
	rules := &RaceRules{ExtraLap: assettoBool(sectionValue(doc, "SERVER", extraLapKey))}
	for _, b := range RuleBounds {
		v, err := readInt(doc, b.Section, b.Key)
		if err != nil {
			return nil, err
		}
		*b.Of(rules) = v
	}
	if !doc.hasSection("RACE") {
		rules.RaceOpen = 1
	}
	return rules, nil
}

// assettoBool reads a flag as AssettoServer does: anything but empty or 0 is on.
func assettoBool(value string) bool { return value != "" && value != "0" }

// setMode writes the keys a session mode decides. Both modes loop the
// sessions and run in pickup mode with an open entry list, so friends take any
// free slot; free roam's practice never ends.
func (d *Document) setMode(m Match) {
	if m.Mode == "" {
		return
	}
	d.setChanged("SERVER", "LOOP_MODE", "1")
	d.setChanged("SERVER", "PICKUP_MODE_ENABLED", "1")
	d.setChanged("SERVER", "LOCKED_ENTRY_LIST", "0")
	if m.Practice != nil {
		d.setChanged("PRACTICE", "INFINITE", boolValue(m.Mode == ModeFreeRoam))
	}
}

// setRules writes the race rules; [RACE] IS_OPEN only while there is a race.
func (d *Document) setRules(r *RaceRules) {
	if r == nil {
		return
	}
	for _, b := range RuleBounds {
		if b.Section == "RACE" && !d.hasSection("RACE") {
			continue
		}
		d.setChanged(b.Section, b.Key, strconv.Itoa(*b.Of(r)))
	}
	d.setChanged("SERVER", extraLapKey, boolValue(r.ExtraLap))
}
