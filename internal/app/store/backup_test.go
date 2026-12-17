package store

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestBackupProducesAMigratableCopyWithTheSameRows(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var created string
	if err := s.db.QueryRowContext(ctx, `SELECT value FROM app_meta WHERE key = 'schema_created_at'`).Scan(&created); err != nil {
		t.Fatal(err)
	}

	dest := filepath.Join(t.TempDir(), "copy.db")
	if err := s.Backup(ctx, dest); err != nil {
		t.Fatalf("Backup: %v", err)
	}
	// The source store stays usable after the backup.
	if err := s.Ping(ctx); err != nil {
		t.Fatalf("Ping after Backup: %v", err)
	}

	b, err := Open(ctx, dest)
	if err != nil {
		t.Fatalf("Open backup: %v", err)
	}
	defer func() { _ = b.Close() }()
	if err := b.Migrate(ctx); err != nil {
		t.Fatalf("Migrate backup: %v", err)
	}
	if got := count(t, b, `SELECT COUNT(*) FROM schema_migrations`); got != 12 {
		t.Fatalf("recorded migrations = %d, want 12", got)
	}
	var kept string
	if err := b.db.QueryRowContext(ctx, `SELECT value FROM app_meta WHERE key = 'schema_created_at'`).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if kept != created {
		t.Fatalf("schema_created_at = %q, want %q", kept, created)
	}
	if _, err := os.Stat(dest + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("temporary file left behind: %v", err)
	}
}

func TestBackupRefusesAnExistingDestinationAndLeavesItUntouched(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "copy.db")
	if err := os.WriteFile(dest, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Backup(ctx, dest); err == nil {
		t.Fatal("expected an error for an existing destination")
	}
	got, err := os.ReadFile(dest)
	if err != nil || string(got) != "keep me" {
		t.Fatalf("destination = %q, %v; want it untouched", got, err)
	}
	if _, err := os.Stat(dest + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("temporary file left behind: %v", err)
	}
}

func TestBackupFailsAndCleansUpWhenTheDirectoryIsMissing(t *testing.T) {
	s, _ := openTemp(t)
	dest := filepath.Join(t.TempDir(), "nope", "copy.db")
	if err := s.Backup(context.Background(), dest); err == nil {
		t.Fatal("expected an error")
	}
}
