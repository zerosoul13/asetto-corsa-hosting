// Package matchform turns the match setup form into a servercfg.Match. hostd's
// local screen and appd's portal both parse their form here, so the same input
// produces the same server_cfg.ini on either path.
package matchform

import (
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

// Bounds of the form. Without a known pit box count, a layout takes at most
// DefaultMaxClients players.
const (
	MaxNameRunes      = 64
	DefaultMaxClients = 64
	MaxSessionMinutes = 240
	MaxRaceLaps       = 200
	MaxWaitSeconds    = 300
	// What the AI controls show before anyone chose.
	DefaultAISlots      = 5
	DefaultAIDifficulty = "Medium"
)

// Field names a form control, so a problem can be shown next to it.
const (
	FieldName     = "name"
	FieldTrack    = "track"
	FieldCars     = "cars"
	FieldPlayers  = "max_clients"
	FieldPractice = "practice"
	FieldQualify  = "qualify"
	FieldRace     = "race"
	FieldSessions = "sessions"
	FieldAI       = "ai"
	FieldMode     = "mode"
	FieldRules    = "rules"
	FieldNone     = "" // not about one field
)

// Problem is one thing wrong with a submission, and the field it is about.
type Problem struct {
	Field string
	Text  string
}

// Texts returns the problems' text.
func Texts(problems []Problem) []string {
	out := make([]string, len(problems))
	for i, p := range problems {
		out[i] = p.Text
	}
	return out
}

// Layout is one choosable layout of a track. A single-layout track has one
// Layout with an empty ID, which is how the server config names it. Pitboxes
// is 0 when unknown.
type Layout struct {
	ID, Name string
	Pitboxes int
}

// Track is an installed track and its layouts.
type Track struct {
	ID      string
	Layouts []Layout
}

// Catalog is what a form may choose from: the installed car ids and tracks.
type Catalog struct {
	Cars   []string
	Tracks []Track
}

// Form is the match form as text, as submitted or as read from disk, so a
// rejected submission renders again exactly as the operator left it.
type Form struct {
	Name, Track, MaxClients         string
	Cars                            map[string]bool
	PracticeMinutes, QualifyMinutes string
	PracticeOpen, QualifyOpen       bool
	RaceMode, RaceLength, RaceWait  string
	// The AI opponents. The slots and difficulty keep a value while AI is off,
	// so the controls show the last choice.
	AIOn, AIOvertaking    bool
	AISlots, AIDifficulty string
	// AIPresent says the form carries the AI fieldset (the hidden ai_form
	// marker). Only such a form may change AI: one without it (hostd's local
	// form, or a portal page whose server cannot do AI) keeps AIKeep, the AI
	// the server has now, so omitting the fieldset never turns AI off.
	AIPresent bool
	AIKeep    *servercfg.AISetup
	// The session mode and race rules. Rules holds each numeric rule's text
	// by its server_cfg.ini key. RulesPresent says the form carries their
	// fieldset (the hidden race_form marker); without it, as on a portal page
	// for an older hostd, the match carries neither and hostd keeps both.
	Mode         string
	Rules        map[string]string
	ExtraLap     bool
	RulesPresent bool
}

// TrackKey is the form value of one layout: the track folder, then "/" and the
// layout folder when the track has several. Folder names hold no "/".
func TrackKey(track, layout string) string {
	if layout == "" {
		return track
	}
	return track + "/" + layout
}

// FromMatch fills a form from a match.
func FromMatch(m servercfg.Match) Form {
	f := Form{
		Name: m.Name, Track: TrackKey(m.Track, m.TrackLayout), MaxClients: strconv.Itoa(m.MaxClients),
		Cars: map[string]bool{}, PracticeMinutes: "0", QualifyMinutes: "0",
		RaceMode: "laps", RaceLength: "0", RaceWait: "60",
		AISlots: strconv.Itoa(DefaultAISlots), AIDifficulty: DefaultAIDifficulty,
	}
	f.AIPresent = true // a match states its AI, on or off
	f.fromRules(m)
	if ai := m.AI; ai != nil {
		f.AIOn, f.AISlots, f.AIDifficulty, f.AIOvertaking = true, strconv.Itoa(ai.Slots), ai.Difficulty, ai.Overtaking
	}
	for _, car := range m.Cars {
		f.Cars[car] = true
	}
	if p := m.Practice; p != nil {
		f.PracticeMinutes, f.PracticeOpen = strconv.Itoa(p.Minutes), p.Open
	}
	if q := m.Qualify; q != nil {
		f.QualifyMinutes, f.QualifyOpen = strconv.Itoa(q.Minutes), q.Open
	}
	if r := m.Race; r != nil {
		f.RaceLength, f.RaceWait = strconv.Itoa(r.Laps), strconv.Itoa(r.WaitSeconds)
		if r.Laps == 0 && r.Minutes > 0 {
			f.RaceMode, f.RaceLength = "minutes", strconv.Itoa(r.Minutes)
		}
	}
	return f
}

// FromValues reads a form from posted values.
func FromValues(v url.Values) Form {
	f := Form{
		Name: v.Get("name"), Track: v.Get("track"), MaxClients: v.Get("max_clients"), Cars: map[string]bool{},
		PracticeMinutes: v.Get("practice_minutes"), PracticeOpen: v.Get("practice_open") != "",
		QualifyMinutes: v.Get("qualify_minutes"), QualifyOpen: v.Get("qualify_open") != "",
		RaceMode: v.Get("race_mode"), RaceLength: v.Get("race_length"), RaceWait: v.Get("race_wait"),
		AIOn: v.Get("ai_on") != "", AISlots: v.Get("ai_slots"), AIDifficulty: v.Get("ai_difficulty"),
		AIOvertaking: v.Get("ai_overtaking") != "", AIPresent: v.Get("ai_form") != "",
		Mode: v.Get("session_mode"), ExtraLap: v.Get(ExtraLapName) != "", RulesPresent: v.Get("race_form") != "",
		Rules: map[string]string{},
	}
	for _, b := range servercfg.RuleBounds {
		f.Rules[b.Key] = v.Get(RuleName(b.Key))
	}
	for _, car := range v["car"] {
		f.Cars[car] = true
	}
	return f
}

type problems []Problem

func (p *problems) add(field, format string, args ...any) {
	*p = append(*p, Problem{Field: field, Text: fmt.Sprintf(format, args...)})
}

// Parse turns the form into a Match, accepting only what cat holds. It never
// trusts the form: every choice is looked up, every number bounded.
func (f Form) Parse(cat Catalog) (servercfg.Match, []Problem) {
	var m servercfg.Match
	var found problems
	f.parseName(&m, &found)
	layout := f.parseTrack(&m, cat, &found)
	f.parseCars(&m, cat, &found)
	f.parsePlayers(&m, layout, &found)
	f.parseSessions(&m, &found)
	f.parseRules(&m, &found)
	f.parseAI(&m, layout, &found)
	return m, found
}

func (f Form) parseName(m *servercfg.Match, found *problems) {
	m.Name = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, f.Name))
	switch {
	case m.Name == "":
		found.add(FieldName, "The server name must not be empty.")
	case utf8.RuneCountInString(m.Name) > MaxNameRunes:
		found.add(FieldName, "The server name must be at most %d characters.", MaxNameRunes)
	}
}

func (f Form) parseTrack(m *servercfg.Match, cat Catalog, found *problems) *Layout {
	var layout *Layout
	for i := range cat.Tracks {
		for j, l := range cat.Tracks[i].Layouts {
			if TrackKey(cat.Tracks[i].ID, l.ID) == f.Track {
				m.Track, m.TrackLayout, layout = cat.Tracks[i].ID, l.ID, &cat.Tracks[i].Layouts[j]
			}
		}
	}
	switch {
	case f.Track == "":
		found.add(FieldTrack, "Choose a track.")
	case layout == nil:
		found.add(FieldTrack, "The track %q is not installed.", f.Track)
	}
	return layout
}

func (f Form) parseCars(m *servercfg.Match, cat Catalog, found *problems) {
	installed := map[string]bool{}
	for _, car := range cat.Cars {
		installed[car] = true
		if f.Cars[car] {
			m.Cars = append(m.Cars, car)
		}
	}
	for _, car := range slices.Sorted(maps.Keys(f.Cars)) {
		if !installed[car] {
			found.add(FieldCars, "The car %q is not installed.", car)
		}
	}
	if len(f.Cars) == 0 {
		found.add(FieldCars, "Choose at least one car.")
	}
}

func (f Form) parsePlayers(m *servercfg.Match, layout *Layout, found *problems) {
	limit := DefaultMaxClients
	if layout != nil && layout.Pitboxes > 0 {
		limit = layout.Pitboxes
	}
	var ok bool
	if m.MaxClients, ok = bounded(f.MaxClients, 1, limit); ok {
		return
	}
	if limit == DefaultMaxClients {
		found.add(FieldPlayers, "Max players must be a whole number from 1 to %d.", limit)
	} else {
		found.add(FieldPlayers, "%s has %d pit boxes. Choose at most %d players.", layout.Name, limit, limit)
	}
}

func (f Form) parseSessions(m *servercfg.Match, found *problems) {
	timed := func(field, label, raw string, open bool) *servercfg.TimedSession {
		minutes, valid := bounded(raw, 0, MaxSessionMinutes)
		if !valid {
			found.add(field, "%s minutes must be a whole number from 0 to %d.", label, MaxSessionMinutes)
		}
		if minutes == 0 {
			return nil
		}
		return &servercfg.TimedSession{Minutes: minutes, Open: open}
	}
	m.Practice = timed(FieldPractice, "Practice", f.PracticeMinutes, f.PracticeOpen)
	if !f.freeRoam() { // free roam drops qualify and race, so it does not check them
		m.Qualify = timed(FieldQualify, "Qualify", f.QualifyMinutes, f.QualifyOpen)
		m.Race = f.parseRace(found)
	}
	if f.RulesPresent {
		f.parseMode(m, found)
		return
	}
	if m.Practice == nil && m.Qualify == nil && m.Race == nil && len(*found) == 0 {
		found.add(FieldSessions, "%s", servercfg.RaceWeekendProblem)
	}
}

func (f Form) parseRace(found *problems) *servercfg.RaceSession {
	race := &servercfg.RaceSession{}
	var ok bool
	if race.WaitSeconds, ok = bounded(f.RaceWait, 0, MaxWaitSeconds); !ok {
		found.add(FieldRace, "The race wait time must be a whole number of seconds from 0 to %d.", MaxWaitSeconds)
	}
	length := 0
	switch f.RaceMode {
	case "laps":
		if length, ok = bounded(f.RaceLength, 0, MaxRaceLaps); !ok {
			found.add(FieldRace, "Race laps must be a whole number from 0 to %d.", MaxRaceLaps)
		}
		race.Laps = length
	case "minutes":
		if length, ok = bounded(f.RaceLength, 0, MaxSessionMinutes); !ok {
			found.add(FieldRace, "Race minutes must be a whole number from 0 to %d.", MaxSessionMinutes)
		}
		race.Minutes = length
	default:
		found.add(FieldRace, "Choose whether the race lasts a number of laps or minutes.")
	}
	if length > 0 {
		return race
	}
	return nil
}

func bounded(raw string, lo, hi int) (int, bool) {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n < lo || n > hi {
		return 0, false
	}
	return n, true
}

// parseAI reads the AI opponents. With AI off, whatever the other AI fields hold
// is ignored. The cars fit the layout's pit boxes next to the players.
func (f Form) parseAI(m *servercfg.Match, layout *Layout, found *problems) {
	if !f.AIPresent {
		if f.AIKeep != nil {
			kept := *f.AIKeep
			f.checkAI(m, layout, &kept, true, found)
		}
		return
	}
	if !f.AIOn {
		return
	}
	ai := &servercfg.AISetup{Difficulty: f.AIDifficulty, Overtaking: f.AIOvertaking}
	slots, ok := bounded(f.AISlots, 1, servercfg.MaxAISlots)
	if !ok {
		found.add(FieldAI, "AI cars must be a whole number from 1 to %d.", servercfg.MaxAISlots)
		slots = 1
	}
	ai.Slots = slots
	f.checkAI(m, layout, ai, ok, found)
}

// checkAI sets ai as the match's AI after checking it fits the players and the
// layout's pit boxes. slotsOK false hides the slot-count message already given.
func (f Form) checkAI(m *servercfg.Match, layout *Layout, ai *servercfg.AISetup, slotsOK bool, found *problems) {
	pitboxes := 0
	if layout != nil {
		pitboxes = layout.Pitboxes
	}
	for _, text := range ai.Problems(m.MaxClients, pitboxes) {
		if slotsOK || !strings.HasPrefix(text, "AI cars") {
			found.add(FieldAI, "%s", text)
		}
	}
	m.AI = ai
}
