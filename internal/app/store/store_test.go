package store

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"
)

func openTemp(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "appd.db")
	s, err := Open(context.Background(), path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, path
}

func count(t *testing.T, s *Store, query string, args ...any) int {
	t.Helper()
	var n int
	if err := s.db.QueryRowContext(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func TestMigrateAppliesOnceAndIsIdempotentAcrossReopen(t *testing.T) {
	ctx := context.Background()
	s, path := openTemp(t)
	if err := s.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if err := s.Migrate(ctx); err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
	if got := count(t, s, `SELECT COUNT(*) FROM schema_migrations`); got != 10 {
		t.Fatalf("recorded migrations = %d, want 10", got)
	}
	if got := count(t, s, `SELECT COUNT(*) FROM app_meta WHERE key = 'schema_created_at'`); got != 1 {
		t.Fatalf("schema_created_at rows = %d, want 1", got)
	}
	var created string
	if err := s.db.QueryRowContext(ctx, `SELECT value FROM app_meta WHERE key = 'schema_created_at'`).Scan(&created); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	again, err := Open(context.Background(), path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer func() { _ = again.Close() }()
	if err := again.Migrate(ctx); err != nil {
		t.Fatalf("Migrate after reopen: %v", err)
	}
	if got := count(t, again, `SELECT COUNT(*) FROM schema_migrations`); got != 10 {
		t.Fatalf("recorded migrations after reopen = %d, want 10", got)
	}
	var kept string
	if err := again.db.QueryRowContext(ctx, `SELECT value FROM app_meta WHERE key = 'schema_created_at'`).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if kept != created {
		t.Fatalf("schema_created_at changed on reopen: %q -> %q", created, kept)
	}
}

func TestMigrateAppliesOnlyNewMigrationsInOrder(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	fsys := fstest.MapFS{
		"migrations/0001_a.sql": {Data: []byte(`CREATE TABLE a (id INTEGER);`)},
	}
	if err := s.migrate(ctx, fsys); err != nil {
		t.Fatal(err)
	}
	fsys["migrations/0002_b.sql"] = &fstest.MapFile{Data: []byte(`CREATE TABLE b (id INTEGER);`)}
	if err := s.migrate(ctx, fsys); err != nil {
		t.Fatalf("second run with a new migration: %v", err)
	}
	if got := count(t, s, `SELECT COUNT(*) FROM schema_migrations`); got != 2 {
		t.Fatalf("recorded = %d, want 2", got)
	}
	if got := count(t, s, `SELECT MAX(version) FROM schema_migrations`); got != 2 {
		t.Fatalf("max version = %d, want 2", got)
	}
}

func TestBrokenMigrationRollsBackAndIsNotRecorded(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	fsys := fstest.MapFS{
		"migrations/0001_ok.sql":  {Data: []byte(`CREATE TABLE ok (id INTEGER);`)},
		"migrations/0002_bad.sql": {Data: []byte(`CREATE TABLE half (id INTEGER); INSERT INTO missing_table VALUES (1);`)},
	}
	if err := s.migrate(ctx, fsys); err == nil {
		t.Fatal("expected an error from the broken migration")
	}
	if got := count(t, s, `SELECT COUNT(*) FROM schema_migrations WHERE version = 2`); got != 0 {
		t.Fatalf("broken migration was recorded")
	}
	if got := count(t, s, `SELECT COUNT(*) FROM schema_migrations WHERE version = 1`); got != 1 {
		t.Fatalf("earlier migration should stay applied")
	}
	if got := count(t, s, `SELECT COUNT(*) FROM sqlite_master WHERE name = 'half'`); got != 0 {
		t.Fatalf("broken migration left a partial table behind")
	}
}

func TestOpenSetsConnectionPragmas(t *testing.T) {
	s, _ := openTemp(t)
	ctx := context.Background()
	var mode string
	if err := s.db.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if mode != "wal" {
		t.Errorf("journal_mode = %q, want wal", mode)
	}
	if got := count(t, s, `PRAGMA foreign_keys`); got != 1 {
		t.Errorf("foreign_keys = %d, want 1", got)
	}
	if got := count(t, s, `PRAGMA busy_timeout`); got <= 0 {
		t.Errorf("busy_timeout = %d, want > 0", got)
	}
}

func TestPingFailsAfterClose(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	if err := s.Ping(ctx); err != nil {
		t.Fatalf("Ping on open store: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.Ping(ctx); err == nil {
		t.Fatal("Ping on closed store succeeded")
	}
}

func TestOpenFailsWhenParentDirectoryIsMissing(t *testing.T) {
	s, err := Open(context.Background(), filepath.Join(t.TempDir(), "missing", "appd.db"))
	if err == nil {
		_ = s.Close()
		t.Fatal("expected an error")
	}
}

func TestOpenHandlesPathsWithURISpecialCharacters(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data #1 ?x")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "appd.db")
	s, err := Open(context.Background(), path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = s.Close() }()
	if err := s.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("database file not at the requested path: %v", err)
	}
}

func TestMigrateRejectsMisnamedMigrationFiles(t *testing.T) {
	s, _ := openTemp(t)
	for _, name := range []string{"migrations/init.sql", "migrations/0000_zero.sql", "migrations/0001_.sql"} {
		fsys := fstest.MapFS{name: {Data: []byte(`SELECT 1;`)}}
		if err := s.migrate(context.Background(), fsys); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	dup := fstest.MapFS{
		"migrations/0001_a.sql": {Data: []byte(`SELECT 1;`)},
		"migrations/0001_b.sql": {Data: []byte(`SELECT 1;`)},
	}
	if err := s.migrate(context.Background(), dup); err == nil {
		t.Error("duplicate versions: expected an error")
	}
}
