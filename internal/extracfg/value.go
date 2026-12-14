package extracfg

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

type kind int

const (
	kindInvalid kind = iota
	kindBool
	kindInt
	kindString
)

// Value is a YAML scalar: a bool, an int or a string.
type Value struct {
	kind kind
	b    bool
	i    int
	s    string
}

// Bool, Int and String build scalar values.
func Bool(b bool) Value     { return Value{kind: kindBool, b: b} }
func Int(i int) Value       { return Value{kind: kindInt, i: i} }
func String(s string) Value { return Value{kind: kindString, s: s} }

// AsBool, AsInt and AsString report the value in that type.
func (v Value) AsBool() (bool, bool)     { return v.b, v.kind == kindBool }
func (v Value) AsInt() (int, bool)       { return v.i, v.kind == kindInt }
func (v Value) AsString() (string, bool) { return v.s, v.kind == kindString }

var (
	intRE   = regexp.MustCompile(`^-?[0-9]+$`)
	plainRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_./-]*( [A-Za-z0-9_./-]+)*$`)
)

// reserved words a plain string must not equal, or YAML reads another type.
var reserved = map[string]bool{
	"true": true, "false": true, "null": true, "yes": true, "no": true,
	"on": true, "off": true, "y": true, "n": true,
}

// encode renders the value as it is written after "key: ".
func (v Value) encode() (string, error) {
	switch v.kind {
	case kindBool:
		return strconv.FormatBool(v.b), nil
	case kindInt:
		return strconv.Itoa(v.i), nil
	case kindString:
		return quote(v.s)
	}
	return "", fmt.Errorf("%w: zero Value", ErrUnsupported)
}

func quote(s string) (string, error) {
	if strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return "", fmt.Errorf("%w: control characters in string", ErrUnsupported)
	}
	if plainRE.MatchString(s) && !reserved[strings.ToLower(s)] {
		return s, nil
	}
	return "'" + strings.ReplaceAll(s, "'", "''") + "'", nil
}

// decode reads a scalar token (no surrounding comment).
func decode(tok string) (Value, error) {
	switch {
	case tok == "":
		return String(""), nil
	case tok[0] == '\'':
		return String(strings.ReplaceAll(tok[1:len(tok)-1], "''", "'")), nil
	case tok[0] == '"':
		return unquoteDouble(tok)
	case tok[0] == '[' || tok[0] == '{':
		return Value{}, fmt.Errorf("%w: %q is a collection, not a scalar", ErrUnsupported, tok)
	}
	return decodePlain(tok), nil
}

func decodePlain(tok string) Value {
	if tok == "true" || tok == "false" {
		return Bool(tok == "true")
	}
	if intRE.MatchString(tok) {
		if n, err := strconv.Atoi(tok); err == nil {
			return Int(n)
		}
	}
	return String(tok)
}

func unquoteDouble(tok string) (Value, error) {
	body := tok[1 : len(tok)-1]
	var b strings.Builder
	for i := 0; i < len(body); i++ {
		if body[i] != '\\' {
			b.WriteByte(body[i])
			continue
		}
		i++
		if i >= len(body) || (body[i] != '\\' && body[i] != '"') {
			return Value{}, fmt.Errorf("%w: unsupported escape in %q", ErrUnsupported, tok)
		}
		b.WriteByte(body[i])
	}
	return String(b.String()), nil
}

// splitFlow splits the inside of "[a, 'b, c']" into items.
func splitFlow(tok string) ([]string, error) {
	inner := strings.TrimSpace(tok[1 : len(tok)-1])
	if inner == "" {
		return nil, nil
	}
	var items []string
	for inner != "" {
		item, rest, err := nextFlowItem(inner)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
		inner = strings.TrimSpace(rest)
	}
	return items, nil
}

func nextFlowItem(s string) (item, rest string, err error) {
	if s[0] == '\'' || s[0] == '"' {
		n, err := quotedLen(s, s[0])
		if err != nil {
			return "", "", err
		}
		v, err := decode(s[:n])
		if err != nil {
			return "", "", err
		}
		return v.s, strings.TrimPrefix(strings.TrimSpace(s[n:]), ","), nil
	}
	head, tail, _ := strings.Cut(s, ",")
	head = strings.TrimSpace(head)
	if head == "" || strings.ContainsAny(head, "[]{}#&*!|>") {
		return "", "", fmt.Errorf("%w: unsupported flow item %q", ErrUnsupported, head)
	}
	return head, tail, nil
}
