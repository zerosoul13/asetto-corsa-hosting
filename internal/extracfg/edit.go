package extracfg

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

var (
	nameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)
	tagRE  = regexp.MustCompile(`^![A-Za-z_][A-Za-z0-9_.]*$`)
)

// target is where a path lives, or where it would be inserted.
type target struct {
	found    bool
	idx      int // line of the key when found
	insertAt int // line to insert before when not found
	indent   int
	key      string
	kl       keyLine
}

// scope is the set of lines a path resolves in: the first document of the
// file (tag == "") or the plugin document opened by a "!Tag" line.
type scope struct {
	f   *File
	tag string
}

// rng is the line range [lo, hi) of the scope, re-read on every call because
// edits move it.
func (s scope) rng() (lo, hi int, err error) {
	if s.tag == "" {
		return 0, s.f.firstDocEnd(), nil
	}
	r, ok := s.f.findPlugin(s.tag)
	if !ok {
		return 0, 0, fmt.Errorf("%w: document %s", ErrNotFound, s.tag)
	}
	return r.lo, r.hi, nil
}

func (s scope) at(f *File) scope { return scope{f: f, tag: s.tag} }

func splitPath(path string) ([]string, error) {
	parts := strings.Split(path, ".")
	if len(parts) > 2 {
		return nil, fmt.Errorf("%w: path %q nests deeper than one level", ErrUnsupported, path)
	}
	for _, p := range parts {
		if !nameRE.MatchString(p) {
			return nil, fmt.Errorf("%w: bad path %q", ErrUnsupported, path)
		}
	}
	return parts, nil
}

func (s scope) locate(path string) (target, error) {
	parts, err := splitPath(path)
	if err != nil {
		return target{}, err
	}
	lo, hi, err := s.rng()
	if err != nil {
		return target{}, err
	}
	indent := 0
	if len(parts) == 2 {
		parent, err := s.locate(parts[0])
		if err != nil {
			return target{}, err
		}
		if !parent.found {
			return target{}, fmt.Errorf("%w: %s", ErrNotFound, parts[0])
		}
		lo, hi, indent, err = s.f.block(parent, hi)
		if err != nil {
			return target{}, err
		}
	} else {
		hi = s.f.afterContent(lo, hi)
	}
	return s.f.find(parts[len(parts)-1], lo, hi, indent)
}

// afterContent trims trailing blank lines so appended keys follow the last
// real line.
func (f *File) afterContent(lo, hi int) int {
	for hi > lo && isBlank(f.lines[hi-1].text) {
		hi--
	}
	return hi
}

func isListItem(s string) bool { return strings.HasPrefix(strings.TrimLeft(s, " "), "- ") }

// blockEnd is the index of the last line owned by the mapping key at idx.
func (f *File) blockEnd(parent target, end int) int {
	last := parent.idx
	for j := parent.idx + 1; j < end; j++ {
		s := f.lines[j].text
		if isBlank(s) {
			continue
		}
		if indentOf(s) <= parent.kl.indent && !isListItem(s) {
			break
		}
		last = j
	}
	return last
}

// block returns the child range [lo, hi) of a mapping key and its child indent.
func (f *File) block(parent target, end int) (lo, hi, indent int, err error) {
	last := f.blockEnd(parent, end)
	indent = parent.kl.indent + 2
	for j := parent.idx + 1; j <= last; j++ {
		s := f.lines[j].text
		if !isContent(s) {
			continue
		}
		if isListItem(s) {
			return 0, 0, 0, fmt.Errorf("%w: %s is a list", ErrUnsupported, parent.key)
		}
		indent = indentOf(s)
		break
	}
	return parent.idx + 1, last + 1, indent, nil
}

func (f *File) find(key string, lo, hi, indent int) (target, error) {
	t := target{insertAt: hi, indent: indent, key: key}
	for i := lo; i < hi; i++ {
		kl, ok := parseKey(f.lines[i].text)
		if !ok || kl.indent != indent || kl.key != key {
			continue
		}
		if t.found {
			return target{}, fmt.Errorf("%w: %s", ErrAmbiguous, key)
		}
		t.found, t.idx, t.kl = true, i, kl
	}
	return t, nil
}

// hasChildren reports whether the key at idx owns indented lines or list items.
func (f *File) hasChildren(idx int, indent int) bool {
	for j := idx + 1; j < len(f.lines); j++ {
		s := f.lines[j].text
		if s == docSeparator {
			return false
		}
		if !isContent(s) {
			continue
		}
		return indentOf(s) > indent || (indentOf(s) == indent && strings.HasPrefix(s[indent:], "- "))
	}
	return false
}

// token returns the value text of a found key, rejecting keys that own children.
func (f *File) token(t target) (tok string, start, end int, err error) {
	start, end, err = scanValue(t.kl.rest)
	if err != nil {
		return "", 0, 0, fmt.Errorf("%w: %w", ErrUnsupported, err)
	}
	tok = t.kl.rest[start:end]
	if tok == "" && f.hasChildren(t.idx, t.kl.indent) {
		return "", 0, 0, fmt.Errorf("%w: %s is a mapping or block list", ErrUnsupported, t.key)
	}
	return tok, start, end, nil
}

func (s scope) found(path string) (target, string, error) {
	t, err := s.locate(path)
	if err != nil {
		return t, "", err
	}
	if !t.found {
		return t, "", fmt.Errorf("%w: %s", ErrNotFound, path)
	}
	tok, _, _, err := s.f.token(t)
	return t, tok, err
}

func (s scope) get(path string) (Value, error) {
	_, tok, err := s.found(path)
	if err != nil {
		return Value{}, err
	}
	return decode(tok)
}

func (s scope) getList(path string) ([]string, error) {
	_, tok, err := s.found(path)
	if err != nil || tok == "" {
		return nil, err
	}
	if tok[0] != '[' {
		return nil, fmt.Errorf("%w: %s is not a flow list", ErrUnsupported, path)
	}
	return splitFlow(tok)
}

func (s scope) set(path string, v Value) error {
	enc, err := v.encode()
	if err != nil {
		return err
	}
	return s.put(path, enc, true, func(re *File) error {
		got, err := s.at(re).get(path)
		if err != nil || got != v {
			return fmt.Errorf("extracfg: %s did not read back after edit", path)
		}
		return nil
	})
}

func (s scope) setList(path string, items []string) error {
	parts := make([]string, len(items))
	for i, it := range items {
		q, err := quote(it)
		if err != nil {
			return err
		}
		parts[i] = q
	}
	return s.put(path, "["+strings.Join(parts, ", ")+"]", false, func(re *File) error {
		got, err := s.at(re).getList(path)
		if err != nil || len(got) != len(items) || strings.Join(got, "\x00") != strings.Join(items, "\x00") {
			return fmt.Errorf("extracfg: %s did not read back after edit", path)
		}
		return nil
	})
}

// put replaces the value of path with enc, or inserts the key.
func (s scope) put(path, enc string, scalar bool, check func(*File) error) error {
	t, err := s.locate(path)
	if err != nil {
		return err
	}
	f := s.f
	cand := f.clone()
	var sp splice
	if t.found {
		sp, err = f.replaceValue(cand, t, enc, scalar)
	} else {
		sp = f.insertLine(cand, t, enc)
	}
	if err != nil {
		return err
	}
	return f.commit(cand, sp, check)
}

// Get reads a top-level scalar ("RconPort") or one nested level
// ("AiParams.MaxPlayerCount") of the first document.
func (f *File) Get(path string) (Value, error) { return scope{f: f}.get(path) }

// GetList reads a one-line flow list such as "[A, B]". An empty value is an
// empty list.
func (f *File) GetList(path string) ([]string, error) { return scope{f: f}.getList(path) }

// Set writes a scalar. A missing key is appended without a comment at the end
// of the first document (or of its parent mapping for a nested path).
func (f *File) Set(path string, v Value) error { return scope{f: f}.set(path, v) }

// SetList writes a one-line flow list: [A, B], or [] for no items.
func (f *File) SetList(path string, items []string) error { return scope{f: f}.setList(path, items) }

// Doc is a typed view of the plugin document opened by a tag line such as
// "!RubberbandConfiguration". It stays valid across edits; its methods fail
// with ErrNotFound while the document does not exist.
type Doc struct{ s scope }

// Doc returns the view for tag (including the leading "!").
func (f *File) Doc(tag string) Doc { return Doc{s: scope{f: f, tag: tag}} }

// Get, GetList, Set and SetList behave like the File methods, inside the
// document.
func (d Doc) Get(path string) (Value, error)            { return d.s.get(path) }
func (d Doc) GetList(path string) ([]string, error)     { return d.s.getList(path) }
func (d Doc) Set(path string, v Value) error            { return d.s.set(path, v) }
func (d Doc) SetList(path string, items []string) error { return d.s.setList(path, items) }

func (f *File) replaceValue(cand *File, t target, enc string, scalar bool) (splice, error) {
	tok, start, end, err := f.token(t)
	if err != nil {
		return splice{}, err
	}
	if err := checkShape(t.key, tok, scalar); err != nil {
		return splice{}, err
	}
	rest := t.kl.rest
	lead := rest[:start]
	if lead == "" {
		lead = " "
	}
	cand.lines[t.idx].text = strings.Repeat(" ", t.kl.indent) + t.key + ":" + lead + enc + rest[end:]
	return splice{prefix: t.idx, oldTail: t.idx + 1, newTail: t.idx + 1}, nil
}

// checkShape refuses to overwrite a collection with a scalar, or anything but
// a flow list with a list.
func checkShape(key, tok string, scalar bool) error {
	if tok == "" {
		return nil
	}
	if scalar && (tok[0] == '[' || tok[0] == '{') {
		return fmt.Errorf("%w: %s is a collection, not a scalar", ErrUnsupported, key)
	}
	if !scalar && tok[0] != '[' {
		return fmt.Errorf("%w: %s is not a flow list", ErrUnsupported, key)
	}
	return nil
}

func (f *File) insertLine(cand *File, t target, enc string) splice {
	eol := f.eol()
	nl := line{text: strings.Repeat(" ", t.indent) + t.key + ": " + enc, eol: eol}
	if t.insertAt == len(cand.lines) && t.insertAt > 0 && cand.lines[t.insertAt-1].eol == "" {
		cand.lines[t.insertAt-1].eol = eol
	}
	cand.lines = append(cand.lines[:t.insertAt], append([]line{nl}, cand.lines[t.insertAt:]...)...)
	return splice{prefix: t.insertAt, oldTail: t.insertAt, newTail: t.insertAt + 1}
}

// docRange is the body of one "---" document: lines [lo, hi).
type docRange struct{ lo, hi int }

func (f *File) pluginRanges() []docRange {
	var out []docRange
	for i, l := range f.lines {
		if l.text != docSeparator {
			continue
		}
		if n := len(out); n > 0 {
			out[n-1].hi = i
		}
		out = append(out, docRange{lo: i + 1, hi: len(f.lines)})
	}
	return out
}

// firstTag is the "!Tag" of the first content line of the lines, or "".
func firstTag(lines []line) string {
	for _, l := range lines {
		if !isContent(l.text) {
			continue
		}
		if tag, ok := parseTag(l.text); ok {
			return tag
		}
		return ""
	}
	return ""
}

func (f *File) findPlugin(name string) (docRange, bool) {
	for _, r := range f.pluginRanges() {
		if firstTag(f.lines[r.lo:r.hi]) == name {
			return r, true
		}
	}
	return docRange{}, false
}

// PluginDoc returns the YAML document opened by the tag line name, with LF line
// endings, or false when there is none.
func (f *File) PluginDoc(name string) (string, bool) {
	r, ok := f.findPlugin(name)
	if !ok {
		return "", false
	}
	var b strings.Builder
	for _, l := range f.lines[r.lo:r.hi] {
		b.WriteString(l.text)
		b.WriteByte('\n')
	}
	return b.String(), true
}

// SetPluginDoc replaces the document opened by the tag line name, or appends a new
// "---" document. body's first line must be the tag name; line endings are converted to
// the file's own.
func (f *File) SetPluginDoc(name, body string) error {
	norm, nl, err := checkPluginBody(name, body)
	if err != nil {
		return err
	}
	eol := f.eol()
	for i := range nl {
		nl[i].eol = eol
	}
	cand := f.clone()
	var sp splice
	if r, ok := f.findPlugin(name); ok {
		cand.lines = append(append(append([]line(nil), f.lines[:r.lo]...), nl...), f.lines[r.hi:]...)
		sp = splice{prefix: r.lo, oldTail: r.hi, newTail: r.lo + len(nl)}
	} else {
		sp = appendDoc(cand, nl, eol)
	}
	return f.commit(cand, sp, func(re *File) error {
		got, ok := re.PluginDoc(name)
		if !ok || got != norm {
			return errors.New("extracfg: plugin document did not read back after edit")
		}
		return nil
	})
}

func checkPluginBody(name, body string) (string, []line, error) {
	if !tagRE.MatchString(name) {
		return "", nil, fmt.Errorf("%w: bad plugin tag %q", ErrUnsupported, name)
	}
	norm := strings.ReplaceAll(body, "\r\n", "\n")
	norm = strings.TrimSuffix(norm, "\n") + "\n"
	nl := splitLines(norm)
	if err := validateLines(nl, 1); err != nil {
		return "", nil, err
	}
	if strings.Contains("\n"+norm, "\n"+docSeparator+"\n") {
		return "", nil, fmt.Errorf("%w: plugin document must not contain ---", ErrUnsupported)
	}
	if firstTag(nl) != name {
		return "", nil, fmt.Errorf("%w: plugin document must start with tag line %q", ErrUnsupported, name)
	}
	return norm, nl, nil
}

func appendDoc(cand *File, nl []line, eol string) splice {
	n := len(cand.lines)
	if n > 0 && cand.lines[n-1].eol == "" {
		cand.lines[n-1].eol = eol
	}
	cand.lines = append(cand.lines, line{text: docSeparator, eol: eol})
	cand.lines = append(cand.lines, nl...)
	return splice{prefix: n, oldTail: n, newTail: len(cand.lines)}
}
