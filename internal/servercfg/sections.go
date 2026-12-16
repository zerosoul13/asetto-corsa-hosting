package servercfg

import (
	"errors"
	"slices"
	"strings"
)

// ErrBadSection is returned by PutSections for a TakenSection that is not
// exactly one section of its name.
var ErrBadSection = errors.New("servercfg: not one whole section")

// TakenSection is one section cut out of a Document, verbatim: its header,
// keys, comments and the blank lines up to the next section, with their line
// endings. Before names the first section after it that was not taken, ""
// when it was at the end, so PutSections can put it back where it was.
type TakenSection struct {
	Name   string `json:"name"`
	Text   string `json:"text"`
	Before string `json:"before,omitempty"`
}

// HasSection reports whether the document has a section of that name, in any case.
func (d *Document) HasSection(name string) bool { return d.hasSection(name) }

// TakeSections removes every section with one of names, in any case, and
// returns them in file order. Every other byte of the document stays.
func (d *Document) TakeSections(names ...string) []TakenSection {
	taking := nameSet(names)
	sections := d.sections()
	var taken []TakenSection
	for i, s := range sections {
		if taking.has(s.name) {
			taken = append(taken, TakenSection{Name: s.name, Text: d.text(s.headerLine, s.endLine), Before: firstOutside(sections[i+1:], taking)})
		}
	}
	d.deleteSections(sections, taking)
	return taken
}

// nameSet is section names, matched in any case.
type nameSet []string

func (n nameSet) has(name string) bool {
	return slices.ContainsFunc(n, func(m string) bool { return strings.EqualFold(m, name) })
}

// firstOutside names the first of sections not in set, "" when there is none.
func firstOutside(sections []sectionRange, set nameSet) string {
	for _, s := range sections {
		if !set.has(s.name) {
			return s.name
		}
	}
	return ""
}

// deleteSections removes the sections in set, from the end so the earlier
// ranges stay valid.
func (d *Document) deleteSections(sections []sectionRange, set nameSet) {
	for i := len(sections) - 1; i >= 0; i-- {
		if set.has(sections[i].name) {
			d.lines = slices.Delete(d.lines, sections[i].headerLine, sections[i].endLine)
		}
	}
}

func (d *Document) text(from, to int) string {
	var b strings.Builder
	for _, line := range d.lines[from:to] {
		b.WriteString(line.text)
		b.WriteString(line.ending)
	}
	return b.String()
}

// PutSections puts back what TakeSections returned, each before the section it
// preceded or, when that is gone, at the end. Into the document they were taken
// from, unchanged, it gives back the same bytes. It changes nothing and returns
// ErrBadSection when any is not exactly one section of its name.
func (d *Document) PutSections(taken []TakenSection) error {
	parsed := make([][]iniLine, len(taken))
	for i, t := range taken {
		lines, ok := oneSection(t)
		if !ok {
			return ErrBadSection
		}
		parsed[i] = lines
	}
	for i, t := range taken {
		d.insertSection(parsed[i], t.Before)
	}
	return nil
}

// oneSection parses t, which must start with its own header and hold no other.
func oneSection(t TakenSection) ([]iniLine, bool) {
	lines := Parse([]byte(t.Text)).lines
	if len(lines) == 0 || !isHeaderOf(lines[0], t.Name) || slices.ContainsFunc(lines[1:], isHeader) {
		return nil, false
	}
	return lines, true
}

func isHeaderOf(line iniLine, name string) bool {
	got, ok := parseSection(line.text)
	return ok && strings.EqualFold(got, name)
}

func isHeader(line iniLine) bool {
	_, ok := parseSection(line.text)
	return ok
}

// insertSection puts lines before the section named before, else at the end,
// so that they start and end on lines of their own.
func (d *Document) insertSection(lines []iniLine, before string) {
	at := d.headerOf(before)
	if at > 0 && d.lines[at-1].ending == "" {
		d.lines[at-1].ending = d.newline
	}
	if last := &lines[len(lines)-1]; at < len(d.lines) && last.ending == "" {
		last.ending = d.newline
	}
	d.lines = slices.Insert(d.lines, at, lines...)
}

// headerOf is the header line of the first section named name, or the end of
// the document when there is none.
func (d *Document) headerOf(name string) int {
	for _, s := range d.sections() {
		if name != "" && strings.EqualFold(s.name, name) {
			return s.headerLine
		}
	}
	return len(d.lines)
}
