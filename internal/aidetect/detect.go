// Package aidetect finds out whether an AssettoServer folder can race AI, and
// copies a layout's AI lines from the game install when the server lacks them.
//
// AI needs three things this package checks without running anything: the
// AssettoServer build the AI plugin supports, the RubberbandPlugin folder, and
// an ai/fast_lane.ai for the layout being raced. The plugin is a separate
// program the owner installs; hostd only detects it.
package aidetect

import (
	"cmp"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
)

// SupportedServer is the only AssettoServer version the AI plugin supports.
const SupportedServer = "0.0.54"

const (
	// PluginDLL is where the plugin sits in the server folder.
	PluginDLL = "plugins/RubberbandPlugin/RubberbandPlugin.dll"
	// DefaultTTL is how long a detection result is reused.
	DefaultTTL = 10 * time.Second

	// MarkerFile, in a server track's ai folder, names the layout whose lines
	// the folder holds. hostd writes it; nothing else does.
	MarkerFile     = ".hostd-layout"
	maxMarkerBytes = 128

	lineFile   = "fast_lane.ai"
	unknownVer = "unknown"
)

var overtakeLine = regexp.MustCompile(`^fast_lane_rb[0-9]+\.ai$`)

// Track is one installed track: its id and its layout ids, "" for the layout
// of a single-layout track.
type Track struct {
	ID      string
	Layouts []string
}

// Options say where things are.
type Options struct {
	Exe        string // the AssettoServer executable
	ServerDir  string // the server's working directory: content/ and plugins/ sit here
	ContentDir string // the game's content folder (-content-dir); "" when not given
	// Tracks lists the layouts to check, usually the content inventory. Nil
	// lists none.
	Tracks func() []Track
	TTL    time.Duration    // default DefaultTTL
	Now    func() time.Time // default time.Now
}

// Detector reports AI capability and copies AI lines. It is safe for
// concurrent use.
type Detector struct {
	o Options

	mu     sync.Mutex
	cached agent.AICapability
	at     time.Time
	valid  bool
	exeKey statKey
	exeVer string
	exeSet bool
	copyMu sync.Mutex

	read       func(path string) ([4]uint16, error) // readFileVersion; a test counts its calls
	beforeSwap func() error                         // test hook, see swapPlan.before
}

// New returns a Detector.
func New(o Options) *Detector {
	if o.TTL <= 0 {
		o.TTL = DefaultTTL
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Detector{o: o, read: readFileVersion}
}

// Invalidate drops the cached result, so the next Capability looks again.
func (d *Detector) Invalidate() {
	d.mu.Lock()
	d.valid = false
	d.mu.Unlock()
}

// Capability returns what the server can do for AI. The result is cached for
// the TTL; the caller owns the returned slice.
func (d *Detector) Capability() agent.AICapability {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.valid || d.o.Now().Sub(d.at) >= d.o.TTL {
		d.cached = d.detect()
		d.at, d.valid = d.o.Now(), true
	}
	out := d.cached
	out.Layouts = slices.Clone(out.Layouts)
	return out
}

func (d *Detector) detect() agent.AICapability {
	c := agent.AICapability{ServerVersion: d.serverVersion()}
	plugin, present := d.pluginVersion()
	c.Plugin = plugin
	switch {
	case c.ServerVersion == "":
		c.Reason = "Could not read the AssettoServer version: the AI plugin supports " + SupportedServer + " only"
	case c.ServerVersion != SupportedServer:
		c.Reason = fmt.Sprintf("AssettoServer %s: the AI plugin supports %s only", c.ServerVersion, SupportedServer)
	case !present:
		c.Reason = "RubberbandPlugin not installed"
	default:
		c.Available = true
	}
	c.Layouts = d.layouts()
	return c
}

// serverVersion reads the executable's file version, again only when the file
// changed. It is "" when it cannot be read.
func (d *Detector) serverVersion() string {
	key, err := keyOf(d.o.Exe)
	if err != nil {
		d.exeSet, d.exeVer = false, ""
		return ""
	}
	if !d.exeSet || d.exeKey != key {
		d.exeKey, d.exeSet, d.exeVer = key, true, ""
		if v, err := d.read(d.o.Exe); err == nil {
			d.exeVer = serverVersion(v)
		}
	}
	return d.exeVer
}

// pluginVersion reports whether the plugin DLL is there and its version, which
// is "unknown" when the file is there but its version cannot be read.
func (d *Detector) pluginVersion() (version string, present bool) {
	path := filepath.Join(d.o.ServerDir, filepath.FromSlash(PluginDLL))
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	v, err := readFileVersion(path)
	if err != nil {
		return unknownVer, true
	}
	return pluginVersion(v), true
}

// layouts lists each layout that has an AI line on the server or in the game,
// those on the server first, up to the wire bound.
func (d *Detector) layouts() []agent.AILayout {
	if d.o.Tracks == nil {
		return nil
	}
	var out []agent.AILayout
	for _, t := range d.o.Tracks() {
		for _, l := range t.Layouts {
			if e, ok := d.layout(t.ID, l); ok {
				out = append(out, e)
			}
		}
	}
	slices.SortStableFunc(out, compareLayouts)
	return out[:min(len(out), agent.MaxAILayouts)]
}

// layout inspects one layout; ok is false when it has no AI line anywhere or
// its names are not plain folder names.
//
// AssettoServer 0.0.54 reads AI lines from content/tracks/<TRACK>/ai/ only and
// never looks at CONFIG_TRACK, so a multi-layout track has one ai folder for
// whichever layout the server runs (AiSplineLocator.cs at v0.0.54:
// github.com/compujuckel/AssettoServer/blob/v0.0.54/AssettoServer/Server/Ai/Splines/AiSplineLocator.cs#L34).
// hostd records which layout that folder holds in MarkerFile. For a layout
// the server line counts only when the track is single-layout (layout "") or
// the marker names this layout.
func (d *Detector) layout(track, layout string) (e agent.AILayout, ok bool) {
	if !validNames(track, layout) {
		return e, false
	}
	e = agent.AILayout{Track: track, Layout: layout}
	e.Server, e.Other, e.Lines = d.serverState(track, layout)
	e.Game = d.hasGameLine(track, layout)
	return e, e.Server || e.Game
}

func validNames(track, layout string) bool {
	return safeName(track) && (layout == "" || safeName(layout))
}

// serverState says whether the server's ai folder of track holds layout's
// line (server), holds some other or an unknown layout's (other), and how
// many overtaking lines it has when it is layout's.
func (d *Detector) serverState(track, layout string) (server, other bool, lines int) {
	dir := aiDir(filepath.Join(d.o.ServerDir, "content"), track, "")
	if !isFile(filepath.Join(dir, lineFile)) {
		return false, false, 0
	}
	if layout != "" && readMarker(dir) != layout {
		return false, true, 0
	}
	return true, false, min(countLines(dir), agent.MaxAILines)
}

func (d *Detector) hasGameLine(track, layout string) bool {
	return d.o.ContentDir != "" && isFile(filepath.Join(aiDir(d.o.ContentDir, track, layout), lineFile))
}

// readMarker returns the layout MarkerFile in dir names, or "" when there is
// no marker or it is not a small plain file.
func readMarker(dir string) string {
	p := filepath.Join(dir, MarkerFile)
	if info, err := os.Lstat(p); err != nil || !info.Mode().IsRegular() || info.Size() > maxMarkerBytes {
		return ""
	}
	b, err := os.ReadFile(p) //nolint:gosec // G304: p is under the server folder hostd manages.
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// compareLayouts puts layouts the server has first, then orders by name.
func compareLayouts(a, b agent.AILayout) int {
	return cmp.Or(-compareBool(a.Server, b.Server), cmp.Compare(a.Track, b.Track), cmp.Compare(a.Layout, b.Layout))
}

func compareBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case b:
		return -1
	}
	return 1
}

// aiDir is the ai folder of a layout under a "content" folder.
func aiDir(content, track, layout string) string {
	dir := filepath.Join(content, "tracks", track)
	if layout != "" {
		dir = filepath.Join(dir, layout)
	}
	return filepath.Join(dir, "ai")
}

// safeName reports whether s is one plain folder name: no separators, no
// dot folders, nothing a path join would treat specially.
func safeName(s string) bool {
	return agent.PlainName(s) && filepath.IsLocal(s) && filepath.Base(s) == s
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func countLines(dir string) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		if overtakeLine.MatchString(e.Name()) && e.Type()&fs.ModeType == 0 {
			n++
		}
	}
	return n
}
