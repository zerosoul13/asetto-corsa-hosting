package aidetect

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
)

// Why a copy did not happen. The web screen maps each to its own notice.
var (
	ErrInvalidName = errors.New("that track or layout name is not valid")
	ErrNoSource    = errors.New("the game install has no AI line for this layout")
	ErrExists      = errors.New("the server already has an AI line for this layout")
	ErrUnsafe      = errors.New("refused: a link or an unexpected file is in the way")
)

// maxLineBytes bounds one copied file; real AI lines are a few megabytes.
const maxLineBytes = 64 << 20

// Copy copies the AI lines of one layout, ai/fast_lane.ai and any
// ai/fast_lane_rbN.ai, from the game's content folder into the server's
// content folder, then forgets the cached capability. It writes only under
// the server folder, refuses any link in either path, never replaces a
// fast_lane.ai the server already has, and either finishes or leaves no file
// behind.
func (d *Detector) Copy(ctx context.Context, track, layout string) error {
	if !safeName(track) || (layout != "" && !safeName(layout)) {
		return ErrInvalidName
	}
	if d.o.ContentDir == "" {
		return ErrNoSource
	}
	d.copyMu.Lock()
	defer d.copyMu.Unlock()
	src, err := os.OpenRoot(d.o.ContentDir)
	if err != nil {
		return ErrNoSource
	}
	defer func() { _ = src.Close() }()
	dst, err := os.OpenRoot(d.o.ServerDir)
	if err != nil {
		return fmt.Errorf("open the server folder: %w", err)
	}
	defer func() { _ = dst.Close() }()
	if err := copyLayout(ctx, src, dst, track, layout); err != nil {
		return err
	}
	d.Invalidate()
	return nil
}

// copyLayout copies one layout's lines. AssettoServer 0.0.54 reads
// content/tracks/<track>/ai/ and ignores the layout (AiSplineLocator.cs at
// v0.0.54), so the lines of a layout go to that one folder, with a marker that
// names the layout; a single-layout track just gets its ai folder.
func copyLayout(ctx context.Context, src, dst *os.Root, track, layout string) error {
	srcDir := "tracks/" + path.Join(layoutRel(track, layout), "ai")
	if layout == "" {
		return copyAILines(ctx, src, srcDir, dst, "content/tracks/"+track+"/ai")
	}
	names, err := sourceLines(src, srcDir)
	if err != nil {
		return err
	}
	return swapLayout(ctx, src, srcDir, dst, "content/tracks/"+track, layout, names)
}

// copyAILines copies the AI files of srcDir (under src) to dstDir (under dst).
func copyAILines(ctx context.Context, src *os.Root, srcDir string, dst *os.Root, dstDir string) error {
	names, err := sourceLines(src, srcDir)
	if err != nil {
		return err
	}
	if err := noLinks(dst, dstDir); err != nil {
		return err
	}
	if _, err := dst.Lstat(dstDir + "/" + lineFile); err == nil {
		return ErrExists
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := dst.MkdirAll(dstDir, 0o755); err != nil {
		return fmt.Errorf("create the server's ai folder: %w", err)
	}
	return stageAndPublish(ctx, src, srcDir, dst, dstDir, names)
}

// swapLayout puts the lines of layout in trackDir/ai. It builds the new folder
// beside the old one and swaps them with renames, so the server never sees a
// half-written folder and no stale fast_lane_rbN.ai of the old layout stays.
func swapLayout(ctx context.Context, src *os.Root, srcDir string, dst *os.Root, trackDir, layout string, names []string) (err error) {
	ai := trackDir + "/ai"
	if err := noLinks(dst, ai); err != nil {
		return err
	}
	if err := replaceable(dst, ai, layout); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := dst.MkdirAll(trackDir, 0o755); err != nil {
		return fmt.Errorf("create the server's track folder: %w", err)
	}
	token := make([]byte, 6)
	_, _ = rand.Read(token)
	fresh, old := trackDir+"/.ai-new-"+hex.EncodeToString(token), trackDir+"/.ai-old-"+hex.EncodeToString(token)
	defer func() { _ = dst.RemoveAll(fresh) }()
	if err := buildLayoutDir(ctx, src, srcDir, dst, fresh, layout, names); err != nil {
		return err
	}
	return swapDirs(dst, fresh, ai, old)
}

func buildLayoutDir(ctx context.Context, src *os.Root, srcDir string, dst *os.Root, dir, layout string, names []string) error {
	if err := dst.Mkdir(dir, 0o755); err != nil {
		return err
	}
	for _, n := range names {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := copyFile(src, srcDir+"/"+n, dst, dir+"/"+n); err != nil {
			return fmt.Errorf("copy %s: %w", n, err)
		}
	}
	return writeMarker(dst, dir+"/"+MarkerFile, layout)
}

func writeMarker(dst *os.Root, name, layout string) error {
	f, err := dst.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if _, err = f.WriteString(layout + "\n"); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// swapDirs renames fresh to ai, moving a current ai aside first and removing
// it once the new one is in place. A failure puts the old folder back.
func swapDirs(dst *os.Root, fresh, ai, old string) error {
	_, statErr := dst.Lstat(ai)
	had := statErr == nil
	if had {
		if err := dst.Rename(ai, old); err != nil {
			return fmt.Errorf("move the old ai folder aside: %w", err)
		}
	}
	if err := dst.Rename(fresh, ai); err != nil {
		if had {
			_ = dst.Rename(old, ai)
		}
		return fmt.Errorf("place the ai folder: %w", err)
	}
	if had {
		_ = dst.RemoveAll(old)
	}
	return nil
}

// replaceable reports whether the server's ai folder may be replaced with the
// lines of layout: it may when missing or empty, or when hostd's marker says
// it holds another layout. A folder that already holds this layout, or one
// hostd did not write, is left alone.
func replaceable(dst *os.Root, ai, layout string) error {
	f, err := dst.Open(ai)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return ErrUnsafe
	}
	entries, _ := f.ReadDir(-1)
	_ = f.Close()
	if len(entries) == 0 {
		return nil
	}
	held := readMarkerRoot(dst, ai+"/"+MarkerFile)
	if held == "" {
		return ErrExists
	}
	if _, err := dst.Lstat(ai + "/" + lineFile); held == layout && err == nil {
		return ErrExists
	}
	return nil
}

func readMarkerRoot(r *os.Root, name string) string {
	info, err := r.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxMarkerBytes {
		return ""
	}
	f, err := r.Open(name)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	b, _ := io.ReadAll(io.LimitReader(f, maxMarkerBytes))
	return strings.TrimSpace(string(b))
}

func layoutRel(track, layout string) string {
	if layout == "" {
		return track
	}
	return track + "/" + layout
}

// sourceLines lists the AI files in the game's ai folder. A link anywhere on
// the way, or as one of the files, refuses the copy.
func sourceLines(src *os.Root, dir string) ([]string, error) {
	if err := noLinks(src, dir); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ErrNoSource
		}
		return nil, err
	}
	f, err := src.Open(dir)
	if err != nil {
		return nil, ErrNoSource
	}
	entries, err := f.ReadDir(-1)
	_ = f.Close()
	if err != nil {
		return nil, fmt.Errorf("read the game's ai folder: %w", err)
	}
	return lineNames(entries)
}

// lineNames picks the AI files out of entries and checks each is a plain file.
func lineNames(entries []fs.DirEntry) ([]string, error) {
	var names []string
	for _, e := range entries {
		name := e.Name()
		if name != lineFile && !overtakeLine.MatchString(name) {
			continue
		}
		if !e.Type().IsRegular() {
			return nil, ErrUnsafe // a link, folder or device named like a line
		}
		names = append(names, name)
	}
	if !slices.Contains(names, lineFile) {
		return nil, ErrNoSource
	}
	slices.Sort(names)
	return names, nil
}

// noLinks walks rel from the root of r and refuses a link or a file where a
// folder belongs. A missing folder ends the walk without an error from the
// root's side only when it does not exist yet (the caller creates it); for a
// source, the caller reads it afterwards and finds it absent.
func noLinks(r *os.Root, rel string) error {
	cur := ""
	for _, part := range splitSlash(rel) {
		cur = path.Join(cur, part)
		info, err := r.Lstat(cur)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil
		case err != nil:
			return fmt.Errorf("%w: %w", ErrUnsafe, err)
		case info.Mode()&fs.ModeSymlink != 0 || !info.IsDir():
			return ErrUnsafe
		}
	}
	return nil
}

func splitSlash(p string) []string {
	var out []string
	start := 0
	for i := 0; i <= len(p); i++ {
		if i == len(p) || p[i] == '/' {
			if i > start {
				out = append(out, p[start:i])
			}
			start = i + 1
		}
	}
	return out
}

// staging tracks the files of one copy so a failure can take them all back.
type staging struct {
	dst    *os.Root
	dir    string
	suffix string
	temps  []string // names written under their temporary name
	placed []string // names renamed into place
}

// rollback removes everything this copy created.
func (g *staging) rollback() {
	for _, n := range g.temps {
		_ = g.dst.Remove(g.dir + "/" + n + g.suffix)
	}
	for _, n := range g.placed {
		_ = g.dst.Remove(g.dir + "/" + n)
	}
}

// stageAndPublish writes every file to a temporary name beside its final
// place, and only when all are written renames them into place.
func stageAndPublish(ctx context.Context, src *os.Root, srcDir string, dst *os.Root, dstDir string, names []string) (err error) {
	token := make([]byte, 6)
	_, _ = rand.Read(token)
	g := &staging{dst: dst, dir: dstDir, suffix: ".tmp-" + hex.EncodeToString(token)}
	defer func() {
		if err != nil {
			g.rollback()
		}
	}()
	for _, n := range names {
		if err = ctx.Err(); err != nil {
			return err
		}
		g.temps = append(g.temps, n)
		if err = copyFile(src, srcDir+"/"+n, dst, dstDir+"/"+n+g.suffix); err != nil {
			return fmt.Errorf("copy %s: %w", n, err)
		}
	}
	for _, n := range names {
		if err = dst.Rename(dstDir+"/"+n+g.suffix, dstDir+"/"+n); err != nil {
			return fmt.Errorf("place %s: %w", n, err)
		}
		g.placed = append(g.placed, n)
		g.temps = g.temps[1:]
	}
	return nil
}

// copyFile copies one regular file of at most maxLineBytes.
func copyFile(src *os.Root, from string, dst *os.Root, to string) (err error) {
	in, err := src.Open(from)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	info, err := in.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return cmpErr(err, ErrUnsafe)
	}
	out, err := dst.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := out.Close(); err == nil {
			err = cerr
		}
	}()
	n, err := io.Copy(out, io.LimitReader(in, maxLineBytes+1))
	if err != nil {
		return err
	}
	if n > maxLineBytes {
		return fmt.Errorf("%s is larger than %d MiB", from, maxLineBytes>>20)
	}
	return out.Sync()
}

// cmpErr returns err when set, else fallback.
func cmpErr(err, fallback error) error {
	if err != nil {
		return err
	}
	return fallback
}
