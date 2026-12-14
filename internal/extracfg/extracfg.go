// Package extracfg reads and edits AssettoServer's cfg/extra_cfg.yml without
// disturbing the bytes it does not change.
//
// AssettoServer generates that file with a comment above every key, and the
// operator hand-edits it. A YAML library would drop every comment on write, so
// this package keeps the file as a list of raw lines and rewrites only the
// line (or inserts only the line) an edit targets. It understands just the
// subset AssettoServer writes: top-level scalars and flow lists, one level of
// nested maps, comments, and plugin configs in further "---" documents.
// Anything else is an error rather than a guess.
//
// It is a package of its own, not part of servercfg, because servercfg is the
// INI model of server_cfg.ini and entry_list.ini; this is a different format
// with a different version, and later slices fold the two versions together at
// the call site.
package extracfg

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	maxFileBytes = 1 << 20
	maxLineBytes = 4096
	docSeparator = "---"
	bom          = "\xef\xbb\xbf"
)

// Errors callers can match on.
var (
	ErrNotFound    = errors.New("extracfg: key not found")
	ErrUnsupported = errors.New("extracfg: unsupported YAML")
	ErrAmbiguous   = errors.New("extracfg: key or document appears more than once")
	ErrStale       = errors.New("extracfg: file changed on disk since it was read")
)

type line struct {
	text string
	eol  string
}

// File is a parsed extra_cfg.yml. It is not safe for concurrent use.
type File struct {
	bom   bool
	lines []line
}

// Parse validates data and wraps it. Every accepted input round-trips: Bytes
// returns exactly data.
func Parse(data []byte) (*File, error) {
	if len(data) > maxFileBytes {
		return nil, fmt.Errorf("%w: file is %d bytes, limit %d", ErrUnsupported, len(data), maxFileBytes)
	}
	if !utf8.Valid(data) {
		return nil, fmt.Errorf("%w: not valid UTF-8", ErrUnsupported)
	}
	f := &File{}
	text := string(data)
	if strings.HasPrefix(text, bom) {
		f.bom = true
		text = text[len(bom):]
	}
	f.lines = splitLines(text)
	if err := validateLines(f.lines, 1); err != nil {
		return nil, err
	}
	if err := validateStructure(f.lines); err != nil {
		return nil, err
	}
	return f, nil
}

func splitLines(text string) []line {
	var out []line
	for text != "" {
		i := strings.IndexByte(text, '\n')
		if i < 0 {
			out = append(out, line{text: text})
			break
		}
		l := line{text: text[:i], eol: "\n"}
		if strings.HasSuffix(l.text, "\r") {
			l.text = l.text[:len(l.text)-1]
			l.eol = "\r\n"
		}
		out = append(out, l)
		text = text[i+1:]
	}
	return out
}

// Bytes returns the file contents, byte-identical to what was parsed plus any
// edits.
func (f *File) Bytes() []byte {
	var b strings.Builder
	if f.bom {
		b.WriteString(bom)
	}
	for _, l := range f.lines {
		b.WriteString(l.text)
		b.WriteString(l.eol)
	}
	return []byte(b.String())
}

// Version is the hex SHA-256 of Bytes. It changes exactly when the bytes do.
func (f *File) Version() string {
	sum := sha256.Sum256(f.Bytes())
	return hex.EncodeToString(sum[:])
}

// eol is the line ending new lines use: the first one the file has.
func (f *File) eol() string {
	for _, l := range f.lines {
		if l.eol != "" {
			return l.eol
		}
	}
	return "\n"
}

// separators returns the indexes of every "---" line.
func (f *File) separators() []int {
	var out []int
	for i, l := range f.lines {
		if l.text == docSeparator {
			out = append(out, i)
		}
	}
	return out
}

// mainDoc is document 1 as a line range [lo, hi), and the index of the first
// plugin separator. A leading "---" (only blank or comment lines before it)
// opens document 1 instead of ending an empty one, as YAML parsers read it.
func (f *File) mainDoc() (lo, hi, pluginSep int) {
	seps := f.separators()
	if len(seps) == 0 {
		return 0, len(f.lines), 0
	}
	if f.hasContent(0, seps[0]) {
		return 0, seps[0], 0
	}
	if len(seps) == 1 {
		return seps[0] + 1, len(f.lines), 1
	}
	return seps[0] + 1, seps[1], 1
}

func (f *File) hasContent(lo, hi int) bool {
	for _, l := range f.lines[lo:hi] {
		if isContent(l.text) {
			return true
		}
	}
	return false
}

func (f *File) clone() *File {
	return &File{bom: f.bom, lines: append([]line(nil), f.lines...)}
}

// splice describes an edit as the lines it leaves alone: the first prefix lines
// and the old/new tails must be unchanged.
type splice struct{ prefix, oldTail, newTail int }

// commit installs cand as the new content only if it re-parses and every line
// outside the splice is identical to before. check runs against the re-parsed
// candidate to confirm the edit says what was intended.
func (f *File) commit(cand *File, sp splice, check func(*File) error) error {
	re, err := Parse(cand.Bytes())
	if err != nil {
		return fmt.Errorf("extracfg: edit produced invalid file: %w", err)
	}
	if err := sameOutside(f.lines, re.lines, sp); err != nil {
		return err
	}
	if err := check(re); err != nil {
		return err
	}
	f.lines = re.lines
	return nil
}

func sameOutside(old, cur []line, sp splice) error {
	for i := 0; i < sp.prefix; i++ {
		if old[i].text != cur[i].text {
			return fmt.Errorf("extracfg: edit changed untouched line %d", i+1)
		}
	}
	oldTail, newTail := old[sp.oldTail:], cur[sp.newTail:]
	if len(oldTail) != len(newTail) {
		return errors.New("extracfg: edit changed untouched lines")
	}
	for i := range oldTail {
		if oldTail[i].text != newTail[i].text {
			return errors.New("extracfg: edit changed untouched lines")
		}
	}
	return nil
}
