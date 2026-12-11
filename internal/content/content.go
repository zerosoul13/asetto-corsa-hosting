// Package content lists the cars and tracks installed in an Assetto Corsa
// "content" folder and says where each came from, so players can match
// content and share only what is allowed.
package content

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strconv"
	"strings"
	"unicode"
)

// Origin says who made an item, which decides whether it may be shared.
type Origin string

const (
	// Kunos content ships with the game or its DLC; players get it from Steam.
	Kunos Origin = "Kunos"
	// ThirdParty is a mod: any item that is neither Kunos nor a known rip.
	ThirdParty Origin = "Third-party"
	// DoNotShare is content ripped from another game; it is never shared.
	DoNotShare Origin = "Do not share"
)

// Layout is one drivable configuration of a track. A single-layout track has
// one Layout with an empty ID, which is how the server config names it.
// Pitboxes is how many cars it can start, or 0 when its ui file does not say.
type Layout struct {
	ID, Name string
	Pitboxes int
}

// Car is one folder under cars/.
type Car struct {
	ID, Name, Author, Version string
	Origin                    Origin
}

// Track is one folder under tracks/. Name, Author and Version come from its
// first ui_track.json.
type Track struct {
	ID, Name, Author, Version string
	Layouts                   []Layout
	Origin                    Origin
}

// Inventory is every car and track found, each sorted by ID.
type Inventory struct {
	Cars   []Car
	Tracks []Track
}

// Scan reads the inventory from fsys, rooted at the game's "content" folder.
// A problem with one item is returned among the errors and the item is still
// listed by ID; nothing aborts the scan.
func Scan(fsys fs.FS) (Inventory, []error) {
	var inv Inventory
	var errs []error
	for _, id := range dirs(fsys, "cars", &errs) {
		ui, err := readUI(fsys, path.Join("cars", id, "ui", "ui_car.json"))
		if err != nil {
			errs = append(errs, err)
		}
		inv.Cars = append(inv.Cars, Car{
			ID: id, Name: string(ui.Name), Author: string(ui.Author), Version: string(ui.Version),
			Origin: origin(kunosCars, id, string(ui.Author)),
		})
	}
	for _, id := range dirs(fsys, "tracks", &errs) {
		t, err := scanTrack(fsys, id)
		errs = append(errs, err...)
		inv.Tracks = append(inv.Tracks, t)
	}
	return inv, errs
}

func scanTrack(fsys fs.FS, id string) (Track, []error) {
	t := Track{ID: id}
	var errs []error
	var authors []string
	add := func(layoutID, file string) {
		ui, err := readUI(fsys, file)
		if errors.Is(err, fs.ErrNotExist) {
			return
		}
		if err != nil {
			errs = append(errs, err)
		}
		if len(t.Layouts) == 0 {
			t.Name, t.Author, t.Version = string(ui.Name), string(ui.Author), string(ui.Version)
		}
		pitboxes, _ := strconv.Atoi(string(ui.Pitboxes)) // a missing or odd value means unknown
		t.Layouts = append(t.Layouts, Layout{ID: layoutID, Name: string(ui.Name), Pitboxes: max(pitboxes, 0)})
		authors = append(authors, string(ui.Author))
	}
	dir := path.Join("tracks", id, "ui")
	add("", path.Join(dir, "ui_track.json"))
	entries, _ := fs.ReadDir(fsys, dir) // a missing ui/ shows up below as no layouts
	for _, e := range entries {
		if e.IsDir() {
			add(e.Name(), path.Join(dir, e.Name(), "ui_track.json"))
		}
	}
	if len(t.Layouts) == 0 {
		errs = append(errs, fmt.Errorf("tracks/%s: no ui/ui_track.json or ui/<layout>/ui_track.json", id))
	}
	t.Origin = origin(kunosTracks, id, authors...)
	return t, errs
}

// dirs lists the subfolders of dir; fs.ReadDir returns them sorted by name.
func dirs(fsys fs.FS, dir string, errs *[]error) []string {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		*errs = append(*errs, err)
	}
	var ids []string
	for _, e := range entries {
		if e.IsDir() {
			ids = append(ids, e.Name())
		}
	}
	return ids
}

// uiFile is the part of ui_car.json and ui_track.json kept here. Some mods
// write "version" as a number; Kunos writes "pitboxes" as a string.
type uiFile struct{ Name, Author, Version, Pitboxes text }

type text string

func (t *text) UnmarshalJSON(b []byte) error {
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	switch v := v.(type) {
	case nil:
	case string:
		*t = text(v)
	default:
		*t = text(bytes.TrimSpace(b))
	}
	return nil
}

func readUI(fsys fs.FS, name string) (uiFile, error) {
	var ui uiFile
	data, err := fs.ReadFile(fsys, name)
	if err != nil {
		return ui, err
	}
	if err := json.Unmarshal(lenient(data), &ui); err != nil {
		return uiFile{}, fmt.Errorf("%s: %w", name, err)
	}
	return ui, nil
}

// lenient rewrites what the game's own JSON reader accepts and encoding/json
// does not: a UTF-8 BOM, raw control characters inside strings (more than half
// the files on a real install have raw newlines in "description"), and
// trailing commas before } or ].
func lenient(data []byte) []byte {
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	out := make([]byte, 0, len(data))
	inString, escaped := false, false
	for i, c := range data {
		switch {
		case inString && escaped:
			escaped = false
		case inString && c == '\\':
			escaped = true
		case inString && c == '"':
			inString = false
		case inString && c < 0x20:
			out = fmt.Appendf(out, `\u%04x`, c)
			continue
		case c == '"':
			inString = true
		case c == ',':
			if rest := bytes.TrimLeft(data[i+1:], " \t\r\n"); len(rest) > 0 && (rest[0] == '}' || rest[0] == ']') {
				continue
			}
		}
		out = append(out, c)
	}
	return out
}

// ripSources are author words that mark content ripped from another game.
// Each is matched as whole words, case-insensitively.
var ripSources = []string{
	"polyphony",   // Polyphony Digital: Gran Turismo tracks (gt_dragontrail, gt_special_route_x on a real install)
	"sms",         // Slightly Mad Studios: Project CARS tracks, credited "Reboot Team, SMS" on rt_* tracks
	"turn 10",     // Turn 10 Studios: Forza Motorsport cars and tracks
	"codemasters", // Codemasters: DiRT, GRID and F1 cars and tracks
}

// ripIDs are ids known to be rips whose ui files credit the converter.
var ripIDs = map[string]bool{
	"bathurst_fm7": true,
}

func origin(kunos map[string]bool, id string, authors ...string) Origin {
	if ripIDs[id] {
		return DoNotShare
	}
	for _, a := range authors {
		words := " " + strings.Join(strings.FieldsFunc(strings.ToLower(a), func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsDigit(r)
		}), " ") + " "
		for _, src := range ripSources {
			if strings.Contains(words, " "+src+" ") {
				return DoNotShare
			}
		}
	}
	if kunos[strings.ToLower(id)] {
		return Kunos
	}
	return ThirdParty
}
