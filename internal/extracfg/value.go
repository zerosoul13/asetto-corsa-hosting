package extracfg

import (
	"fmt"
	"math"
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
	kindFloat
	kindNull
)

// Value is a YAML scalar: a bool, an int or a string.
type Value struct {
	kind kind
	b    bool
	i    int
	s    string
	f    float64
}

// Bool, Int and String build scalar values.
func Bool(b bool) Value     { return Value{kind: kindBool, b: b} }
func Int(i int) Value       { return Value{kind: kindInt, i: i} }
func String(s string) Value { return Value{kind: kindString, s: s} }

// Float builds a float value; Null builds YAML null, which is also what a key
// with no value reads as.
func Float(f float64) Value { return Value{kind: kindFloat, f: f} }
func Null() Value           { return Value{kind: kindNull} }

// AsBool, AsInt and AsString report the value in that type.
func (v Value) AsBool() (bool, bool)     { return v.b, v.kind == kindBool }
func (v Value) AsInt() (int, bool)       { return v.i, v.kind == kindInt }
func (v Value) AsString() (string, bool) { return v.s, v.kind == kindString }
func (v Value) AsFloat() (float64, bool) { return v.f, v.kind == kindFloat }

// IsNull reports whether the value is null.
func (v Value) IsNull() bool { return v.kind == kindNull }

var (
	intRE   = regexp.MustCompile(`^-?[0-9]+$`)
	floatRE = regexp.MustCompile(`^-?[0-9]+\.[0-9]+([eE][+-]?[0-9]+)?$`)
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
		if plain := decodePlain(v.s); plain.kind != kindString && v.s != "" {
			return "", fmt.Errorf("%w: string %q reads back as another type; use Int, Float, Bool or Null", ErrUnsupported, v.s)
		}
		return quote(v.s)
	case kindFloat:
		return encodeFloat(v.f)
	case kindNull:
		return "null", nil
	}
	return "", fmt.Errorf("%w: zero Value", ErrUnsupported)
}

func encodeFloat(f float64) (string, error) {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return "", fmt.Errorf("%w: NaN and Inf are not supported", ErrUnsupported)
	}
	out := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.Contains(out, ".") {
		out += ".0"
	}
	return out, nil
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
		return Null(), nil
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
	switch strings.ToLower(tok) {
	case "true":
		return Bool(true)
	case "false":
		return Bool(false)
	case "null", "~":
		return Null()
	}
	if intRE.MatchString(tok) {
		if n, err := strconv.Atoi(tok); err == nil {
			return Int(n)
		}
	}
	if floatRE.MatchString(tok) {
		if f, err := strconv.ParseFloat(tok, 64); err == nil {
			return Float(f)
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
