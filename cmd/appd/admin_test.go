package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
)

func runAdminCmd(t *testing.T, args ...string) (string, error) {
	t.Helper()
	log, _ := newTestLogger(io.Discard)
	var out bytes.Buffer
	err := runAdmin(context.Background(), log, time.Now, args, &out)
	return out.String(), err
}

// adminDB creates a migrated database with one user and returns its path and id.
func adminDB(t *testing.T) (string, int64) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "appd.db")
	s, err := store.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if err = s.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	u, err := s.ResolveUser(t.Context(), "https://idp.example", "alice", "alice@example.com", "Alice", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return path, u.ID
}

func TestAdminGrantListAndRevoke(t *testing.T) {
	db, userID := adminDB(t)
	idArg := strconv.FormatInt(userID, 10)

	if out, err := runAdminCmd(t, "grant", "-db", db, "-user", idArg); err != nil {
		t.Fatalf("grant: %v (%s)", err, out)
	}

	out, err := runAdminCmd(t, "list", "-db", db)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	for _, want := range []string{"ID", "NAME", "GRANTED AT", "GRANTED BY", idArg, "Alice", "cli"} {
		if !strings.Contains(out, want) {
			t.Errorf("list output lacks %q:\n%s", want, out)
		}
	}

	if _, err = runAdminCmd(t, "revoke", "-db", db, "-user", idArg); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	out, err = runAdminCmd(t, "list", "-db", db)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, idArg) || strings.Contains(out, "Alice") {
		t.Errorf("revoked admin still listed:\n%s", out)
	}

	if _, err = runAdminCmd(t, "revoke", "-db", db, "-user", idArg); err == nil {
		t.Fatal("revoking a non-admin must fail")
	}
}

func TestAdminGrantRefusesUnknownUser(t *testing.T) {
	db, _ := adminDB(t)
	if _, err := runAdminCmd(t, "grant", "-db", db, "-user", "9999"); err == nil {
		t.Fatal("granting an unknown user must fail")
	}
	out, err := runAdminCmd(t, "list", "-db", db)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "9999") {
		t.Errorf("a refused grant appeared in the list:\n%s", out)
	}
}

func TestAdminCommandValidation(t *testing.T) {
	db, userID := adminDB(t)
	idArg := strconv.FormatInt(userID, 10)
	missing := filepath.Join(t.TempDir(), "nope.db")
	cases := []struct {
		name string
		args []string
	}{
		{"no subcommand", nil},
		{"unknown", []string{"explode"}},
		{"grant no db", []string{"grant", "-user", idArg}},
		{"grant no user", []string{"grant", "-db", db}},
		{"grant bad user", []string{"grant", "-db", db, "-user", "abc"}},
		{"grant zero user", []string{"grant", "-db", db, "-user", "0"}},
		{"revoke no user", []string{"revoke", "-db", db}},
		{"list no db", []string{"list"}},
		{"list no file", []string{"list", "-db", missing}},
		{"stray argument", []string{"list", "-db", db, "extra"}},
	}
	for _, tc := range cases {
		if _, err := runAdminCmd(t, tc.args...); err == nil {
			t.Errorf("%s: accepted", tc.name)
		}
	}
}

// A missing database is an operator mistake, not a file to create.
func TestAdminListDoesNotCreateTheDatabase(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "nope.db")
	if _, err := runAdminCmd(t, "list", "-db", missing); err == nil {
		t.Fatal("listing a missing database must fail")
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("a missing database was created: %v", err)
	}
}
