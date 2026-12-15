package agent

import (
	"reflect"
	"strings"
)

// Bounds on the AI capability a config frame carries. hostd bounds it before
// sending and appd enforces the same limits on receipt.
const (
	// MaxAILayouts bounds the layouts listed. A layout with no AI line
	// anywhere is not listed, so this is far above what a real install has.
	MaxAILayouts = 128
	// MaxAIStringBytes bounds a track id, layout id or version.
	MaxAIStringBytes = 64
	// MaxAIReasonBytes bounds the sentence that says why AI is unavailable.
	MaxAIReasonBytes = 256
	// MaxAILines bounds the overtaking lines counted for one layout.
	MaxAILines = 64
)

// AICapability says whether the server can race AI and, if not, why.
type AICapability struct {
	Available     bool       `json:"available"`
	Reason        string     `json:"reason,omitempty"`         // why not, one sentence for the owner
	ServerVersion string     `json:"server_version,omitempty"` // AssettoServer version, "" if unknown
	Plugin        string     `json:"plugin,omitempty"`         // RubberbandPlugin version; "" if absent, "unknown" if present but unreadable
	Layouts       []AILayout `json:"layouts,omitempty"`
}

// AILayout is what one track layout has for AI.
type AILayout struct {
	Track  string `json:"track"`            // track id
	Layout string `json:"layout,omitempty"` // "" for a single-layout track; same ids as InventoryLayout.ID / matchform track keys
	Server bool   `json:"server"`           // server content has ai/fast_lane.ai
	Game   bool   `json:"game"`             // game content (-content-dir) has it
	Lines  int    `json:"lines,omitempty"`  // fast_lane_rbN.ai overtaking lines on the server
	// Other says the server has an AI line for this track, but for another or
	// an unknown layout, so Server is false. Absent from an older hostd.
	Other bool `json:"other,omitempty"`
}

// Validate reports whether a meets every bound.
func (a AICapability) Validate() error {
	if len(a.Layouts) > MaxAILayouts || len(a.Reason) > MaxAIReasonBytes || tooLong(a.ServerVersion, a.Plugin) {
		return errAIBound
	}
	for _, l := range a.Layouts {
		if tooLong(l.Track, l.Layout) || l.Lines < 0 || l.Lines > MaxAILines {
			return errAIBound
		}
	}
	return nil
}

// tooLong reports whether any of ss is over MaxAIStringBytes.
func tooLong(ss ...string) bool {
	for _, s := range ss {
		if len(s) > MaxAIStringBytes {
			return true
		}
	}
	return false
}

const errAIBound = configError("agent: ai capability breaks a bound")

// Bounded returns a copy of a with strings clipped, the layouts cut to
// MaxAILayouts and the line counts clamped.
func (a AICapability) Bounded() AICapability {
	out := AICapability{
		Available:     a.Available,
		Reason:        clipTo(a.Reason, MaxAIReasonBytes),
		ServerVersion: clipTo(a.ServerVersion, MaxAIStringBytes),
		Plugin:        clipTo(a.Plugin, MaxAIStringBytes),
	}
	for _, l := range a.Layouts[:min(len(a.Layouts), MaxAILayouts)] {
		out.Layouts = append(out.Layouts, AILayout{
			Track: clipTo(l.Track, MaxAIStringBytes), Layout: clipTo(l.Layout, MaxAIStringBytes),
			Server: l.Server, Game: l.Game, Other: l.Other, Lines: min(max(l.Lines, 0), MaxAILines),
		})
	}
	return out
}

// PlainName reports whether s is one plain folder name, as a track or layout
// id must be: not empty, not a dot folder, no separator, drive colon or
// control character, and within MaxAIStringBytes.
func PlainName(s string) bool {
	return s != "." && s != ".." && len(s) > 0 && len(s) <= MaxAIStringBytes && !strings.ContainsFunc(s, oddNameRune)
}

func oddNameRune(r rune) bool {
	return r < 0x20 || r == 0x7f || r == '/' || r == '\\' || r == ':'
}

// BusyReporter is what a config applier implements to say a change is running.
type BusyReporter interface{ Busy() bool }

// Busy reports whether v is a BusyReporter with a change in progress. A nil
// pointer is never busy. Commands that touch the server folder share it: they
// must not run while an apply or restart owns the server.
func Busy(v any) bool {
	if rv := reflect.ValueOf(v); !rv.IsValid() || (rv.Kind() == reflect.Pointer && rv.IsNil()) {
		return false
	}
	b, ok := v.(BusyReporter)
	return ok && b.Busy()
}
