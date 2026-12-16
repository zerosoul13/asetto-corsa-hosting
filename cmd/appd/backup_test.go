package main

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
)

var fixedNow = func() time.Time { return time.Date(2026, 12, 11, 3, 4, 5, 0, time.FixedZone("x", -5*3600)) }

func makeDB(t *testing.T, path string) {
	t.Helper()
	s, err := store.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

func assertValidDB(t *testing.T, path string) {
	t.Helper()
	s, err := store.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if err := s.Migrate(context.Background()); err != nil {
		t.Fatalf("%s is not a valid appd database: %v", path, err)
	}
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func TestParseBackupConfigValidation(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "appd.db")
	tests := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{"missing db", []string{"-dir", dir}, "-db is required"},
		{"missing dir flag", []string{"-db", db}, "-dir is required"},
		{"dir does not exist", []string{"-db", db, "-dir", filepath.Join(dir, "nope")}, "-dir"},
		{"keep zero", []string{"-db", db, "-dir", dir, "-keep", "0"}, "-keep"},
		{"keep negative", []string{"-db", db, "-dir", dir, "-keep", "-3"}, "-keep"},
		{"stray argument", []string{"-db", db, "-dir", dir, "extra"}, "unexpected argument"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parseBackupConfig(tt.args, io.Discard)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

func TestParseBackupConfigDefaultsKeepToFourteen(t *testing.T) {
	dir := t.TempDir()
	c, err := parseBackupConfig([]string{"-db", "x.db", "-dir", dir}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if c.keep != 14 || c.db != "x.db" || c.dir != dir {
		t.Fatalf("config = %+v", c)
	}
}

func TestRunBackupWritesASortableUTCNamedValidCopy(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "appd.db")
	makeDB(t, db)
	out := filepath.Join(dir, "backups")
	if err := os.Mkdir(out, 0o700); err != nil {
		t.Fatal(err)
	}
	log, _ := newTestLogger(io.Discard)
	if err := runBackup(context.Background(), log, fixedNow, []string{"-db", db, "-dir", out}); err != nil {
		t.Fatal(err)
	}
	want := "appd-20261211T080405Z.db"
	if got := names(t, out); len(got) != 1 || got[0] != want {
		t.Fatalf("backup dir = %v, want [%s]", got, want)
	}
	assertValidDB(t, filepath.Join(out, want))
}

func TestRunBackupDoesNotCreateAMissingDatabase(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "appd.db")
	log, _ := newTestLogger(io.Discard)
	if err := runBackup(context.Background(), log, fixedNow, []string{"-db", db, "-dir", dir}); err == nil {
		t.Fatal("expected an error")
	}
	if _, err := os.Stat(db); !os.IsNotExist(err) {
		t.Fatalf("database was created: %v", err)
	}
}

func TestRunBackupPrunesToTheNewestAndIgnoresOtherFiles(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "appd.db")
	makeDB(t, db)
	out := t.TempDir()
	for _, n := range []string{
		"appd-20260101T000000Z.db", "appd-20260102T000000Z.db", "appd-20260103T000000Z.db",
		"notes.txt", "other-20250101T000000Z.db", "appd-20260101T000000Z.db.tmp",
	} {
		if err := os.WriteFile(filepath.Join(out, n), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	log, _ := newTestLogger(io.Discard)
	if err := runBackup(context.Background(), log, fixedNow, []string{"-db", db, "-dir", out, "-keep", "2"}); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(names(t, out), " ")
	want := "appd-20260101T000000Z.db.tmp appd-20261211T080405Z.db appd-20260103T000000Z.db notes.txt other-20250101T000000Z.db"
	for _, n := range strings.Fields(want) {
		if !strings.Contains(got, n) {
			t.Errorf("%s missing from %s", n, got)
		}
	}
	if len(names(t, out)) != 5 {
		t.Fatalf("dir = %s, want exactly the 5 expected files", got)
	}
}

func TestRunRestoreCopiesABackupToAFreshPath(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.db")
	makeDB(t, src)
	out := t.TempDir()
	log, _ := newTestLogger(io.Discard)
	if err := runBackup(context.Background(), log, fixedNow, []string{"-db", src, "-dir", out}); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "restored.db")
	if err := runRestore(context.Background(), log, []string{"-backup", filepath.Join(out, "appd-20261211T080405Z.db"), "-db", target}); err != nil {
		t.Fatal(err)
	}
	assertValidDB(t, target)
	if got := names(t, dir); len(got) != 2 {
		t.Fatalf("leftover files in %s: %v", dir, got)
	}
}

func TestRunRestoreRefusesAnExistingDatabase(t *testing.T) {
	dir := t.TempDir()
	live := filepath.Join(dir, "appd.db")
	if err := os.WriteFile(live, []byte("live data"), 0o600); err != nil {
		t.Fatal(err)
	}
	bak := filepath.Join(dir, "b.db")
	makeDB(t, bak)
	log, _ := newTestLogger(io.Discard)
	err := runRestore(context.Background(), log, []string{"-backup", bak, "-db", live})
	if err == nil || !strings.Contains(err.Error(), "stop appd") {
		t.Fatalf("error = %v, want guidance to stop appd", err)
	}
	if got, _ := os.ReadFile(live); string(got) != "live data" {
		t.Fatalf("live database changed: %q", got)
	}
}

func TestRunRestoreOfANonSQLiteFileLeavesNothingBehind(t *testing.T) {
	dir := t.TempDir()
	bak := filepath.Join(dir, "junk.db")
	if err := os.WriteFile(bak, []byte(strings.Repeat("not a database ", 100)), 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "appd.db")
	log, _ := newTestLogger(io.Discard)
	if err := runRestore(context.Background(), log, []string{"-backup", bak, "-db", target}); err == nil {
		t.Fatal("expected an error")
	}
	if got := names(t, dir); len(got) != 1 || got[0] != "junk.db" {
		t.Fatalf("dir = %v, want only the backup", got)
	}
}

func TestRunRestoreFailsForAMissingBackup(t *testing.T) {
	dir := t.TempDir()
	log, _ := newTestLogger(io.Discard)
	err := runRestore(context.Background(), log, []string{"-backup", filepath.Join(dir, "nope.db"), "-db", filepath.Join(dir, "appd.db")})
	if err == nil {
		t.Fatal("expected an error")
	}
	if got := names(t, dir); len(got) != 0 {
		t.Fatalf("leftover files: %v", got)
	}
}

func TestSyncPathSucceedsOnFileAndDirectory(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "appd.db")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		path string
		dir  bool
	}{
		{"regular file", file, false},
		{"directory", dir, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := syncPath(tt.path, tt.dir); err != nil {
				t.Fatalf("syncPath(%q, %v) = %v, want nil", tt.path, tt.dir, err)
			}
		})
	}
}

func TestSyncPathMissingPathErrors(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "nope")
	if err := syncPath(missing, false); err == nil {
		t.Fatalf("syncPath(%q) = nil, want an error", missing)
	}
}

func TestParseRestoreConfigValidation(t *testing.T) {
	dir := t.TempDir()
	tests := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{"missing backup", []string{"-db", filepath.Join(dir, "a.db")}, "-backup is required"},
		{"missing db", []string{"-backup", "b.db"}, "-db is required"},
		{"missing parent dir", []string{"-backup", "b.db", "-db", filepath.Join(dir, "nope", "a.db")}, "parent directory"},
		{"stray argument", []string{"-backup", "b.db", "-db", filepath.Join(dir, "a.db"), "x"}, "unexpected argument"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parseRestoreConfig(tt.args, io.Discard)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

func TestRunRejectsUnknownSubcommand(t *testing.T) {
	log, level := newTestLogger(io.Discard)
	err := run(context.Background(), log, level, []string{"frobnicate"}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "unknown command") {
		t.Fatalf("error = %v", err)
	}
}

func TestRunDispatchesBackupAndServeSubcommands(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "appd.db")
	makeDB(t, db)
	out := t.TempDir()
	log, level := newTestLogger(io.Discard)
	if err := run(context.Background(), log, level, []string{"backup", "-db", db, "-dir", out}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if got := names(t, out); len(got) != 1 {
		t.Fatalf("backups = %v", got)
	}
	// serve with invalid flags proves "serve" reaches the server's flag parsing.
	if err := run(context.Background(), log, level, []string{"serve", "-log-level", "loud"}, io.Discard); err == nil || !strings.Contains(err.Error(), "-log-level") {
		t.Fatalf("serve error = %v", err)
	}
}

// -version must keep working through the serve dispatch, with or without the
// explicit subcommand.
func TestVersionWorksWithAndWithoutServe(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, args := range [][]string{{"-version"}, {"serve", "-version"}} {
		var out strings.Builder
		if err := run(context.Background(), log, new(slog.LevelVar), args, &out); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if out.String() != "dev\n" {
			t.Fatalf("%v printed %q, want %q", args, out.String(), "dev\n")
		}
	}
}
