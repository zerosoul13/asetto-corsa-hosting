package aidetect

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func (r *rig) copyDetector() *Detector {
	r.setServer([4]uint16{0, 0, 54, 26})
	r.setPlugin([4]uint16{0, 7, 0, 0})
	d := r.detector()
	return d
}

func read(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func serverAI(r *rig, track, layout string) string {
	return aiDir(filepath.Join(r.server, "content"), track, layout)
}

func TestCopySingleLayoutTrackIsByteIdentical(t *testing.T) {
	r := newRig(t)
	r.tracks = []Track{{ID: "magione", Layouts: []string{""}}}
	r.line(r.game, "magione", "", "fast_lane.ai")
	r.line(r.game, "magione", "", "fast_lane_rb1.ai")
	r.line(r.game, "magione", "", "fast_lane_rb12.ai")
	r.line(r.game, "magione", "", "surfaces.ini")      // not an AI line
	r.line(r.game, "magione", "", "fast_lane_rbx.ai")  // not an overtaking line
	r.line(r.game, "magione", "", "../data/other.txt") // a sibling, not in ai/
	d := r.copyDetector()
	if got := d.Capability(); got.Layouts[0].Server {
		t.Fatal("server has the line before the copy")
	}
	if err := d.Copy(t.Context(), "magione", ""); err != nil {
		t.Fatal(err)
	}
	dir := serverAI(r, "magione", "")
	for _, n := range []string{"fast_lane.ai", "fast_lane_rb1.ai", "fast_lane_rb12.ai"} {
		if !bytes.Equal(read(t, filepath.Join(dir, n)), read(t, filepath.Join(r.game, "tracks", "magione", "ai", n))) {
			t.Errorf("%s differs", n)
		}
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 4 {
		t.Errorf("server ai folder has %d files, want 4 (three lines and the marker, no temp files): %v", len(entries), entries)
	}
	if got := d.Capability().Layouts[0]; !got.Server || got.Lines != 2 {
		t.Fatalf("capability after the copy = %+v", got)
	}
}

func TestCopyMultiLayoutGoesToTheTrackAIFolderWithAMarker(t *testing.T) {
	r := newRig(t)
	r.tracks = []Track{{ID: "ks_silverstone", Layouts: []string{"gp", "national"}}}
	r.line(r.game, "ks_silverstone", "gp", "fast_lane.ai")
	r.line(r.game, "ks_silverstone", "gp", "fast_lane_rb1.ai")
	r.line(r.game, "ks_silverstone", "gp", "fast_lane_rb2.ai")
	r.line(r.game, "ks_silverstone", "national", "fast_lane.ai")
	r.line(r.game, "ks_silverstone", "", "fast_lane.ai") // the track's own ai folder is not used
	d := r.copyDetector()
	if err := d.Copy(t.Context(), "ks_silverstone", "gp"); err != nil {
		t.Fatal(err)
	}
	dir := serverAI(r, "ks_silverstone", "")
	if string(read(t, filepath.Join(dir, MarkerFile))) != "gp\n" {
		t.Fatal("the marker does not name gp")
	}
	if !bytes.Equal(read(t, filepath.Join(dir, "fast_lane.ai")), read(t, filepath.Join(r.game, "tracks", "ks_silverstone", "gp", "ai", "fast_lane.ai"))) {
		t.Fatal("fast_lane.ai is not the gp line")
	}
	if exists(serverAI(r, "ks_silverstone", "gp")) || exists(serverAI(r, "ks_silverstone", "national")) {
		t.Fatal("a layout folder was written; the server reads only <track>/ai")
	}
	got := d.Capability().Layouts
	if len(got) != 2 || !got[0].Server || got[0].Layout != "gp" || got[0].Lines != 2 || got[1].Server || !got[1].Other {
		t.Fatalf("capability = %+v", got)
	}
	if err := d.Copy(t.Context(), "ks_silverstone", "gp"); !errors.Is(err, ErrExists) {
		t.Fatalf("copying the held layout again: %v", err)
	}

	// Another layout swaps every file: the old overtaking lines go.
	if err := d.Copy(t.Context(), "ks_silverstone", "national"); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dir)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if strings.Join(names, ",") != ".hostd-layout,fast_lane.ai" || string(read(t, filepath.Join(dir, MarkerFile))) != "national\n" {
		t.Fatalf("after the swap the folder holds %v", names)
	}
	siblings, _ := os.ReadDir(filepath.Dir(dir))
	if len(siblings) != 1 {
		t.Fatalf("temporary folders left in the track folder: %v", siblings)
	}
}

func TestCopyMultiLayoutLeavesALineHostdDidNotWrite(t *testing.T) {
	r := newRig(t)
	r.line(r.game, "ks_silverstone", "gp", "fast_lane.ai")
	r.line(r.server, "ks_silverstone", "", "fast_lane.ai") // no marker: the owner's own
	d := r.copyDetector()
	if err := d.Copy(t.Context(), "ks_silverstone", "gp"); !errors.Is(err, ErrNotHostd) {
		t.Fatalf("err = %v, want ErrNotHostd", err)
	}
	if string(read(t, filepath.Join(serverAI(r, "ks_silverstone", ""), "fast_lane.ai"))) != "spline ks_silverstonefast_lane.ai" {
		t.Fatal("the owner's line was replaced")
	}
}

func TestCopyRefusals(t *testing.T) {
	for _, tc := range []struct {
		name          string
		track, layout string
		setup         func(r *rig)
		noContentDir  bool
		want          error
	}{
		{"not in the game", "magione", "", func(*rig) {}, false, ErrNoSource},
		{"no content dir", "magione", "", func(r *rig) { r.line(r.game, "magione", "", "fast_lane.ai") }, true, ErrNoSource},
		{"only rb lines in the game", "magione", "", func(r *rig) { r.line(r.game, "magione", "", "fast_lane_rb1.ai") }, false, ErrNoSource},
		{"already on the server, not made by hostd", "magione", "", func(r *rig) {
			r.line(r.game, "magione", "", "fast_lane.ai")
			r.line(r.server, "magione", "", "fast_lane.ai")
		}, false, ErrNotHostd},
		{"already copied by hostd", "magione", "", func(r *rig) {
			r.line(r.game, "magione", "", "fast_lane.ai")
			r.line(r.server, "magione", "", "fast_lane.ai")
			r.marker("magione", "")
		}, false, ErrExists},
		{"track traversal", "../x", "", func(*rig) {}, false, ErrInvalidName},
		{"layout traversal", "magione", "../../x", func(*rig) {}, false, ErrInvalidName},
		{"slash in track", "a/b", "", func(*rig) {}, false, ErrInvalidName},
		{"backslash in layout", "magione", `a\b`, func(*rig) {}, false, ErrInvalidName},
		{"dot track", ".", "", func(*rig) {}, false, ErrInvalidName},
		{"drive letter", "C:", "", func(*rig) {}, false, ErrInvalidName},
		{"drive layout", "magione", "C:", func(*rig) {}, false, ErrInvalidName},
		{"empty track", "", "", func(*rig) {}, false, ErrInvalidName},
		{"nul in track", "ma\x00gione", "", func(*rig) {}, false, ErrInvalidName},
		{"absolute track", "/etc", "", func(*rig) {}, false, ErrInvalidName},
		{"long name", strings.Repeat("a", 500), "", func(*rig) {}, false, ErrInvalidName},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			tc.setup(r)
			d := r.copyDetector()
			if tc.noContentDir {
				d = New(Options{Exe: r.exe, ServerDir: r.server})
			}
			err := d.Copy(t.Context(), tc.track, tc.layout)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if !errors.Is(tc.want, ErrExists) && !errors.Is(tc.want, ErrNotHostd) && exists(filepath.Join(r.server, "content")) {
				t.Fatal("a refused copy created content/")
			}
		})
	}
}

func symlinkOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("cannot create symlinks here: %v", err)
	}
}

func TestCopyRefusesSymlinksInTheGameInstall(t *testing.T) {
	outside := t.TempDir()
	writeFile(t, filepath.Join(outside, "fast_lane.ai"), []byte("secret"))
	for name, setup := range map[string]func(r *rig){
		"ai folder is a link": func(r *rig) {
			symlinkOrSkip(t, outside, filepath.Join(r.game, "tracks", "magione", "ai"))
		},
		"track folder is a link": func(r *rig) {
			writeFile(t, filepath.Join(outside, "ai", "fast_lane.ai"), []byte("secret"))
			symlinkOrSkip(t, outside, filepath.Join(r.game, "tracks", "magione"))
		},
		"fast_lane.ai is a link": func(r *rig) {
			symlinkOrSkip(t, filepath.Join(outside, "fast_lane.ai"), filepath.Join(r.game, "tracks", "magione", "ai", "fast_lane.ai"))
		},
		"an rb line is a link": func(r *rig) {
			r.line(r.game, "magione", "", "fast_lane.ai")
			symlinkOrSkip(t, filepath.Join(outside, "fast_lane.ai"), filepath.Join(r.game, "tracks", "magione", "ai", "fast_lane_rb1.ai"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			setup(r)
			d := r.copyDetector()
			if err := d.Copy(t.Context(), "magione", ""); !errors.Is(err, ErrUnsafe) {
				t.Fatalf("err = %v, want ErrUnsafe", err)
			}
			if exists(serverAI(r, "magione", "")) {
				t.Fatal("something was copied")
			}
		})
	}
}

func TestCopyNeverWritesOutsideTheServerFolder(t *testing.T) {
	outside := t.TempDir()
	for name, link := range map[string]func(r *rig) string{
		"content is a link":        func(r *rig) string { return filepath.Join(r.server, "content") },
		"tracks is a link":         func(r *rig) string { return filepath.Join(r.server, "content", "tracks") },
		"track is a link":          func(r *rig) string { return filepath.Join(r.server, "content", "tracks", "magione") },
		"ai folder is link":        func(r *rig) string { return filepath.Join(r.server, "content", "tracks", "magione", "ai") },
		"single ai folder is link": func(r *rig) string { return filepath.Join(r.server, "content", "tracks", "magione", "ai") },
		"content is a file":        nil,
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			layout := ""
			r.line(r.game, "magione", "", "fast_lane.ai")
			if name == "ai folder is link" {
				layout = "gp" // the swap path
				r.line(r.game, "magione", "gp", "fast_lane.ai")
			}
			if link == nil {
				writeFile(t, filepath.Join(r.server, "content"), []byte("a file"))
			} else {
				symlinkOrSkip(t, outside, link(r))
			}
			d := r.copyDetector()
			if err := d.Copy(t.Context(), "magione", layout); !errors.Is(err, ErrUnsafe) {
				t.Fatalf("err = %v, want ErrUnsafe", err)
			}
			if entries, _ := os.ReadDir(outside); len(entries) != 0 {
				t.Fatalf("wrote outside the server folder: %v", entries)
			}
		})
	}
}

// A failed copy leaves the old folder exactly as it was.
func TestCopyFailureLeavesTheOldFolderIntact(t *testing.T) {
	for _, layout := range []string{"", "gp"} {
		t.Run("layout "+layout, func(t *testing.T) {
			r := newRig(t)
			r.line(r.game, "magione", layout, "fast_lane.ai")
			r.line(r.game, "magione", layout, "fast_lane_rb1.ai")
			ai := serverAI(r, "magione", "")
			writeFile(t, filepath.Join(ai, "fast_lane_rb1.ai"), []byte("hostd's old line"))
			writeFile(t, filepath.Join(ai, MarkerFile), []byte("other\n"))
			before := snapshot(t, ai)
			d := r.copyDetector()
			d.beforeSwap = func() error { return errors.New("injected failure") }
			if err := d.Copy(t.Context(), "magione", layout); err == nil {
				t.Fatal("the copy succeeded")
			}
			if snapshot(t, ai) != before {
				t.Fatal("the old folder was changed by a failed copy")
			}
			if entries, _ := os.ReadDir(filepath.Dir(ai)); len(entries) != 1 {
				t.Fatalf("temporary folders left: %v", entries)
			}
		})
	}
}

// An ai folder hostd did not create is the owner's: refused, byte for byte
// untouched, subfolders and links included.
func TestCopyRefusesAnUnmarkedFolderAndLeavesItUntouched(t *testing.T) {
	for _, layout := range []string{"", "gp"} {
		t.Run("layout "+layout, func(t *testing.T) {
			r := newRig(t)
			r.line(r.game, "magione", layout, "fast_lane.ai")
			ai := serverAI(r, "magione", "")
			writeFile(t, filepath.Join(ai, "fast_lane_rb1.ai"), []byte("the owner's own line"))
			writeFile(t, filepath.Join(ai, "sub", "keep.txt"), []byte("kept"))
			symlinkOrSkip(t, "fast_lane_rb1.ai", filepath.Join(ai, "link.ai"))
			before := snapshot(t, ai)
			if err := r.copyDetector().Copy(t.Context(), "magione", layout); !errors.Is(err, ErrNotHostd) {
				t.Fatalf("err = %v, want ErrNotHostd", err)
			}
			if after := snapshot(t, ai); after != before {
				t.Fatalf("the owner's folder changed:\n%s\nbecame\n%s", before, after)
			}
			if entries, _ := os.ReadDir(filepath.Dir(ai)); len(entries) != 1 {
				t.Fatalf("temporary folders left: %v", entries)
			}
		})
	}
}

// snapshot describes every entry under dir: its path, kind and content.
func snapshot(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(dir, func(p string, e os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		switch {
		case e.Type()&os.ModeSymlink != 0:
			target, _ := os.Readlink(p)
			b.WriteString(rel + " -> " + target + "\n")
		case e.IsDir():
			b.WriteString(rel + "/\n")
		default:
			b.WriteString(rel + ": " + string(read(t, p)) + "\n")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// A folder hostd made, for another layout, is replaced whole: nothing of the
// old one stays, and the marker names the new layout (empty for a single one).
func TestCopyReplacesAFolderHostdMade(t *testing.T) {
	r := newRig(t)
	r.line(r.game, "magione", "", "fast_lane.ai")
	ai := serverAI(r, "magione", "")
	writeFile(t, filepath.Join(ai, "fast_lane_rb9.ai"), []byte("stale"))
	writeFile(t, filepath.Join(ai, MarkerFile), []byte("old\n"))
	if err := r.copyDetector().Copy(t.Context(), "magione", ""); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(ai)
	if len(entries) != 2 || exists(filepath.Join(ai, "fast_lane_rb9.ai")) {
		t.Fatalf("the folder holds %v", entries)
	}
	if string(read(t, filepath.Join(ai, MarkerFile))) != "\n" {
		t.Fatal("a single-layout copy must write an empty marker")
	}
	if siblings, _ := os.ReadDir(filepath.Dir(ai)); len(siblings) != 1 {
		t.Fatalf("temporary folders left: %v", siblings)
	}
}

func TestCopyHonoursACancelledContext(t *testing.T) {
	r := newRig(t)
	r.line(r.game, "magione", "", "fast_lane.ai")
	d := r.copyDetector()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := d.Copy(ctx, "magione", ""); err == nil {
		t.Fatal("a cancelled copy succeeded")
	}
	if exists(serverAI(r, "magione", "")) {
		t.Fatal("a cancelled copy left files")
	}
}
