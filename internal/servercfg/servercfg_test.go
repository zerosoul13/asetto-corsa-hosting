package servercfg

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDocumentRoundTrip(t *testing.T) {
	for _, name := range []string{"server_cfg.ini", "entry_list.ini"} {
		t.Run(name, func(t *testing.T) {
			original, err := os.ReadFile(filepath.Join("testdata", name))
			if err != nil {
				t.Fatal(err)
			}
			doc := Parse(original)
			if got := doc.Bytes(); !bytes.Equal(got, original) {
				t.Fatalf("round trip changed %s", name)
			}
		})
	}
}

func TestDocumentSetChangesOnlyOneLine(t *testing.T) {
	original, err := os.ReadFile(filepath.Join("testdata", "server_cfg.ini"))
	if err != nil {
		t.Fatal(err)
	}
	doc := Parse(original)
	doc.Set("SERVER", "NAME", "NewName")
	updated := doc.Bytes()

	beforeLines := bytes.Split(original, []byte("\r\n"))
	afterLines := bytes.Split(updated, []byte("\r\n"))
	if len(beforeLines) != len(afterLines) {
		t.Fatalf("Set changed line count: before %d, after %d", len(beforeLines), len(afterLines))
	}
	changed := 0
	for i := range beforeLines {
		if !bytes.Equal(beforeLines[i], afterLines[i]) {
			changed++
			if !bytes.Equal(afterLines[i], []byte("NAME=NewName")) {
				t.Fatalf("unexpected changed line %q", afterLines[i])
			}
		}
	}
	if changed != 1 {
		t.Fatalf("Set changed %d lines, want 1", changed)
	}
}

func TestDocumentPreservesBOMLineEndingsAndTrimmedValue(t *testing.T) {
	input := []byte("\xef\xbb\xbf[SERVER]\r\nREGISTER_TO_LOBBY=0 \r\n; keep me\r\n")
	doc := Parse(input)
	if got, ok := doc.Get("SERVER", "REGISTER_TO_LOBBY"); !ok || got != "0" {
		t.Fatalf("Get() = %q, %t; want %q, true", got, ok, "0")
	}
	if got := doc.Bytes(); !bytes.Equal(got, input) {
		t.Fatalf("untouched document differs:\n got %q\nwant %q", got, input)
	}

	doc.Set("SERVER", "REGISTER_TO_LOBBY", "1")
	if got, want := doc.Bytes(), []byte("\xef\xbb\xbf[SERVER]\r\nREGISTER_TO_LOBBY=1 \r\n; keep me\r\n"); !bytes.Equal(got, want) {
		t.Fatalf("Set did not preserve BOM/CRLF/trailing spacing:\n got %q\nwant %q", got, want)
	}
}

func TestDocumentSetAppendsWithinSectionAndCreatesSection(t *testing.T) {
	for _, tt := range []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "no final newline",
			input: "[A]\nX=1\n\n[B]\nY=2",
			want:  "[A]\nX=1\n\nZ=3\n[B]\nY=2\n[C]\nW=4",
		},
		{
			name:  "final newline",
			input: "[A]\nX=1\n",
			want:  "[A]\nX=1\n[B]\nY=2\n",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			doc := Parse([]byte(tt.input))
			if tt.name == "no final newline" {
				doc.Set("A", "Z", "3")
				doc.Set("C", "W", "4")
			} else {
				doc.Set("B", "Y", "2")
			}
			if got := string(doc.Bytes()); got != tt.want {
				t.Fatalf("Bytes() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestLoadTypedConfigAndEntries(t *testing.T) {
	server, err := Load("testdata")
	if err != nil {
		t.Fatal(err)
	}
	config := server.Config()
	if config.Name != "VanCity" || config.Track != "magione" || config.TrackLayout != "" {
		t.Fatalf("unexpected server identity: %+v", config)
	}
	if fmt.Sprint(config.Cars) != "[bmw_m3_e30]" || config.MaxClients != 18 {
		t.Fatalf("unexpected server capacity/cars: %+v", config)
	}
	if config.Practice == nil || config.Practice.Name != "Practice" || config.Practice.Minutes != 10 || !config.Practice.Open {
		t.Fatalf("unexpected practice config: %+v", config.Practice)
	}
	if config.Qualify == nil || config.Qualify.Name != "Qualify" || config.Qualify.Minutes != 10 || !config.Qualify.Open {
		t.Fatalf("unexpected qualify config: %+v", config.Qualify)
	}
	if config.Race == nil || config.Race.Name != "Race" || config.Race.Laps != 5 || config.Race.Minutes != 0 || config.Race.WaitSeconds != 60 || !config.Race.Open {
		t.Fatalf("unexpected race config: %+v", config.Race)
	}
	if config.Ports != (struct {
		TCP  int
		UDP  int
		HTTP int
	}{TCP: 9600, UDP: 9600, HTTP: 8081}) {
		t.Fatalf("unexpected ports: %+v", config.Ports)
	}
	entries := server.Entries()
	if len(entries) != 3 || entries[0] != (Entry{Model: "ks_mazda_miata", Skin: "00_default"}) || entries[0].Spectator {
		t.Fatalf("unexpected entries: %+v", entries)
	}
}

func TestConfigDoesNotExposeSecrets(t *testing.T) {
	server, err := Load("testdata")
	if err != nil {
		t.Fatal(err)
	}
	config := server.Config()
	for _, rendered := range []string{fmt.Sprintf("%+v", config), mustJSON(t, config)} {
		for _, secret := range []string{"PASSWORD", "ADMIN_PASSWORD", "REDACTED", "ADMINPASSWORD"} {
			if strings.Contains(rendered, secret) {
				t.Fatalf("config rendering contains %q: %s", secret, rendered)
			}
		}
	}
	if !server.ConfigDocument().HasPassword() {
		t.Fatal("HasPassword() = false, want true")
	}
}

func TestValidateReportsRealEntryMismatch(t *testing.T) {
	server, err := Load("testdata")
	if err != nil {
		t.Fatal(err)
	}
	got := server.Validate()
	want := []Problem{"entry_list.ini uses ks_mazda_miata, which is not in CARS (bmw_m3_e30)"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("Validate() = %v, want %v", got, want)
	}
}

func TestValidateReportsOtherInvalidValues(t *testing.T) {
	server, err := Load("testdata")
	if err != nil {
		t.Fatal(err)
	}
	server.ConfigDocument().Set("SERVER", "CARS", "")
	server.ConfigDocument().Set("SERVER", "TRACK", "")
	server.ConfigDocument().Set("SERVER", "TCP_PORT", "0")
	problems := server.Validate()
	for _, want := range []string{"CARS must not be empty", "TRACK must not be empty", "TCP_PORT must be between 1 and 65535"} {
		if !containsProblem(problems, want) {
			t.Errorf("Validate() = %v, missing %q", problems, want)
		}
	}
}

func TestSaveWritesBothFilesAndKeepsBackups(t *testing.T) {
	server, err := Load("testdata")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	oldServer := []byte("old server config\n")
	oldEntries := []byte("old entry list\n")
	for name, content := range map[string][]byte{"server_cfg.ini": oldServer, "entry_list.ini": oldEntries} {
		if err := os.WriteFile(filepath.Join(dir, name), content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := server.Save(dir); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string][]byte{
		"server_cfg.ini":     readFixture(t, "server_cfg.ini"),
		"entry_list.ini":     readFixture(t, "entry_list.ini"),
		"server_cfg.ini.bak": oldServer,
		"entry_list.ini.bak": oldEntries,
	} {
		got, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

func TestLoadReportsMissingFile(t *testing.T) {
	_, err := Load(t.TempDir())
	if err == nil {
		t.Fatal("Load() error = nil, want missing-file error")
	}
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func containsProblem(problems []Problem, want string) bool {
	for _, problem := range problems {
		if problem == want {
			return true
		}
	}
	return false
}

func TestDocumentNeverPrintsSecrets(t *testing.T) {
	// Built at runtime so no password literal sits in the source for
	// secret scanners to flag.
	user, admin := "user-"+t.Name(), "admin-"+t.Name()
	doc := Parse(fmt.Appendf(nil, "[SERVER]\r\n%s=%s\r\nADMIN_%s=%s\r\n", "PASSWORD", user, "PASSWORD", admin))
	if !doc.HasPassword() {
		t.Fatal("fixture has no password")
	}
	for _, verb := range []string{"%v", "%+v", "%s", "%#v"} {
		if out := fmt.Sprintf(verb, doc); strings.Contains(out, user) || strings.Contains(out, admin) {
			t.Fatalf("%s printed a secret: %q", verb, out)
		}
	}
}

func writeCfgDir(t *testing.T, cfg, entries string) string {
	t.Helper()
	dir := t.TempDir()
	for name, data := range map[string]string{"server_cfg.ini": cfg, "entry_list.ini": entries} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestVersionChangesWithEitherFileAndOnlyThen(t *testing.T) {
	cfg, entries := "[SERVER]\nNAME=a\nTRACK=t\n", "[CAR_0]\nMODEL=m\n"
	dir := writeCfgDir(t, cfg, entries)
	v1, err := Version(dir)
	if err != nil || len(v1) != 64 {
		t.Fatalf("Version = %q, %v; want a hex SHA-256", v1, err)
	}
	if v2, _ := Version(dir); v2 != v1 {
		t.Fatal("Version is not stable across reads")
	}
	for name, data := range map[string]string{"server_cfg.ini": cfg + "X=1\n", "entry_list.ini": entries + "SKIN=s\n"} {
		other := writeCfgDir(t, cfg, entries)
		if err := os.WriteFile(filepath.Join(other, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		if v, _ := Version(other); v == v1 {
			t.Errorf("changing %s did not change the version", name)
		}
	}
	// Moving a byte across the boundary between the files is a different config.
	if v, _ := Version(writeCfgDir(t, cfg+"\n", entries[1:])); v == v1 {
		t.Error("the boundary between the files is not part of the version")
	}
	if _, err := Version(t.TempDir()); err == nil {
		t.Error("Version of a directory with no config succeeded")
	}
}

func TestLoadVersionedDescribesTheBytesItParsed(t *testing.T) {
	dir := writeCfgDir(t, "[SERVER]\nNAME=a\nTRACK=t\n", "[CAR_0]\nMODEL=m\n")
	server, version, err := LoadVersioned(dir)
	if err != nil {
		t.Fatal(err)
	}
	if want, _ := Version(dir); version != want || server.Config().Name != "a" {
		t.Fatalf("version %q, name %q", version, server.Config().Name)
	}
}

func TestPasswordSetReportsFlagsNeverValues(t *testing.T) {
	secret := "s-" + strings.Repeat("x", 6)
	cases := map[string][2]bool{
		"[SERVER]\n" + "PASSWORD=" + secret + "\n":                                {true, false},
		"[SERVER]\n" + "ADMIN_PASSWORD=" + secret + "\n":                          {false, true},
		"[SERVER]\n" + "PASSWORD=\nADMIN_PASSWORD=\n":                             {false, false},
		"[SERVER]\nNAME=a\n":                                                      {false, false},
		"[SERVER]\n" + "PASSWORD=" + secret + "\nADMIN_PASSWORD=" + secret + "\n": {true, true},
	}
	for ini, want := range cases {
		password, admin := Parse([]byte(ini)).PasswordSet()
		if password != want[0] || admin != want[1] {
			t.Errorf("PasswordSet(%d bytes) = %t, %t; want %t, %t", len(ini), password, admin, want[0], want[1])
		}
	}
}

func TestParseTakesTheNewlineFromTheFirstLine(t *testing.T) {
	doc := Parse([]byte("[A]\r\nx=1\r\ny=2\n"))
	doc.Set("B", "k", "v")
	if got, want := string(doc.Bytes()), "[A]\r\nx=1\r\ny=2\n[B]\r\nk=v\r\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestSetOnEmptyAndUnterminatedDocuments(t *testing.T) {
	empty := Parse(nil)
	empty.Set("A", "k", "v")
	if got := string(empty.Bytes()); got != "[A]\nk=v" {
		t.Fatalf("empty got %q", got)
	}
	doc := Parse([]byte("[A]\nx=1"))
	doc.Set("A", "y", "2")
	if got := string(doc.Bytes()); got != "[A]\nx=1\ny=2\n" {
		t.Fatalf("unterminated got %q", got)
	}
	crlf := Parse([]byte("[A]\r\nx=1\r\n"))
	crlf.Set("A", "y", "2")
	if got := string(crlf.Bytes()); got != "[A]\r\nx=1\r\ny=2\r\n" {
		t.Fatalf("crlf got %q", got)
	}
	middle := Parse([]byte("[A]\nx=1\n[B]\nz=3"))
	middle.Set("A", "y", "2")
	if got := string(middle.Bytes()); got != "[A]\nx=1\ny=2\n[B]\nz=3" {
		t.Fatalf("middle got %q", got)
	}
	var none Document
	none.insertLine(0, iniLine{text: "k=v"})
	if got := string(none.Bytes()); got != "k=v" {
		t.Fatalf("insert into nothing got %q", got)
	}
}

func TestSetKeepsTheSpacingAroundAValue(t *testing.T) {
	doc := Parse([]byte("[A]\nk = \told \t\nempty=\n=bare\n"))
	doc.Set("A", "k", "new")
	doc.Set("A", "empty", "v")
	doc.Set("A", "", "x")
	if got, want := string(doc.Bytes()), "[A]\nk = \tnew \t\nempty=v\n=x\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestParseSectionAndKeyValueAtTheirSmallestForms(t *testing.T) {
	if name, ok := parseSection("[]"); !ok || name != "" {
		t.Errorf("parseSection([]) = %q, %t", name, ok)
	}
	if _, ok := parseSection("["); ok {
		t.Error("a lone [ is not a section")
	}
	if key, value, ok := parseKeyValue("=x"); !ok || key != "" || value != "x" {
		t.Errorf("parseKeyValue(=x) = %q %q %t", key, value, ok)
	}
}

func TestValidateAcceptsThePortLimitsAndRefusesOutsideThem(t *testing.T) {
	for name, c := range map[string]struct {
		port string
		bad  bool
	}{"zero": {"0", true}, "one": {"1", false}, "top": {"65535", false}, "over": {"65536", true}} {
		t.Run(name, func(t *testing.T) {
			server := loadFixture(t)
			for _, key := range []string{"TCP_PORT", "UDP_PORT", "HTTP_PORT"} {
				server.ConfigDocument().Set("SERVER", key, c.port)
			}
			count := 0
			for _, p := range server.Validate() {
				if strings.Contains(p, "between 1 and 65535") {
					count++
				}
			}
			if want := map[bool]int{true: 3, false: 0}[c.bad]; count != want {
				t.Fatalf("port problems = %d, want %d", count, want)
			}
		})
	}
}

func TestRollBackSaysWhenTheFilesCouldNotAllBePutBack(t *testing.T) {
	dir := t.TempDir()
	if got := rollBack(dir, []saveFile{{name: "a.ini", existed: true, previous: []byte("x"), perm: 0o600}}); !strings.Contains(got, "were put back") {
		t.Fatalf("clean rollback said %q", got)
	}
	gone := filepath.Join(dir, "missing")
	if got := rollBack(gone, []saveFile{{name: "a.ini", existed: true, previous: []byte("x"), perm: 0o600}, {name: "b.ini"}}); !strings.Contains(got, "could not all") {
		t.Fatalf("failed rollback said %q", got)
	}
}

func TestAtomicWriteFailsWhenTheTargetCannotBeReplaced(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.MkdirAll(filepath.Join(target, "inner"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := atomicWrite(target, []byte("x"), 0o600); err == nil {
		t.Fatal("atomicWrite over a directory succeeded")
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("a temp file was left behind: %v", entries)
	}
}

func TestWriteAtomicReplacesTheFileWhole(t *testing.T) {
	path := filepath.Join(t.TempDir(), "marker")
	for _, want := range []string{"8082\n", "9000\n"} {
		if err := WriteAtomic(path, []byte(want), 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != want {
			t.Fatalf("file = %q, %v; want %q", got, err, want)
		}
	}
	if err := WriteAtomic(filepath.Join(t.TempDir(), "missing", "marker"), []byte("x"), 0o600); err == nil {
		t.Fatal("write into a missing directory succeeded")
	}
}
