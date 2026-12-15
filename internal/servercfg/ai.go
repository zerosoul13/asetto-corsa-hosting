package servercfg

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Difficulties are the AI difficulty levels a match may choose, easiest first.
// The names are the ones RubberbandPlugin's Difficulty option accepts; Custom
// is left out on purpose (issue #183).
var Difficulties = []string{"Easy", "Medium", "Hard", "Expert", "Impossible"}

// extraFileName is AssettoServer's extra_cfg.yml, next to server_cfg.ini.
const extraFileName = "extra_cfg.yml"

// MaxAISlots bounds how many AI cars a match asks for, whatever the layout's
// pit box count says.
const MaxAISlots = 32

// aiEntryMode is the value of the AI key of an entry_list.ini slot that is
// always driven by AssettoServer's AI. AssettoServer's entry list reads the
// key AI as None, Auto or Fixed (Server/Configuration/Kunos/EntryList.cs,
// `[IniField("AI")]`, enum AiMode); a Fixed slot is never offered to players.
const aiEntryMode = "fixed"

// AISetup is the AI opponents of a match. A nil *AISetup means no AI.
type AISetup struct {
	// Slots is the number of AI cars, on top of Match.MaxClients player slots.
	Slots int `json:"slots"`
	// Difficulty is one of Difficulties.
	Difficulty string `json:"difficulty"`
	// Overtaking lets the AI take free neighbouring lines to pass.
	Overtaking bool `json:"overtaking"`
}

// UnknownLayoutProblem is why AI is refused on a layout without known pit boxes.
const UnknownLayoutProblem = "Choose a layout with known pit boxes."

// ForeignAIProblem is why AI is refused when the entry list has AI slots we did not write.
const ForeignAIProblem = "This server already has AI slots set up by hand (AI=fixed in entry_list.ini)."

// Problems lists what is wrong with a for a match of players players on a
// layout with pitboxes pit boxes (0 when unknown, which refuses AI). A nil a has none.
func (a *AISetup) Problems(players, pitboxes int) []string {
	if a == nil {
		return nil
	}
	var found []string
	if pitboxes <= 0 {
		return []string{UnknownLayoutProblem}
	}
	limit := min(MaxAISlots, pitboxes-players)
	switch {
	case limit < 1:
		found = append(found, fmt.Sprintf("There is no pit box left for an AI car: the layout has %d pit boxes and %d players. Lower the number of players.", pitboxes, players))
	case a.Slots < 1 || a.Slots > limit:
		found = append(found, fmt.Sprintf("AI cars must be a whole number from 1 to %d.", limit))
	}
	if !slices.Contains(Difficulties, a.Difficulty) {
		found = append(found, "Choose an AI difficulty: "+strings.Join(Difficulties, ", ")+".")
	}
	return found
}

// Summary says the setup in a few words: "Hard, 5 cars".
func (a *AISetup) Summary() string {
	if a == nil {
		return ""
	}
	cars := "cars"
	if a.Slots == 1 {
		cars = "car"
	}
	return a.Difficulty + ", " + strconv.Itoa(a.Slots) + " " + cars
}

// isAISlot reports whether entry_list.ini section name is an AI-driven slot.
func (d *Document) isAISlot(name string) bool {
	value, _ := d.Get(name, "AI")
	return isCarSection(name) && strings.EqualFold(value, aiEntryMode)
}

// aiSlots counts the AI-driven slots of the entry list.
func (s *Server) aiSlots() int {
	n := 0
	for _, section := range s.entryFile.sections() {
		if s.entryFile.isAISlot(section.name) {
			n++
		}
	}
	return n
}

// takeAISlots removes every AI-driven slot from the entry list and returns
// their lines, in order, one block per slot.
func (d *Document) takeAISlots() [][]iniLine {
	var taken [][]iniLine
	sections := d.sections()
	for i := len(sections) - 1; i >= 0; i-- {
		if d.isAISlot(sections[i].name) {
			taken = append([][]iniLine{slices.Clone(d.lines[sections[i].headerLine:sections[i].endLine])}, taken...)
			d.lines = slices.Delete(d.lines, sections[i].headerLine, sections[i].endLine)
		}
	}
	return taken
}

// appendSlots adds blocks taken by takeAISlots back at the end, renumbered from first.
func (d *Document) appendSlots(blocks [][]iniLine, first int) {
	for i, block := range blocks {
		if n := len(d.lines); n > 0 && d.lines[n-1].ending == "" {
			d.lines[n-1].ending = d.newline
		}
		block[0].text = "[" + carSection(first+i) + "]"
		d.lines = append(d.lines, block...)
	}
}

// count is the number of AI slots a asks for; a nil a asks for none.
func (a *AISetup) count() int {
	if a == nil {
		return 0
	}
	return a.Slots
}

// appendAISlots adds slots AI-driven entries numbered from first, with the cars in turn.
func (d *Document) appendAISlots(cars []string, first, slots int, skin func(string) string) {
	for i := range slots {
		model := cars[i%len(cars)]
		d.appendSection(carSection(first+i), [][2]string{
			{"MODEL", model}, {"SKIN", skin(model)}, {"SPECTATOR_MODE", "0"}, {"DRIVERNAME", ""},
			{"TEAM", ""}, {"GUID", ""}, {"BALLAST", "0"}, {"RESTRICTOR", "0"}, {"AI", aiEntryMode},
		})
	}
}

// foreignAISlots counts the hand-made AI slots, which stay and stay counted in
// MAX_CLIENTS. It is 0 when the AI slots are ours.
func (s *Server) foreignAISlots() int {
	if s.aiOwned {
		return 0
	}
	return s.aiSlots()
}

// takeForeignAISlots takes every AI slot out of the entry list and returns the
// hand-made ones to put back after the players. Ours are rewritten from the match.
func (s *Server) takeForeignAISlots() [][]iniLine {
	taken := s.entryFile.takeAISlots()
	if s.aiOwned {
		return nil
	}
	return taken
}
