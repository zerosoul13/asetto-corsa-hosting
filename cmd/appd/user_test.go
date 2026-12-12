package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/auth"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
)

// userDB creates a migrated database and returns its path.
func userDB(t *testing.T) string {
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
	return path
}

func runUserCmd(t *testing.T, stdin string, args ...string) (string, error) {
	t.Helper()
	log, _ := newTestLogger(io.Discard)
	var out bytes.Buffer
	err := runUser(context.Background(), log, time.Now, args, &out, strings.NewReader(stdin))
	return out.String(), err
}

// printedPassword pulls the password out of "Password for NAME (shown once...): PW".
func printedPassword(t *testing.T, out string) string {
	t.Helper()
	_, rest, ok := strings.Cut(out, "): ")
	if !ok {
		t.Fatalf("no password in the output: %q", out)
	}
	line, _, _ := strings.Cut(rest, "\n")
	return strings.TrimSpace(line)
}

func TestUserAddPrintsAGeneratedPasswordOnce(t *testing.T) {
	db := userDB(t)
	out, err := runUserCmd(t, "", "add", "-db", db, "-username", "Alice")
	if err != nil {
		t.Fatalf("user add: %v (%s)", err, out)
	}
	password := printedPassword(t, out)
	if len(password) != 20 {
		t.Fatalf("printed password %q is %d characters, want 20", password, len(password))
	}

	// The generated password really works, and the username was normalized.
	s, openErr := store.Open(t.Context(), db)
	if openErr != nil {
		t.Fatal(openErr)
	}
	defer func() { _ = s.Close() }()
	u, hash, err := s.LocalCredential(t.Context(), "alice")
	if err != nil {
		t.Fatalf("the account is not be found as %q: %v", "alice", err)
	}
	if u.ID == 0 {
		t.Fatal("no user row")
	}
	ok, err := auth.VerifyPassword(password, hash)
	if err != nil || !ok {
		t.Fatalf("the printed password does not verify against the stored hash: %v, %v", ok, err)
	}
}

func TestUserAddReadsThePasswordFromStdin(t *testing.T) {
	db := userDB(t)
	const password = "typed-by-the-operator"
	out, err := runUserCmd(t, password+"\n", "add", "-db", db, "-username", "bob", "-password-stdin")
	if err != nil {
		t.Fatalf("user add -password-stdin: %v (%s)", err, out)
	}
	// A password the operator already knows is not echoed back.
	if strings.Contains(out, password) {
		t.Fatalf("the typed password was printed back: %q", out)
	}
	s, _ := store.Open(t.Context(), db)
	defer func() { _ = s.Close() }()
	_, hash, err := s.LocalCredential(t.Context(), "bob")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := auth.VerifyPassword(password, hash); err != nil || !ok {
		t.Fatalf("the typed password does not verify: %v, %v", ok, err)
	}
}

func TestUserAddRefusesWeakOrDuplicateInput(t *testing.T) {
	db := userDB(t)
	if _, err := runUserCmd(t, "short\n", "add", "-db", db, "-username", "carol", "-password-stdin"); err == nil {
		t.Fatal("a password under 12 characters was accepted")
	}
	if _, err := runUserCmd(t, "", "add", "-db", db, "-username", "no"); err == nil {
		t.Fatal("a two-character username was accepted")
	}
	if _, err := runUserCmd(t, "", "add", "-db", db, "-username", "dave"); err != nil {
		t.Fatalf("first add: %v", err)
	}
	if _, err := runUserCmd(t, "", "add", "-db", db, "-username", "dave"); err == nil {
		t.Fatal("a duplicate username was accepted")
	}
}

func TestUserResetPassword(t *testing.T) {
	db := userDB(t)
	if _, err := runUserCmd(t, "", "add", "-db", db, "-username", "erin"); err != nil {
		t.Fatal(err)
	}
	out, err := runUserCmd(t, "", "reset-password", "-db", db, "-username", "erin")
	if err != nil {
		t.Fatalf("reset-password: %v (%s)", err, out)
	}
	newPassword := printedPassword(t, out)
	if len(newPassword) != 20 {
		t.Fatalf("printed password %q", newPassword)
	}
	s, _ := store.Open(t.Context(), db)
	defer func() { _ = s.Close() }()
	_, hash, err := s.LocalCredential(t.Context(), "erin")
	if err != nil {
		t.Fatal(err)
	}
	if ok, verr := auth.VerifyPassword(newPassword, hash); verr != nil || !ok {
		t.Fatalf("the new password does not verify: %v, %v", ok, verr)
	}
	if _, err = runUserCmd(t, "", "reset-password", "-db", db, "-username", "nobody"); err == nil {
		t.Fatal("resetting an unknown account succeeded")
	}
}

func TestUserList(t *testing.T) {
	db := userDB(t)
	if out, err := runUserCmd(t, "", "list", "-db", db); err != nil || !strings.Contains(out, "USERNAME") {
		t.Fatalf("empty list = %q, %v", out, err)
	}
	if _, err := runUserCmd(t, "", "add", "-db", db, "-username", "frank"); err != nil {
		t.Fatal(err)
	}
	out, err := runUserCmd(t, "", "list", "-db", db)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"ID", "USERNAME", "PASSWORD UPDATED", "frank"} {
		if !strings.Contains(out, want) {
			t.Errorf("list output lacks %q:\n%s", want, out)
		}
	}
	// No hash ever reaches the listing.
	if strings.Contains(out, "$argon2id") {
		t.Errorf("list output leaks a password hash:\n%s", out)
	}
}

func TestUserCommandValidation(t *testing.T) {
	db := userDB(t)
	missing := filepath.Join(t.TempDir(), "nope.db")
	cases := map[string][]string{
		"no subcommand":       nil,
		"unknown subcommand":  {"explode"},
		"add no db":           {"add", "-username", "a-name"},
		"add no username":     {"add", "-db", db},
		"reset no username":   {"reset-password", "-db", db},
		"list no db":          {"list"},
		"list missing db":     {"list", "-db", missing},
		"stray argument":      {"list", "-db", db, "extra"},
		"add missing db file": {"add", "-db", missing, "-username", "a-name"},
	}
	for name, args := range cases {
		if _, err := runUserCmd(t, "", args...); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestUserListDoesNotCreateTheDatabase(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "nope.db")
	if _, err := runUserCmd(t, "", "list", "-db", missing); err == nil {
		t.Fatal("listing a missing database must fail")
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("a missing database was created: %v", err)
	}
}

func TestUserCommandIsWiredIntoRun(t *testing.T) {
	log, level := newTestLogger(io.Discard)
	err := run(context.Background(), log, level, []string{"user", "list"}, io.Discard)
	if err == nil || strings.Contains(err.Error(), "unknown command") || !strings.Contains(err.Error(), "-db") {
		t.Fatalf("run(user list) = %v, want the user command's missing -db error", err)
	}
}
