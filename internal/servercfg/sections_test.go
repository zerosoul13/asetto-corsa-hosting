package servercfg

import (
	"errors"
	"testing"
)

const sectionsFile = "\xef\xbb\xbf; top comment\r\n[SERVER]\r\nNAME=x\r\n\r\n[PRACTICE]\r\nNAME=Warm up\r\n; keep me\r\nTIME=10\r\nWAIT_TIME=30\r\n\r\n[QUALIFY]\r\nNAME=Q\r\nTIME=5\r\nIS_OPEN=0\r\n\r\n[RACE]\r\nLAPS=5\r\n\r\n[WEATHER_0]\r\nGRAPHICS=3_clear"

// Taking sections out and putting them back gives the very same bytes, and
// the document in between holds everything else unchanged.
func TestTakeAndPutSectionsRoundTripByteForByte(t *testing.T) {
	for _, c := range []struct {
		name  string
		file  string
		take  []string
		left  string
		taken []TakenSection
	}{
		{
			name: "practice and qualify before race", file: sectionsFile, take: []string{"practice", "QUALIFY"},
			left: "\xef\xbb\xbf; top comment\r\n[SERVER]\r\nNAME=x\r\n\r\n[RACE]\r\nLAPS=5\r\n\r\n[WEATHER_0]\r\nGRAPHICS=3_clear",
			taken: []TakenSection{
				{Name: "PRACTICE", Text: "[PRACTICE]\r\nNAME=Warm up\r\n; keep me\r\nTIME=10\r\nWAIT_TIME=30\r\n\r\n", Before: "RACE"},
				{Name: "QUALIFY", Text: "[QUALIFY]\r\nNAME=Q\r\nTIME=5\r\nIS_OPEN=0\r\n\r\n", Before: "RACE"},
			},
		},
		{
			name: "the last section", file: "[RACE]\nLAPS=5\n\n[PRACTICE]\nTIME=10", take: []string{"PRACTICE"},
			left:  "[RACE]\nLAPS=5\n\n",
			taken: []TakenSection{{Name: "PRACTICE", Text: "[PRACTICE]\nTIME=10"}},
		},
		{
			name: "split by another section", file: "[PRACTICE]\nTIME=1\n[RACE]\nLAPS=2\n[QUALIFY]\nTIME=3\n[W]\nA=1\n", take: []string{"PRACTICE", "QUALIFY"},
			left: "[RACE]\nLAPS=2\n[W]\nA=1\n",
			taken: []TakenSection{
				{Name: "PRACTICE", Text: "[PRACTICE]\nTIME=1\n", Before: "RACE"},
				{Name: "QUALIFY", Text: "[QUALIFY]\nTIME=3\n", Before: "W"},
			},
		},
		{name: "nothing to take", file: "[RACE]\nLAPS=5\n", take: []string{"PRACTICE"}, left: "[RACE]\nLAPS=5\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			doc := Parse([]byte(c.file))
			taken := doc.TakeSections(c.take...)
			if got := string(doc.Bytes()); got != c.left {
				t.Fatalf("left %q, want %q", got, c.left)
			}
			if len(taken) != len(c.taken) {
				t.Fatalf("taken %+v, want %+v", taken, c.taken)
			}
			for i := range taken {
				if taken[i] != c.taken[i] {
					t.Fatalf("taken[%d] = %+v, want %+v", i, taken[i], c.taken[i])
				}
			}
			if err := doc.PutSections(taken); err != nil {
				t.Fatal(err)
			}
			if got := string(doc.Bytes()); got != c.file {
				t.Fatalf("put back %q, want %q", got, c.file)
			}
		})
	}
}

// Put into a document that changed meanwhile, sections still land whole: before
// their anchor when it is there, else at the end, and always on their own lines.
func TestPutSectionsIntoAChangedDocument(t *testing.T) {
	for _, c := range []struct {
		name, file string
		put        TakenSection
		want       string
	}{
		{"anchor gone", "[RACE]\nLAPS=5", TakenSection{Name: "PRACTICE", Text: "[PRACTICE]\nTIME=1\n", Before: "WEATHER_0"}, "[RACE]\nLAPS=5\n[PRACTICE]\nTIME=1\n"},
		{"anchor kept, text unterminated", "[RACE]\nLAPS=5\n", TakenSection{Name: "PRACTICE", Text: "[PRACTICE]\nTIME=1", Before: "race"}, "[PRACTICE]\nTIME=1\n[RACE]\nLAPS=5\n"},
		{"empty document", "", TakenSection{Name: "PRACTICE", Text: "[PRACTICE]\nTIME=1\n"}, "[PRACTICE]\nTIME=1\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			doc := Parse([]byte(c.file))
			if err := doc.PutSections([]TakenSection{c.put}); err != nil {
				t.Fatal(err)
			}
			if got := string(doc.Bytes()); got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}

// A taken section that is not exactly one section of its name is refused and
// nothing is put back.
func TestPutSectionsRefusesWhatIsNotOneSection(t *testing.T) {
	for name, s := range map[string]TakenSection{
		"empty":           {Name: "PRACTICE"},
		"no header":       {Name: "PRACTICE", Text: "TIME=1\n"},
		"other name":      {Name: "PRACTICE", Text: "[SERVER]\nPASSWORD=x\n"},
		"two sections":    {Name: "PRACTICE", Text: "[PRACTICE]\nTIME=1\n[SERVER]\nPASSWORD=x\n"},
		"leading comment": {Name: "PRACTICE", Text: "; x\n[PRACTICE]\n"},
	} {
		t.Run(name, func(t *testing.T) {
			doc := Parse([]byte("[RACE]\nLAPS=5\n"))
			ok := TakenSection{Name: "QUALIFY", Text: "[QUALIFY]\nTIME=1\n"}
			if err := doc.PutSections([]TakenSection{ok, s}); !errors.Is(err, ErrBadSection) {
				t.Fatalf("err = %v, want ErrBadSection", err)
			}
			if got := string(doc.Bytes()); got != "[RACE]\nLAPS=5\n" {
				t.Fatalf("document changed: %q", got)
			}
		})
	}
}

func TestHasSection(t *testing.T) {
	doc := Parse([]byte("[RACE]\nLAPS=5\n"))
	if !doc.HasSection("race") || doc.HasSection("PRACTICE") {
		t.Fatal("HasSection is wrong")
	}
}
