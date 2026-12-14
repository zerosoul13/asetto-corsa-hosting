package extracfg

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

var keyRE = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_-]*):( .*)?$`)

// keyLine is a "key: value" line split into its parts.
type keyLine struct {
	indent int
	key    string
	rest   string // everything after the colon
}

func indentOf(s string) int { return len(s) - len(strings.TrimLeft(s, " ")) }

// parseTag recognises a "!Tag" document tag line, with an optional comment.
func parseTag(s string) (string, bool) {
	tag := s
	if i := strings.Index(s, " #"); i >= 0 {
		tag = strings.TrimRight(s[:i], " ")
	}
	return tag, tagRE.MatchString(tag)
}

func isBlank(s string) bool { return strings.TrimSpace(s) == "" }

func isComment(s string) bool { return strings.HasPrefix(strings.TrimLeft(s, " "), "#") }

func isContent(s string) bool { return !isBlank(s) && !isComment(s) && s != docSeparator }

// parseKey splits a mapping line. ok is false for blanks, comments, list
// items and anything else that is not "key:".
func parseKey(s string) (keyLine, bool) {
	ind := indentOf(s)
	m := keyRE.FindStringSubmatch(s[ind:])
	if m == nil {
		return keyLine{}, false
	}
	return keyLine{indent: ind, key: m[1], rest: s[ind+len(m[1])+1:]}, true
}

// validateLines enforces the supported subset on every line of one or more
// documents. firstLine is the 1-based number of lines[0], for messages.
func validateLines(lines []line, firstLine int) error {
	for i, l := range lines {
		if err := validateLine(l.text); err != nil {
			return fmt.Errorf("%w: line %d: %w", ErrUnsupported, firstLine+i, err)
		}
	}
	return nil
}

func validateLine(s string) error {
	if len(s) > maxLineBytes {
		return fmt.Errorf("longer than %d bytes", maxLineBytes)
	}
	if strings.ContainsRune(s, '\r') {
		return errors.New("bare carriage return")
	}
	if isBlank(s) && !strings.ContainsAny(s, "\t") {
		return nil
	}
	if isComment(s) {
		return nil
	}
	return validateCode(s)
}

func validateCode(s string) error {
	if strings.ContainsAny(s, "\t\x00") {
		return errors.New("tabs and control characters are not supported")
	}
	if s == docSeparator {
		return nil
	}
	if strings.HasPrefix(s, "---") || strings.HasPrefix(s, "...") {
		return errors.New("document markers other than a bare --- are not supported")
	}
	if _, ok := parseTag(s); ok {
		return nil
	}
	if kl, ok := parseKey(s); ok {
		_, _, err := scanValue(kl.rest)
		return err
	}
	return validateListItem(s)
}

func validateListItem(s string) error {
	body := strings.TrimLeft(s, " ")
	if body == "-" {
		return nil
	}
	if strings.HasPrefix(body, "- ") {
		item := strings.TrimLeft(body[2:], " ")
		if kl, ok := parseKey(item); ok {
			_, _, err := scanValue(kl.rest)
			return err
		}
		_, _, err := scanValue(" " + item)
		return err
	}
	return errors.New("not a key, list item, comment or document marker")
}

// scanValue finds the value inside rest (the text after a colon). It returns
// the byte range of the value; whatever follows must be blank or a comment.
// An empty value gives start == end.
func scanValue(rest string) (start, end int, err error) {
	start = len(rest) - len(strings.TrimLeft(rest, " "))
	s := rest[start:]
	switch {
	case s == "" || s[0] == '#':
		return start, start, nil
	case strings.ContainsRune("&*|>!@%`", rune(s[0])):
		return 0, 0, errors.New("anchors, aliases, tags and block scalars are not supported")
	}
	n, err := tokenLen(s)
	if err != nil {
		return 0, 0, err
	}
	end = start + n
	if tail := strings.TrimLeft(rest[end:], " "); tail != "" && (tail[0] != '#' || rest[end] != ' ') {
		return 0, 0, errors.New("unexpected text after value")
	}
	return start, end, nil
}

func tokenLen(s string) (int, error) {
	switch s[0] {
	case '\'':
		return quotedLen(s, '\'')
	case '"':
		return quotedLen(s, '"')
	case '[':
		return flowLen(s, ']')
	case '{':
		return flowLen(s, '}')
	}
	if i := strings.Index(s, " #"); i >= 0 {
		return len(strings.TrimRight(s[:i], " ")), nil
	}
	return len(strings.TrimRight(s, " ")), nil
}

func quotedLen(s string, q byte) (int, error) {
	for i := 1; i < len(s); i++ {
		switch {
		case s[i] == '\\' && q == '"':
			i++
		case s[i] != q:
		case q == '\'' && i+1 < len(s) && s[i+1] == '\'':
			i++
		default:
			return i + 1, nil
		}
	}
	return 0, errors.New("multi-line or unterminated quoted string")
}

func flowLen(s string, closer byte) (int, error) {
	for i := 1; i < len(s); i++ {
		switch s[i] {
		case '\'', '"':
			n, err := quotedLen(s[i:], s[i])
			if err != nil {
				return 0, err
			}
			i += n - 1
		case closer:
			return i + 1, nil
		}
	}
	return 0, errors.New("multi-line or unterminated flow collection")
}

// validateStructure rejects a key that has a value on its own line and also
// indented children, which no YAML parser accepts. List items and document
// separators reset the check, so block sequences of maps pass.
func validateStructure(lines []line) error {
	open := -1 // indent of the last key line that carries a value
	for i, l := range lines {
		if !isContent(l.text) {
			open = -1
			continue
		}
		ind := indentOf(l.text)
		if open >= 0 && ind > open {
			return fmt.Errorf("%w: line %d: indented under a key that already has a value", ErrUnsupported, i+1)
		}
		open = -1
		if kl, ok := parseKey(l.text); ok {
			if start, end, err := scanValue(kl.rest); err == nil && end > start {
				open = kl.indent
			}
		}
	}
	return nil
}
