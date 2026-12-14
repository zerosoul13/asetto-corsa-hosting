package extracfg

import (
	"bytes"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fixture(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "extra_cfg.yml"))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func mustParse(t *testing.T, data []byte) *File {
	t.Helper()
	f, err := Parse(data)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return f
}

// changedLines returns the 1-based line numbers whose text differs, assuming
// equal line counts.
func diffLines(t *testing.T, before, after []byte) []int {
	t.Helper()
	a := strings.Split(string(before), "\n")
	b := strings.Split(string(after), "\n")
	if len(a) != len(b) {
		t.Fatalf("line count changed: %d -> %d", len(a), len(b))
	}
	var out []int
	for i := range a {
		if a[i] != b[i] {
			out = append(out, i+1)
		}
	}
	return out
}

func TestRealFixtureRoundTripsByteIdentical(t *testing.T) {
	data := fixture(t)
	f := mustParse(t, data)
	if !bytes.Equal(f.Bytes(), data) {
		t.Fatal("round trip changed bytes")
	}
}

func TestSetScalarChangesOnlyThatLine(t *testing.T) {
	cases := []struct {
		path string
		val  Value
		want string
	}{
		{"RconPort", Int(9612), "RconPort: 9612"},
		{"EnableAi", Bool(true), "EnableAi: true"},
		{"AiParams.MaxPlayerCount", Int(20), "  MaxPlayerCount: 20"},
		{"AiParams.TwoWayTraffic", Bool(true), "  TwoWayTraffic: true"},
		{"AiParams.NamePrefix", String("Bot car"), "  NamePrefix: Bot car"},
		{"ServerDescription", String("it's: fun"), "ServerDescription: 'it''s: fun'"},
	}
	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			data := fixture(t)
			f := mustParse(t, data)
			if err := f.Set(tc.path, tc.val); err != nil {
				t.Fatal(err)
			}
			out := f.Bytes()
			lines := diffLines(t, data, out)
			if len(lines) != 1 {
				t.Fatalf("changed lines %v, want exactly one", lines)
			}
			got := strings.Split(string(out), "\n")[lines[0]-1]
			if strings.TrimSuffix(got, "\r") != tc.want && !strings.HasPrefix(strings.TrimSuffix(got, "\r"), tc.want) {
				t.Fatalf("line = %q, want %q", got, tc.want)
			}
			if !strings.HasSuffix(got, "\r") {
				t.Fatalf("CRLF lost on %q", got)
			}
			back, err := f.Get(tc.path)
			if err != nil || back != tc.val {
				t.Fatalf("Get = %v, %v; want %v", back, err, tc.val)
			}
		})
	}
}

func TestGetRealValues(t *testing.T) {
	f := mustParse(t, fixture(t))
	if v, err := f.Get("RconPort"); err != nil || v != Int(0) {
		t.Fatalf("RconPort = %v, %v", v, err)
	}
	if v, err := f.Get("EnableAi"); err != nil || v != Bool(false) {
		t.Fatalf("EnableAi = %v, %v", v, err)
	}
	if v, err := f.Get("IgnoreConfigurationErrors.MissingCarChecksums"); err != nil || v != Bool(true) {
		t.Fatalf("trailing comment value = %v, %v", v, err)
	}
	if v, err := f.Get("ServerDescription"); err != nil || v != String("") {
		t.Fatalf("ServerDescription = %v, %v", v, err)
	}
	if _, err := f.Get("NoSuchKey"); err == nil {
		t.Fatal("missing key must error")
	}
	if _, err := f.Get("AiParams"); err == nil {
		t.Fatal("a mapping is not a scalar")
	}
}

func TestSetKeepsTrailingComment(t *testing.T) {
	data := fixture(t)
	f := mustParse(t, data)
	if err := f.Set("IgnoreConfigurationErrors.MissingCarChecksums", Bool(false)); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(f.Bytes(), []byte("  MissingCarChecksums: false # i updated this value\r\n")) {
		t.Fatal("trailing comment dropped")
	}
}

func TestEnablePluginsFlowList(t *testing.T) {
	data := fixture(t)
	f := mustParse(t, data)
	if got, err := f.GetList("EnablePlugins"); err != nil || len(got) != 0 {
		t.Fatalf("initial = %v, %v", got, err)
	}
	if err := f.SetList("EnablePlugins", []string{"RubberbandPlugin"}); err != nil {
		t.Fatal(err)
	}
	if l := diffLines(t, data, f.Bytes()); len(l) != 1 {
		t.Fatalf("changed lines %v", l)
	}
	if !bytes.Contains(f.Bytes(), []byte("EnablePlugins: [RubberbandPlugin]\r\n")) {
		t.Fatal("flow list not written")
	}
	if err := f.SetList("EnablePlugins", []string{"RubberbandPlugin", "LiveWeatherPlugin"}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(f.Bytes(), []byte("EnablePlugins: [RubberbandPlugin, LiveWeatherPlugin]\r\n")) {
		t.Fatal("two-item list not written")
	}
	got, err := f.GetList("EnablePlugins")
	if err != nil || len(got) != 2 || got[1] != "LiveWeatherPlugin" {
		t.Fatalf("GetList = %v, %v", got, err)
	}
	if err := f.SetList("EnablePlugins", nil); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(f.Bytes(), data) {
		t.Fatal("emptying the list must restore the original bytes")
	}
}

func TestCRLFAndBOMPreserved(t *testing.T) {
	src := "\xef\xbb\xbf# c\r\nRconPort: 0 # keep\r\nEnableAi: false\r\n"
	f := mustParse(t, []byte(src))
	if err := f.Set("RconPort", Int(9612)); err != nil {
		t.Fatal(err)
	}
	want := "\xef\xbb\xbf# c\r\nRconPort: 9612 # keep\r\nEnableAi: false\r\n"
	if string(f.Bytes()) != want {
		t.Fatalf("got %q\nwant %q", f.Bytes(), want)
	}
}

func TestMissingKeyAppendedToFirstDocument(t *testing.T) {
	src := "# c\nA: 1\n---\nPlug:\n  X: 1\n"
	f := mustParse(t, []byte(src))
	if err := f.Set("RconPort", Int(5)); err != nil {
		t.Fatal(err)
	}
	if want := "# c\nA: 1\nRconPort: 5\n---\nPlug:\n  X: 1\n"; string(f.Bytes()) != want {
		t.Fatalf("got %q", f.Bytes())
	}
}

func TestMissingKeyAppendedWithoutTrailingNewline(t *testing.T) {
	f := mustParse(t, []byte("A: 1"))
	if err := f.Set("B", Bool(true)); err != nil {
		t.Fatal(err)
	}
	if string(f.Bytes()) != "A: 1\nB: true\n" {
		t.Fatalf("got %q", f.Bytes())
	}
}

func TestMissingNestedKeyAppendedToBlock(t *testing.T) {
	src := "A:\n  X: 1\n  # c\n  Y: 2\n# next\nB: 3\n"
	f := mustParse(t, []byte(src))
	if err := f.Set("A.Z", Int(9)); err != nil {
		t.Fatal(err)
	}
	if want := "A:\n  X: 1\n  # c\n  Y: 2\n  Z: 9\n# next\nB: 3\n"; string(f.Bytes()) != want {
		t.Fatalf("got %q", f.Bytes())
	}
	if err := f.Set("Missing.Z", Int(1)); err == nil {
		t.Fatal("nested set under a missing parent must error")
	}
}

const rubber = "!RubberbandConfiguration\n" +
	"Difficulty: Hard            # Easy, Medium, Hard, Expert, Impossible, Custom\n" +
	"Mode: Nearest\n" +
	"CarPerformanceWeight: 1\n" +
	"AdjustCarPhysics: true\n" +
	"Cars:\n" +
	"- Model: ks_mazda_mx5_cup\n" +
	"  PowerHp: 160\n" +
	"- Model: other\n" +
	"  PowerHp: 200\n"

const twoDocs = "A: 1\n---\n" + rubber + "---\n!OtherConfiguration\nZ: 2\n"

func TestTaggedDocsRoundTripWithBlockSequences(t *testing.T) {
	f := mustParse(t, []byte(twoDocs))
	if string(f.Bytes()) != twoDocs {
		t.Fatal("round trip changed bytes")
	}
	crlf := strings.ReplaceAll(twoDocs, "\n", "\r\n")
	if string(mustParse(t, []byte(crlf)).Bytes()) != crlf {
		t.Fatal("CRLF round trip changed bytes")
	}
}

func TestPluginDocReadAndReplace(t *testing.T) {
	f := mustParse(t, []byte(twoDocs))
	body, err := f.PluginDoc("!OtherConfiguration")
	if err != nil || body != "!OtherConfiguration\nZ: 2\n" {
		t.Fatalf("PluginDoc = %q, %v", body, err)
	}
	if _, err := f.PluginDoc("!Nope"); !errors.Is(err, ErrNotFound) {
		t.Fatal("unexpected plugin")
	}
	if err := f.SetPluginDoc("!OtherConfiguration", "!OtherConfiguration\nZ: 3\nW: 1\n"); err != nil {
		t.Fatal(err)
	}
	want := "A: 1\n---\n" + rubber + "---\n!OtherConfiguration\nZ: 3\nW: 1\n"
	if string(f.Bytes()) != want {
		t.Fatalf("replace got %q", f.Bytes())
	}
}

func TestPluginDocAddedWhenMissing(t *testing.T) {
	data := fixture(t)
	f := mustParse(t, data)
	if err := f.SetPluginDoc("!RubberbandConfiguration", "!RubberbandConfiguration\nDifficulty: Hard\n"); err != nil {
		t.Fatal(err)
	}
	want := string(data) + "---\r\n!RubberbandConfiguration\r\nDifficulty: Hard\r\n"
	if string(f.Bytes()) != want {
		t.Fatal("fixture bytes not preserved around the appended document")
	}
	if got, err := f.Doc("!RubberbandConfiguration").Get("Difficulty"); err != nil || got != String("Hard") {
		t.Fatalf("Get = %v, %v", got, err)
	}
}

func TestPluginDocRejectsBadBodies(t *testing.T) {
	f := mustParse(t, []byte(twoDocs))
	for name, c := range map[string][2]string{
		"key instead of tag": {"!P", "P:\n  K: v\n"},
		"wrong tag":          {"!P", "!Q\nK: v\n"},
		"separator":          {"!P", "!P\nK: v\n---\n!Q\n"},
		"bad name":           {"P", "P\n"},
	} {
		if err := f.SetPluginDoc(c[0], c[1]); err == nil {
			t.Fatalf("%s: expected error", name)
		}
	}
	if string(f.Bytes()) != twoDocs {
		t.Fatal("failed edits changed the file")
	}
}

func TestDocTypedSetKeepsCommentsAndSequences(t *testing.T) {
	f := mustParse(t, []byte(twoDocs))
	d := f.Doc("!RubberbandConfiguration")
	if v, err := d.Get("Difficulty"); err != nil || v != String("Hard") {
		t.Fatalf("Difficulty = %v, %v", v, err)
	}
	if v, err := d.Get("AdjustCarPhysics"); err != nil || v != Bool(true) {
		t.Fatalf("AdjustCarPhysics = %v, %v", v, err)
	}
	if err := d.Set("Difficulty", String("Expert")); err != nil {
		t.Fatal(err)
	}
	if err := d.Set("CarPerformanceWeight", Int(3)); err != nil {
		t.Fatal(err)
	}
	if err := d.Set("Extra", Bool(false)); err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(twoDocs, "Difficulty: Hard            #", "Difficulty: Expert            #", 1)
	want = strings.Replace(want, "CarPerformanceWeight: 1", "CarPerformanceWeight: 3", 1)
	want = strings.Replace(want, "  PowerHp: 200\n", "  PowerHp: 200\nExtra: false\n", 1)
	if string(f.Bytes()) != want {
		t.Fatalf("got\n%s\nwant\n%s", f.Bytes(), want)
	}
	if _, err := d.Get("Cars"); err == nil {
		t.Fatal("a block sequence is not a scalar")
	}
	if err := d.Set("Cars", Int(1)); err == nil {
		t.Fatal("editing a block sequence must error")
	}
	if _, err := f.Doc("!Missing").Get("X"); err == nil {
		t.Fatal("missing document must error")
	}
	if err := f.Doc("!Missing").Set("X", Int(1)); err == nil {
		t.Fatal("missing document must error")
	}
	if _, err := f.Get("Difficulty"); err == nil {
		t.Fatal("document keys must not leak into the first document")
	}
}

func TestDocSetList(t *testing.T) {
	f := mustParse(t, []byte("A: 1\n---\n!P\nTags: []\n"))
	d := f.Doc("!P")
	if err := d.SetList("Tags", []string{"a", "b"}); err != nil {
		t.Fatal(err)
	}
	if string(f.Bytes()) != "A: 1\n---\n!P\nTags: [a, b]\n" {
		t.Fatalf("got %q", f.Bytes())
	}
	if got, err := d.GetList("Tags"); err != nil || len(got) != 2 {
		t.Fatalf("GetList = %v, %v", got, err)
	}
}

func TestRejectsUnsupportedInput(t *testing.T) {
	bad := map[string]string{
		"garbage":          "\x00\x01 not yaml at all",
		"bare text":        "just some words\n",
		"tab indent":       "A:\n\tB: 1\n",
		"anchor":           "A: &x 1\n",
		"alias":            "A: *x\n",
		"block scalar":     "A: |\n  text\n",
		"folded scalar":    "A: >\n  text\n",
		"multiline quote":  "A: 'open\n  close'\n",
		"multiline flow":   "A: [a,\n  b]\n",
		"tag":              "A: !!str 1\n",
		"junk after quote": "A: 'x' y\n",
		"continuation":     "A: 1\n  more text\n",
		"invalid utf8":     "A: \xff\n",
		"bare cr":          "A: 1\rB: 2\n",
		"long line":        "A: " + strings.Repeat("x", maxLineBytes) + "\n",
		"document end":     "A: 1\n...\n",
		"directive marker": "--- x\n",
		"oversized":        strings.Repeat("# c\n", maxFileBytes/4+1),
	}
	for name, src := range bad {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse([]byte(src)); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestEditErrorsLeaveFileUntouched(t *testing.T) {
	src := "A: 1\nL:\n- x\nM:\n  K: 1\nS: [a, b]\nF: {}\n"
	f := mustParse(t, []byte(src))
	steps := []func() error{
		func() error { return f.Set("A", String("line\nbreak")) },
		func() error { return f.Set("M", Int(1)) },
		func() error { return f.Set("L", Int(1)) },
		func() error { return f.Set("S", Int(1)) },
		func() error { return f.Set("F", Int(1)) },
		func() error { return f.Set("A.B.C", Int(1)) },
		func() error { return f.Set("", Int(1)) },
		func() error { return f.Set("Bad Key", Int(1)) },
		func() error { return f.SetList("L", []string{"a"}) },
		func() error { return f.SetList("A", []string{"a"}) },
		func() error { return f.SetList("S", []string{"a,b\n"}) },
		func() error { return f.Set("A", Value{}) },
	}
	for i, step := range steps {
		if err := step(); err == nil {
			t.Fatalf("step %d: expected error", i)
		}
		if string(f.Bytes()) != src {
			t.Fatalf("step %d changed the file: %q", i, f.Bytes())
		}
	}
}

func TestDuplicateKeyIsAmbiguous(t *testing.T) {
	f := mustParse(t, []byte("A: 1\nA: 2\n"))
	if err := f.Set("A", Int(3)); err == nil {
		t.Fatal("duplicate key must error")
	}
}

func TestVersionChangesExactlyWithBytes(t *testing.T) {
	f := mustParse(t, fixture(t))
	v0 := f.Version()
	if len(v0) != 64 {
		t.Fatalf("version %q", v0)
	}
	if mustParse(t, fixture(t)).Version() != v0 {
		t.Fatal("same bytes must give the same version")
	}
	if err := f.Set("RconPort", Int(9612)); err != nil {
		t.Fatal(err)
	}
	v1 := f.Version()
	if v1 == v0 {
		t.Fatal("version must change")
	}
	if err := f.Set("RconPort", Int(0)); err != nil {
		t.Fatal(err)
	}
	if f.Version() != v0 {
		t.Fatal("restoring the bytes must restore the version")
	}
}

func TestSummary(t *testing.T) {
	f := mustParse(t, fixture(t))
	s, err := f.Summary()
	if err != nil || s.EnableAi || s.RconPort != 0 || len(s.EnablePlugins) != 0 {
		t.Fatalf("summary = %+v, %v", s, err)
	}
	_ = f.Set("RconPort", Int(9612))
	_ = f.Set("EnableAi", Bool(true))
	_ = f.SetList("EnablePlugins", []string{"RubberbandPlugin"})
	s, err = f.Summary()
	if err != nil || !s.EnableAi || s.RconPort != 9612 || len(s.EnablePlugins) != 1 {
		t.Fatalf("summary = %+v, %v", s, err)
	}
	empty := mustParse(t, []byte("# nothing\n"))
	if s, err := empty.Summary(); err != nil || s.EnableAi || s.RconPort != 0 {
		t.Fatalf("missing keys must give defaults: %+v, %v", s, err)
	}
	wrong := mustParse(t, []byte("RconPort: abc\n"))
	if _, err := wrong.Summary(); err == nil {
		t.Fatal("wrong type must error")
	}
}

func TestLoadAndWrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "extra_cfg.yml")
	if err := os.WriteFile(path, fixture(t), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	f0 := f.Version()
	if err := f.Set("RconPort", Int(9612)); err != nil {
		t.Fatal(err)
	}
	if err := f.Write(path, f0); err != nil {
		t.Fatal(err)
	}
	disk, _ := os.ReadFile(path)
	if !bytes.Equal(disk, f.Bytes()) {
		t.Fatal("disk differs from memory")
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v", info.Mode())
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("temp files left behind: %v", entries)
	}
}

func TestLoadRejectsOversizedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "big.yml")
	if err := os.WriteFile(path, bytes.Repeat([]byte("# c\n"), maxFileBytes/4+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("expected an error")
	}
	if _, err := Load(filepath.Join(t.TempDir(), "missing.yml")); err == nil {
		t.Fatal("expected an error for a missing file")
	}
}

func FuzzParse(f *testing.F) {
	f.Add(fixture2())
	f.Add([]byte("A: 1\n---\nP:\n  X: 'y'\n"))
	f.Add([]byte("\xef\xbb\xbfA: [x, y] # c\r\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		file, err := Parse(data)
		if err != nil {
			return
		}
		if !bytes.Equal(file.Bytes(), data) {
			t.Fatal("accepted input must round-trip byte-identical")
		}
		before := file.Version()
		if err := file.Set("RconPort", Int(7)); err != nil {
			if file.Version() != before {
				t.Fatal("failed edit changed the file")
			}
			return
		}
		if v, err := file.Get("RconPort"); err != nil || v != Int(7) {
			t.Fatalf("edit not readable: %v %v", v, err)
		}
	})
}

func fixture2() []byte {
	data, _ := os.ReadFile(filepath.Join("testdata", "extra_cfg.yml"))
	return data
}

func TestLeadingSeparatorStartsDocumentOne(t *testing.T) {
	src := "# header\n\n---\nRconPort: 0\nEnableAi: true\n"
	f := mustParse(t, []byte(src))
	if v, err := f.Get("RconPort"); err != nil || v != Int(0) {
		t.Fatalf("RconPort = %v, %v", v, err)
	}
	if s, err := f.Summary(); err != nil || !s.EnableAi {
		t.Fatalf("summary = %+v, %v", s, err)
	}
	if err := f.Set("RconPort", Int(5)); err != nil {
		t.Fatal(err)
	}
	if err := f.Set("New", Bool(true)); err != nil {
		t.Fatal(err)
	}
	if want := "# header\n\n---\nRconPort: 5\nEnableAi: true\nNew: true\n"; string(f.Bytes()) != want {
		t.Fatalf("got %q", f.Bytes())
	}
	// A plugin document after it is still found.
	if err := f.SetPluginDoc("!P", "!P\nK: 1\n"); err != nil {
		t.Fatal(err)
	}
	if v, err := f.Doc("!P").Get("K"); err != nil || v != Int(1) {
		t.Fatalf("K = %v, %v", v, err)
	}
	if v, err := f.Get("New"); err != nil || v != Bool(true) {
		t.Fatalf("New = %v, %v", v, err)
	}
}

func TestNestedSetUnderParentWithValueIsRefused(t *testing.T) {
	for _, src := range []string{"A: {}\nB: 1\n", "A: 5\n", "A: []\n", "A: text\n"} {
		f := mustParse(t, []byte(src))
		if err := f.Set("A.X", Int(1)); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("%q: err = %v", src, err)
		}
		if string(f.Bytes()) != src {
			t.Fatalf("%q changed", src)
		}
	}
	// An empty parent is fine.
	f := mustParse(t, []byte("A:\nB: 1\n"))
	if err := f.Set("A.X", Int(1)); err != nil || string(f.Bytes()) != "A:\n  X: 1\nB: 1\n" {
		t.Fatalf("empty parent: %v %q", err, f.Bytes())
	}
}

func TestParseRejectsChildrenUnderValuedKey(t *testing.T) {
	for _, src := range []string{"A: {}\n  X: 1\n", "A: 5\n  X: 1\n"} {
		if _, err := Parse([]byte(src)); err == nil {
			t.Fatalf("%q: expected error", src)
		}
	}
}

func TestFloatAndNull(t *testing.T) {
	data := fixture(t)
	f := mustParse(t, data)
	if v, err := f.Get("AiParams.MaxSpeedVariationPercent"); err != nil || v != Float(0.15) {
		t.Fatalf("float = %v, %v", v, err)
	}
	if v, err := f.Get("AiParams.HourlyTrafficDensity"); err != nil || v != Null() {
		t.Fatalf("null = %v, %v", v, err)
	}
	if err := f.Set("AiParams.MaxSpeedVariationPercent", Float(0.25)); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(f.Bytes(), []byte("  MaxSpeedVariationPercent: 0.25\r\n")) {
		t.Fatal("float not written plain")
	}
	if err := f.Set("AiParams.MaxSpeedVariationPercent", Float(0.15)); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(f.Bytes(), data) {
		t.Fatal("restoring the float must restore the bytes")
	}
	if err := f.Set("AiParams.HourlyTrafficDensity", Null()); err != nil {
		t.Fatal(err)
	}
	if err := f.Set("AiParams.HourlyTrafficDensity", Null()); err != nil {
		t.Fatal(err)
	}
	g := mustParse(t, []byte("A: 1\n"))
	if err := g.Set("A", Float(2)); err != nil || string(g.Bytes()) != "A: 2.0\n" {
		t.Fatalf("float 2: %v %q", err, g.Bytes())
	}
	for _, bad := range []float64{math.NaN(), math.Inf(1)} {
		if err := g.Set("A", Float(bad)); err == nil {
			t.Fatal("NaN/Inf must error")
		}
	}
}

func TestSetStringThatLooksLikeANumberIsRefused(t *testing.T) {
	f := mustParse(t, []byte("A: 1\n"))
	for _, s := range []string{"0.15", "42", "true", "False", "null", "~", "-3"} {
		if err := f.Set("A", String(s)); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("%q: err = %v", s, err)
		}
	}
	if string(f.Bytes()) != "A: 1\n" {
		t.Fatal("file changed")
	}
	// Lists hold strings, so they quote.
	if err := f.SetList("L", []string{"1.5"}); err != nil || string(f.Bytes()) != "A: 1\nL: ['1.5']\n" {
		t.Fatalf("list: %v %q", err, f.Bytes())
	}
}

func TestBoolsAreCaseInsensitive(t *testing.T) {
	f := mustParse(t, []byte("A: True\nB: FALSE\n"))
	if v, _ := f.Get("A"); v != Bool(true) {
		t.Fatalf("A = %v", v)
	}
	if v, _ := f.Get("B"); v != Bool(false) {
		t.Fatalf("B = %v", v)
	}
}

func TestDuplicateTagIsAmbiguous(t *testing.T) {
	src := "A: 1\n---\n!P\nK: 1\n---\n!P\nK: 2\n"
	f := mustParse(t, []byte(src))
	if _, err := f.PluginDoc("!P"); !errors.Is(err, ErrAmbiguous) {
		t.Fatalf("PluginDoc err = %v", err)
	}
	if err := f.SetPluginDoc("!P", "!P\nK: 3\n"); !errors.Is(err, ErrAmbiguous) {
		t.Fatalf("SetPluginDoc err = %v", err)
	}
	if err := f.Doc("!P").Set("K", Int(9)); !errors.Is(err, ErrAmbiguous) {
		t.Fatalf("Doc.Set err = %v", err)
	}
	if string(f.Bytes()) != src {
		t.Fatal("file changed")
	}
}

func TestWriteRefusesStaleVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "extra_cfg.yml")
	if err := os.WriteFile(path, []byte("A: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	base := f.Version()
	if err := os.WriteFile(path, []byte("A: 2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.Set("A", Int(3)); err != nil {
		t.Fatal(err)
	}
	if err := f.Write(path, base); !errors.Is(err, ErrStale) {
		t.Fatalf("err = %v, want ErrStale", err)
	}
	if disk, _ := os.ReadFile(path); string(disk) != "A: 2\n" {
		t.Fatalf("stale write touched the file: %q", disk)
	}
	if err := f.Write(path, mustParse(t, []byte("A: 2\n")).Version()); err != nil {
		t.Fatal(err)
	}
	// Missing file: stale unless the caller expects none.
	gone := filepath.Join(t.TempDir(), "new.yml")
	if err := f.Write(gone, base); !errors.Is(err, ErrStale) {
		t.Fatalf("missing err = %v", err)
	}
	if err := f.Write(gone, ""); err != nil {
		t.Fatal(err)
	}
}
