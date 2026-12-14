package aidetect

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
)

// rig is a fake server folder and a fake game content folder.
type rig struct {
	t               *testing.T
	server, game    string
	exe, pluginPath string
	tracks          []Track
}

func newRig(t *testing.T) *rig {
	t.Helper()
	root := t.TempDir()
	r := &rig{t: t, server: filepath.Join(root, "server"), game: filepath.Join(root, "game")}
	r.exe = filepath.Join(r.server, "AssettoServer.exe")
	r.pluginPath = filepath.Join(r.server, "plugins", "RubberbandPlugin", "RubberbandPlugin.dll")
	return r
}

func (r *rig) setServer(ver [4]uint16) { writeFile(r.t, r.exe, buildPE(&ver)) }
func (r *rig) setPlugin(ver [4]uint16) { writeFile(r.t, r.pluginPath, buildPE(&ver)) }

// line writes an AI file under root's tracks tree: track, optional layout, name.
func (r *rig) line(root, track, layout, name string) {
	dir := filepath.Join(root, "tracks", track)
	if root == r.server {
		dir = filepath.Join(r.server, "content", "tracks", track)
	}
	if layout != "" {
		dir = filepath.Join(dir, layout)
	}
	writeFile(r.t, filepath.Join(dir, "ai", name), []byte("spline "+track+layout+name))
}

// marker records which layout the server's track ai folder holds.
func (r *rig) marker(track, layout string) {
	writeFile(r.t, filepath.Join(r.server, "content", "tracks", track, "ai", MarkerFile), []byte(layout+"\n"))
}

func (r *rig) detector() *Detector {
	return New(Options{
		Exe: r.exe, ServerDir: r.server, ContentDir: r.game,
		Tracks: func() []Track { return r.tracks }, TTL: time.Hour,
	})
}

func TestCapabilityAvailabilityReasons(t *testing.T) {
	for _, tc := range []struct {
		name      string
		server    *[4]uint16
		plugin    *[4]uint16
		corrupt   bool // the plugin file is not a readable PE
		available bool
		reason    string
		version   string
		pluginVer string
	}{
		{"0.0.54 with the plugin", &[4]uint16{0, 0, 54, 26}, &[4]uint16{0, 7, 0, 0}, false, true, "", "0.0.54", "0.7.0"},
		{"plugin missing", &[4]uint16{0, 0, 54, 26}, nil, false, false, "RubberbandPlugin not installed", "0.0.54", ""},
		{"other version", &[4]uint16{0, 0, 55, 1}, &[4]uint16{0, 7, 0, 0}, false, false, "AssettoServer 0.0.55: the AI plugin supports 0.0.54 only", "0.0.55", "0.7.0"},
		{"other version and no plugin names the version", &[4]uint16{0, 0, 53, 0}, nil, false, false, "AssettoServer 0.0.53: the AI plugin supports 0.0.54 only", "0.0.53", ""},
		{"plugin present but unreadable", &[4]uint16{0, 0, 54, 26}, nil, true, true, "", "0.0.54", "unknown"},
		{"server exe missing", nil, &[4]uint16{0, 7, 0, 0}, false, false, "Could not read the AssettoServer version: the AI plugin supports 0.0.54 only", "", "0.7.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			if tc.server != nil {
				r.setServer(*tc.server)
			}
			if tc.plugin != nil {
				r.setPlugin(*tc.plugin)
			}
			if tc.corrupt {
				writeFile(t, r.pluginPath, []byte("not a dll"))
			}
			got := r.detector().Capability()
			if got.Available != tc.available || got.Reason != tc.reason || got.ServerVersion != tc.version || got.Plugin != tc.pluginVer {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

func TestCapabilityGarbageServerExe(t *testing.T) {
	r := newRig(t)
	writeFile(t, r.exe, []byte("MZ garbage"))
	r.setPlugin([4]uint16{0, 7, 0, 0})
	got := r.detector().Capability()
	if got.Available || got.Reason == "" || got.ServerVersion != "" {
		t.Fatalf("got %+v", got)
	}
}

func TestLayoutDetection(t *testing.T) {
	r := newRig(t)
	r.setServer([4]uint16{0, 0, 54, 26})
	r.setPlugin([4]uint16{0, 7, 0, 0})
	r.tracks = []Track{
		{ID: "magione", Layouts: []string{""}},
		{ID: "ks_silverstone", Layouts: []string{"gp", "national"}},
		{ID: "bathurst_fm7", Layouts: []string{"day", "night"}},
		{ID: "nothing", Layouts: []string{""}},
	}
	// magione: on the server (with two overtaking lines) and in the game.
	r.line(r.server, "magione", "", "fast_lane.ai")
	r.line(r.server, "magione", "", "fast_lane_rb1.ai")
	r.line(r.server, "magione", "", "fast_lane_rb2.ai")
	r.line(r.server, "magione", "", "fast_lane_rbx.ai") // not a line
	r.line(r.server, "magione", "", "readme.txt")
	r.line(r.game, "magione", "", "fast_lane.ai")
	// silverstone: the server reads only <track>/ai, which holds national
	// (by its marker); gp is only in the game.
	r.line(r.game, "ks_silverstone", "gp", "fast_lane.ai")
	r.line(r.server, "ks_silverstone", "", "fast_lane.ai")
	r.marker("ks_silverstone", "national")
	// bathurst: day in the game; the server has an rb line but no fast_lane.ai.
	r.line(r.game, "bathurst_fm7", "day", "fast_lane.ai")
	r.line(r.server, "bathurst_fm7", "", "fast_lane_rb1.ai")

	got := r.detector().Capability()
	want := []agent.AILayout{
		{Track: "ks_silverstone", Layout: "national", Server: true},
		{Track: "magione", Server: true, Game: true, Lines: 2},
		{Track: "bathurst_fm7", Layout: "day", Game: true},
		{Track: "ks_silverstone", Layout: "gp", Game: true, Other: true},
	}
	if !reflect.DeepEqual(got.Layouts, want) {
		t.Fatalf("layouts =\n%+v\nwant\n%+v", got.Layouts, want)
	}
}

// Without a marker, the server's ai folder of a multi-layout track is for an
// unknown layout: no layout of it counts as served. A single-layout track
// needs no marker.
func TestMultiLayoutLineWithoutAMarkerServesNoLayout(t *testing.T) {
	r := newRig(t)
	r.setServer([4]uint16{0, 0, 54, 26})
	r.setPlugin([4]uint16{0, 7, 0, 0})
	r.tracks = []Track{{ID: "ks_silverstone", Layouts: []string{"gp", "national"}}, {ID: "magione", Layouts: []string{""}}}
	r.line(r.server, "ks_silverstone", "", "fast_lane.ai")
	r.line(r.game, "ks_silverstone", "gp", "fast_lane.ai")
	r.line(r.server, "magione", "", "fast_lane.ai")
	want := []agent.AILayout{
		{Track: "magione", Server: true},
		{Track: "ks_silverstone", Layout: "gp", Game: true, Other: true},
	}
	if got := r.detector().Capability().Layouts; !reflect.DeepEqual(got, want) {
		t.Fatalf("layouts = %+v, want %+v", got, want)
	}
	// A marker for another layout, or an unreadable one, is the same.
	r.marker("ks_silverstone", "national")
	writeFile(t, filepath.Join(r.server, "content", "tracks", "ks_silverstone", "ai", MarkerFile), []byte(strings.Repeat("x", 500)))
	if got := r.detector().Capability().Layouts; len(got) != 2 || got[1].Server {
		t.Fatalf("an oversized marker served a layout: %+v", got)
	}
}

func TestLayoutDetectionWithoutContentDirOrTracks(t *testing.T) {
	r := newRig(t)
	r.setServer([4]uint16{0, 0, 54, 26})
	r.setPlugin([4]uint16{0, 7, 0, 0})
	r.tracks = []Track{{ID: "magione", Layouts: []string{""}}}
	r.line(r.server, "magione", "", "fast_lane.ai")
	d := New(Options{Exe: r.exe, ServerDir: r.server, Tracks: func() []Track { return r.tracks }})
	if got := d.Capability().Layouts; len(got) != 1 || !got[0].Server || got[0].Game {
		t.Fatalf("no content dir: %+v", got)
	}
	d = New(Options{Exe: r.exe, ServerDir: r.server})
	if got := d.Capability(); !got.Available || len(got.Layouts) != 0 {
		t.Fatalf("no tracks: %+v", got)
	}
}

func TestLayoutDetectionIgnoresUnsafeNamesAndStaysBounded(t *testing.T) {
	r := newRig(t)
	r.setServer([4]uint16{0, 0, 54, 26})
	r.setPlugin([4]uint16{0, 7, 0, 0})
	r.tracks = []Track{{ID: "..", Layouts: []string{""}}, {ID: "a/b", Layouts: []string{""}}, {ID: "ok", Layouts: []string{"../x", ""}}}
	for i := range agent.MaxAILayouts + 50 {
		id := "t" + string(rune('a'+i%26)) + string(rune('a'+i/26))
		r.tracks = append(r.tracks, Track{ID: id, Layouts: []string{""}})
		r.line(r.game, id, "", "fast_lane.ai")
	}
	r.line(r.game, "ok", "", "fast_lane.ai")
	got := r.detector().Capability()
	if len(got.Layouts) != agent.MaxAILayouts {
		t.Fatalf("%d layouts, want the cap %d", len(got.Layouts), agent.MaxAILayouts)
	}
	for _, l := range got.Layouts {
		if l.Track == ".." || l.Track == "a/b" || l.Layout == "../x" {
			t.Fatalf("unsafe name listed: %+v", l)
		}
	}
	cfg := agent.Config{AI: &got}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("capability does not validate: %v", err)
	}
}

func TestCapabilityIsCachedUntilTTLOrInvalidate(t *testing.T) {
	r := newRig(t)
	r.setServer([4]uint16{0, 0, 54, 26})
	r.tracks = []Track{{ID: "magione", Layouts: []string{""}}}
	now := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	d := New(Options{
		Exe: r.exe, ServerDir: r.server, ContentDir: r.game, TTL: 10 * time.Second,
		Tracks: func() []Track { return r.tracks }, Now: func() time.Time { return now },
	})
	if got := d.Capability(); got.Available || len(got.Layouts) != 0 {
		t.Fatalf("first = %+v", got)
	}
	r.setPlugin([4]uint16{0, 7, 0, 0})
	r.line(r.game, "magione", "", "fast_lane.ai")
	if got := d.Capability(); got.Available {
		t.Fatal("a change inside the TTL was seen")
	}
	now = now.Add(11 * time.Second)
	if got := d.Capability(); !got.Available || len(got.Layouts) != 1 {
		t.Fatalf("after the TTL = %+v", got)
	}
	r.line(r.game, "magione", "", "fast_lane_rb1.ai")
	r.line(r.server, "magione", "", "fast_lane.ai")
	d.Invalidate()
	if got := d.Capability(); !got.Layouts[0].Server {
		t.Fatalf("after Invalidate = %+v", got)
	}
}

func TestCapabilityIsACopy(t *testing.T) {
	r := newRig(t)
	r.setServer([4]uint16{0, 0, 54, 26})
	r.setPlugin([4]uint16{0, 7, 0, 0})
	r.tracks = []Track{{ID: "magione", Layouts: []string{""}}}
	r.line(r.game, "magione", "", "fast_lane.ai")
	d := r.detector()
	a := d.Capability()
	a.Layouts[0].Track = "mutated"
	if b := d.Capability(); b.Layouts[0].Track != "magione" {
		t.Fatal("a caller changed the cached capability")
	}
}

func TestVersionIsReReadWhenTheExeChanges(t *testing.T) {
	r := newRig(t)
	r.setServer([4]uint16{0, 0, 54, 26})
	r.setPlugin([4]uint16{0, 7, 0, 0})
	d := r.detector()
	if !d.Capability().Available {
		t.Fatal("0.0.54 not available")
	}
	r.setServer([4]uint16{0, 0, 55, 1})
	future := time.Now().Add(time.Hour)
	if err := osChtimes(r.exe, future); err != nil {
		t.Fatal(err)
	}
	d.Invalidate()
	if got := d.Capability(); got.Available || got.ServerVersion != "0.0.55" {
		t.Fatalf("after an upgrade = %+v", got)
	}
}

func TestVersionIsReadOnceUntilTheExeChanges(t *testing.T) {
	r := newRig(t)
	r.setServer([4]uint16{0, 0, 54, 26})
	r.setPlugin([4]uint16{0, 7, 0, 0})
	d := r.detector()
	reads := 0
	d.read = func(p string) ([4]uint16, error) { reads++; return readFileVersion(p) }
	for range 3 {
		d.Invalidate()
		if !d.Capability().Available {
			t.Fatal("not available")
		}
	}
	if reads != 1 {
		t.Fatalf("the exe was read %d times, want 1", reads)
	}
}

// An exe that cannot be read must not keep the last good version: that would
// report AI available on a build nobody checked.
func TestUnreadableNewExeIsNotAvailable(t *testing.T) {
	r := newRig(t)
	r.setServer([4]uint16{0, 0, 54, 26})
	r.setPlugin([4]uint16{0, 7, 0, 0})
	d := r.detector()
	if !d.Capability().Available {
		t.Fatal("0.0.54 not available")
	}
	writeFile(t, r.exe, []byte("MZ a different, unreadable file"))
	if err := osChtimes(r.exe, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	d.Invalidate()
	if got := d.Capability(); got.Available || got.ServerVersion != "" || got.Reason == "" {
		t.Fatalf("after the exe became unreadable: %+v", got)
	}
}
