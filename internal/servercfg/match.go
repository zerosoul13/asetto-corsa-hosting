package servercfg

import (
	"slices"
	"strconv"
	"strings"
)

// SetMatch writes m into both files and leaves every other key as it was. A
// key is rewritten only when its value changes, and a missing key that would
// be written as 0 or empty stays missing.
//
// entry_list.ini gets exactly m.MaxClients [CAR_n] slots, numbered from 0,
// with the cars of m.Cars in turn. A slot that keeps its model keeps all its
// keys; a slot whose model changes gets skin(model) as its SKIN.
func (s *Server) SetMatch(m Match, skin func(model string) string) {
	doc := s.configFile
	doc.setChanged("SERVER", "NAME", m.Name)
	doc.setChanged("SERVER", "TRACK", m.Track)
	doc.setChanged("SERVER", "CONFIG_TRACK", m.TrackLayout)
	doc.setChanged("SERVER", "CARS", strings.Join(m.Cars, ";"))
	// MAX_CLIENTS counts every slot of the entry list: the players' and the AI's.
	aiSlots := m.AI.count()
	doc.setChanged("SERVER", "MAX_CLIENTS", strconv.Itoa(m.MaxClients+aiSlots+s.foreignAISlots()))

	for _, session := range []struct {
		section, name string
		timed         *TimedSession
	}{{"PRACTICE", "Practice", m.Practice}, {"QUALIFY", "Qualify", m.Qualify}} {
		if session.timed == nil {
			doc.removeSection(session.section)
			continue
		}
		if !doc.hasSection(session.section) {
			doc.Set(session.section, "NAME", session.name)
		}
		doc.setChanged(session.section, "TIME", strconv.Itoa(session.timed.Minutes))
		doc.setChanged(session.section, "IS_OPEN", boolValue(session.timed.Open))
	}
	doc.setRace(m.Race)
	doc.setMode(m)
	doc.setRules(m.Rules)

	s.setEntries(m.Cars, m.MaxClients, aiSlots, skin)
}

// setChanged sets a key only when its value changes, and leaves a missing key
// missing when it would be written as 0 or empty.
func (d *Document) setChanged(section, key, value string) {
	current, ok := d.Get(section, key)
	if ok && current == value || !ok && (value == "" || value == "0") {
		return
	}
	d.Set(section, key, value)
}

// setRace writes the race session, or removes it when race is nil.
func (d *Document) setRace(race *RaceSession) {
	if race == nil {
		d.removeSection("RACE")
		return
	}
	if !d.hasSection("RACE") {
		d.Set("RACE", "NAME", "Race")
		// A new race is open; RaceRules.RaceOpen, when sent, says otherwise.
		d.Set("RACE", "IS_OPEN", "1")
	}
	d.setChanged("RACE", "LAPS", strconv.Itoa(race.Laps))
	d.setChanged("RACE", "TIME", strconv.Itoa(race.Minutes))
	d.setChanged("RACE", "WAIT_TIME", strconv.Itoa(race.WaitSeconds))
}

func (s *Server) setEntries(cars []string, count, aiSlots int, skin func(string) string) {
	doc := s.entryFile
	kept := s.takeForeignAISlots()
	var slots []sectionRange
	for _, section := range doc.sections() {
		if isCarSection(section.name) {
			slots = append(slots, section)
		}
	}
	// Remove from the end so the earlier ranges stay valid.
	for i := len(slots) - 1; i >= count; i-- {
		doc.lines = slices.Delete(doc.lines, slots[i].headerLine, slots[i].endLine)
	}
	slots = slots[:min(len(slots), count)]
	for i, slot := range slots {
		doc.lines[slot.headerLine].text = "[" + carSection(i) + "]"
	}
	if len(cars) == 0 {
		doc.appendSlots(kept, count)
		return
	}
	for i := range count {
		model, name := cars[i%len(cars)], carSection(i)
		if i >= len(slots) {
			doc.appendSection(name, [][2]string{
				{"MODEL", model}, {"SKIN", skin(model)}, {"SPECTATOR_MODE", "0"}, {"DRIVERNAME", ""},
				{"TEAM", ""}, {"GUID", ""}, {"BALLAST", "0"}, {"RESTRICTOR", "0"},
			})
			continue
		}
		if current, _ := doc.Get(name, "MODEL"); current != model {
			doc.Set(name, "MODEL", model)
			doc.Set(name, "SKIN", skin(model))
		}
	}
	doc.appendSlots(kept, count)
	doc.appendAISlots(cars, count+len(kept), aiSlots, skin)
}

func carSection(i int) string { return "CAR_" + strconv.Itoa(i) }

func boolValue(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

func (d *Document) removeSection(name string) {
	sections := d.sections()
	for i := len(sections) - 1; i >= 0; i-- {
		if strings.EqualFold(sections[i].name, name) {
			d.lines = slices.Delete(d.lines, sections[i].headerLine, sections[i].endLine)
		}
	}
}

// appendSection adds a section at the end, after a blank line, and ends it
// with a blank line as AssettoServer's own files do.
func (d *Document) appendSection(name string, keys [][2]string) {
	if n := len(d.lines); n > 0 {
		if d.lines[n-1].ending == "" {
			d.lines[n-1].ending = d.newline
		}
		if strings.TrimSpace(d.lines[n-1].text) != "" {
			d.lines = append(d.lines, iniLine{ending: d.newline})
		}
	}
	d.lines = append(d.lines, iniLine{text: "[" + name + "]", ending: d.newline})
	for _, kv := range keys {
		d.lines = append(d.lines, iniLine{text: kv[0] + "=" + kv[1], ending: d.newline})
	}
	d.lines = append(d.lines, iniLine{ending: d.newline})
}
