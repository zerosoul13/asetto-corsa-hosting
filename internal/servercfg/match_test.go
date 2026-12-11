package servercfg

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func skinOf(model string) string { return model + "_skin" }

func TestSetMatchChangesOnlyTheChosenLines(t *testing.T) {
	server, err := Load("testdata")
	if err != nil {
		t.Fatal(err)
	}
	match := server.Config().Match
	match.Track, match.TrackLayout = "ks_vallelunga", "club_circuit"
	server.SetMatch(match, skinOf)

	before := strings.Split(string(readFixture(t, "server_cfg.ini")), "\r\n")
	after := strings.Split(string(server.ConfigDocument().Bytes()), "\r\n")
	if len(before) != len(after) {
		t.Fatalf("line count %d -> %d", len(before), len(after))
	}
	var changed []string
	for i := range before {
		if before[i] != after[i] {
			changed = append(changed, after[i])
		}
	}
	if fmt.Sprint(changed) != "[CONFIG_TRACK=club_circuit TRACK=ks_vallelunga]" {
		t.Fatalf("changed lines = %q, want only CONFIG_TRACK and TRACK", changed)
	}
	if !server.ConfigDocument().HasPassword() {
		t.Fatal("SetMatch dropped the passwords")
	}
}

func TestSetMatchWithTheCurrentValuesKeepsServerCfg(t *testing.T) {
	server, err := Load("testdata")
	if err != nil {
		t.Fatal(err)
	}
	server.SetMatch(server.Config().Match, skinOf)
	if !bytes.Equal(server.ConfigDocument().Bytes(), readFixture(t, "server_cfg.ini")) {
		t.Fatalf("server_cfg.ini changed:\n%s", server.ConfigDocument().Bytes())
	}
}

func TestSetMatchRegeneratesEntryList(t *testing.T) {
	server, err := Load("testdata")
	if err != nil {
		t.Fatal(err)
	}
	server.EntryListDocument().Set("CAR_0", "GUID", "76561190000000000")
	server.EntryListDocument().Set("CAR_1", "MODEL", "car_b")
	match := server.Config().Match
	match.Cars = []string{"car_a", "car_b"}
	match.MaxClients = 5
	server.SetMatch(match, skinOf)

	want := []Entry{
		{Model: "car_a", Skin: "car_a_skin"},
		{Model: "car_b", Skin: "00_default"}, // same model as before: its skin is kept
		{Model: "car_a", Skin: "car_a_skin"},
		{Model: "car_b", Skin: "car_b_skin"},
		{Model: "car_a", Skin: "car_a_skin"},
	}
	if got := server.Entries(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("entries = %+v\nwant %+v", got, want)
	}
	if guid, _ := server.EntryListDocument().Get("CAR_0", "GUID"); guid != "76561190000000000" {
		t.Fatalf("CAR_0 GUID = %q, want it kept", guid)
	}
	if ballast, ok := server.EntryListDocument().Get("CAR_4", "BALLAST"); !ok || ballast != "0" {
		t.Fatalf("new slot CAR_4 BALLAST = %q, %t; want the usual keys", ballast, ok)
	}
	if problems := server.Validate(); len(problems) != 0 {
		t.Fatalf("Validate() = %v", problems)
	}

	match.Cars = []string{"car_c"}
	match.MaxClients = 2
	server.SetMatch(match, skinOf)
	text := string(server.EntryListDocument().Bytes())
	if got := strings.Count(text, "[CAR_"); got != 2 || !strings.Contains(text, "[CAR_1]") {
		t.Fatalf("after shrinking to 2 slots:\n%s", text)
	}
	if problems := server.Validate(); len(problems) != 0 {
		t.Fatalf("Validate() after shrinking = %v", problems)
	}
}

func TestSetMatchSessions(t *testing.T) {
	server, err := Load("testdata")
	if err != nil {
		t.Fatal(err)
	}
	match := server.Config().Match
	match.Practice = nil
	match.Qualify = &TimedSession{Minutes: 15}
	match.Race = &RaceSession{Minutes: 20, WaitSeconds: 30}
	server.SetMatch(match, skinOf)

	got := server.Config()
	if got.Practice != nil {
		t.Fatalf("practice = %+v, want removed", got.Practice)
	}
	if q := got.Qualify; q == nil || q.Name != "Qualify" || q.Minutes != 15 || q.Open {
		t.Fatalf("qualify = %+v", q)
	}
	if r := got.Race; r == nil || r.Name != "Race" || r.Minutes != 20 || r.Laps != 0 || r.WaitSeconds != 30 || !r.Open {
		t.Fatalf("race = %+v, want 20 minutes, no laps, open kept", r)
	}
	if strings.Contains(string(server.ConfigDocument().Bytes()), "[PRACTICE]") {
		t.Fatal("[PRACTICE] is still in the file")
	}

	match.Practice = &TimedSession{Minutes: 5, Open: true}
	server.SetMatch(match, skinOf)
	if p := server.Config().Practice; p == nil || p.Name != "Practice" || p.Minutes != 5 || !p.Open {
		t.Fatalf("recreated practice = %+v", p)
	}
}

func TestLoadBackupReadsThePreviousSave(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"server_cfg.ini", "entry_list.ini"} {
		if err := os.WriteFile(filepath.Join(dir, name), readFixture(t, name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	server, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	match := server.Config().Match
	match.Track = "monza"
	server.SetMatch(match, skinOf)
	if err = server.Save(dir); err != nil {
		t.Fatal(err)
	}

	previous, err := LoadBackup(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(previous.ConfigDocument().Bytes(), readFixture(t, "server_cfg.ini")) ||
		!bytes.Equal(previous.EntryListDocument().Bytes(), readFixture(t, "entry_list.ini")) {
		t.Fatal("LoadBackup did not return the files as they were before Save")
	}
	if _, err := LoadBackup(t.TempDir()); err == nil {
		t.Fatal("LoadBackup with no backup: error = nil")
	}
}
