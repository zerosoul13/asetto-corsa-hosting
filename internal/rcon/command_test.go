package rcon

import (
	"errors"
	"strings"
	"testing"
)

func TestSetTimeValidation(t *testing.T) {
	cases := []struct {
		name         string
		hour, minute int
		want         string
		ok           bool
	}{
		{"midnight", 0, 0, "settime 00:00", true},
		{"afternoon", 13, 45, "settime 13:45", true},
		{"last minute", 23, 59, "settime 23:59", true},
		{"hour 24", 24, 0, "", false},
		{"minute 60", 0, 60, "", false},
		{"negative hour", -1, 0, "", false},
		{"negative minute", 0, -1, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := SetTime(tc.hour, tc.minute)
			if (err == nil) != tc.ok {
				t.Fatalf("SetTime(%d,%d) error = %v, ok=%v", tc.hour, tc.minute, err, tc.ok)
			}
			if tc.ok {
				if got.String() != tc.want || got.Name() != "settime" {
					t.Fatalf("SetTime = %q (%s), want %q", got.String(), got.Name(), tc.want)
				}
			} else if !errors.Is(err, ErrInvalidArgument) {
				t.Fatalf("error = %v, want ErrInvalidArgument", err)
			}
		})
	}
}

func TestSetWeatherValidation(t *testing.T) {
	cases := []struct {
		name string
		id   int
		want string
		ok   bool
	}{
		{"zero", 0, "setweather 0", true},
		{"max", 99, "setweather 99", true},
		{"negative", -1, "", false},
		{"too large", 100, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := SetWeather(tc.id)
			if (err == nil) != tc.ok {
				t.Fatalf("SetWeather(%d) error = %v, ok=%v", tc.id, err, tc.ok)
			}
			if tc.ok {
				if got.String() != tc.want || got.Name() != "setweather" {
					t.Fatalf("SetWeather = %q (%s), want %q", got.String(), got.Name(), tc.want)
				}
			} else if !errors.Is(err, ErrInvalidArgument) {
				t.Fatalf("error = %v, want ErrInvalidArgument", err)
			}
		})
	}
}

func TestSessionCommands(t *testing.T) {
	ctors := []struct {
		action string
		fn     func(int) (Command, error)
	}{
		{"kick", Kick},
		{"ban", Ban},
		{"whois", Whois},
	}
	for _, ctor := range ctors {
		t.Run(ctor.action, func(t *testing.T) {
			cases := []struct {
				name string
				id   int
				want string
				ok   bool
			}{
				{"zero", 0, ctor.action + " 0", true},
				{"max", 255, ctor.action + " 255", true},
				{"negative", -1, "", false},
				{"too large", 256, "", false},
			}
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					got, err := ctor.fn(tc.id)
					if (err == nil) != tc.ok {
						t.Fatalf("%s(%d) error = %v, ok=%v", ctor.action, tc.id, err, tc.ok)
					}
					if tc.ok {
						if got.String() != tc.want || got.Name() != ctor.action {
							t.Fatalf("%s = %q (%s), want %q", ctor.action, got.String(), got.Name(), tc.want)
						}
					} else if !errors.Is(err, ErrInvalidArgument) {
						t.Fatalf("error = %v, want ErrInvalidArgument", err)
					}
				})
			}
		})
	}
}

func TestSayValidation(t *testing.T) {
	const marker = "marker"
	cases := []struct {
		name string
		text string
		want string
		ok   bool
	}{
		{"plain", "hello", "say hello", true},
		{"trimmed", "  hello world  ", "say hello world", true},
		{"max length", strings.Repeat("x", MaxSayLen), "say " + strings.Repeat("x", MaxSayLen), true},
		{"unicode", "grüße 🚗", "say grüße 🚗", true},
		{"over long", strings.Repeat("x", MaxSayLen+1), "", false},
		{"empty", "", "", false},
		{"spaces only", "   ", "", false},
		{"newline", marker + "\n", "", false},
		{"carriage return", marker + "\r", "", false},
		{"tab", marker + "\t", "", false},
		{"nul", marker + "\x00", "", false},
		{"escape", marker + "\x1b", "", false},
		{"semicolon", marker + ";whoami", "", false},
		{"pipe", marker + "|whoami", "", false},
		{"leading slash", "/" + marker, "", false},
		{"rtl override", marker + "\u202e", "", false},
		{"line separator", marker + "\u2028", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Say(tc.text)
			if (err == nil) != tc.ok {
				t.Fatalf("Say error = %v, ok=%v", err, tc.ok)
			}
			if tc.ok {
				if got.String() != tc.want || got.Name() != "say" {
					t.Fatalf("Say = %q (%s), want %q", got.String(), got.Name(), tc.want)
				}
				return
			}
			if !errors.Is(err, ErrInvalidArgument) {
				t.Fatalf("error = %v, want ErrInvalidArgument", err)
			}
			if strings.Contains(err.Error(), marker) {
				t.Fatalf("error echoes the text: %v", err)
			}
		})
	}
}

func TestActions(t *testing.T) {
	if len(Actions) != 6 {
		t.Fatalf("Actions = %v", Actions)
	}
	for _, a := range Actions {
		if a == "" || strings.HasPrefix(a, "/") {
			t.Fatalf("bad action %q", a)
		}
	}
}

func FuzzSay(f *testing.F) {
	f.Add("hello")
	f.Add("  spaced  ")
	f.Add("grüße 🚗")
	f.Add("a\nb")
	f.Add("a;b")
	f.Add("/kick 1")
	f.Fuzz(func(t *testing.T, text string) {
		cmd, err := Say(text)
		if err != nil {
			return
		}
		trimmed := strings.Trim(text, " ")
		if want := "say " + trimmed; cmd.String() != want {
			t.Fatalf("String() = %q, want %q", cmd.String(), want)
		}
		for _, r := range cmd.String() {
			if r < 0x20 || r == 0x7f || r == ';' || r == '|' || r == '\n' {
				t.Fatalf("String() contains forbidden rune %U", r)
			}
		}
	})
}
