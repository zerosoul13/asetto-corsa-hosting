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
	set := func(section, key, value string) {
		current, ok := doc.Get(section, key)
		if ok && current == value || !ok && (value == "" || value == "0") {
			return
		}
		doc.Set(section, key, value)
	}
	set("SERVER", "NAME", m.Name)
	set("SERVER", "TRACK", m.Track)
	set("SERVER", "CONFIG_TRACK", m.TrackLayout)
	set("SERVER", "CARS", strings.Join(m.Cars, ";"))
	// MAX_CLIENTS counts every slot of the entry list: the players' and the AI's.
	aiSlots := m.AI.count()
	foreign := 0
	if !s.aiOwned {
		foreign = s.aiSlots() // hand-made AI slots stay, and stay counted
	}
	set("SERVER", "MAX_CLIENTS", strconv.Itoa(m.MaxClients+aiSlots+foreign))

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
		set(session.section, "TIME", strconv.Itoa(session.timed.Minutes))
		set(session.section, "IS_OPEN", boolValue(session.timed.Open))
	}

	if m.Race == nil {
		doc.removeSection("RACE")
	} else {
		if !doc.hasSection("RACE") {
			doc.Set("RACE", "NAME", "Race")
			// Race IS_OPEN has a third value (2: join until 20 s before the
			// start), so the form does not edit it; a new race is open.
			doc.Set("RACE", "IS_OPEN", "1")
		}
		set("RACE", "LAPS", strconv.Itoa(m.Race.Laps))
		set("RACE", "TIME", strconv.Itoa(m.Race.Minutes))
		set("RACE", "WAIT_TIME", strconv.Itoa(m.Race.WaitSeconds))
	}

	s.setEntries(m.Cars, m.MaxClients, aiSlots, skin)
}

func (s *Server) setEntries(cars []string, count, aiSlots int, skin func(string) string) {
	doc := s.entryFile
	kept := doc.takeAISlots()
	if s.aiOwned {
		kept = nil // ours: rewritten below from the match
	}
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
