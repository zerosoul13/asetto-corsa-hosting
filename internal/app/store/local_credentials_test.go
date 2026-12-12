package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func mustCreateLocal(t *testing.T, s *Store, username, hash string) User {
	t.Helper()
	u, err := s.CreateLocalUser(context.Background(), username, hash, time.Now())
	if err != nil {
		t.Fatalf("CreateLocalUser(%q): %v", username, err)
	}
	return u
}

func TestCreateLocalUserIsAnOrdinaryUser(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	u := mustCreateLocal(t, s, "alice", "$argon2id$stored")

	if u.ID <= 0 {
		t.Fatalf("user id = %d, want a real row", u.ID)
	}
	// The identity is the same shape the OIDC path writes, so tenants, teams,
	// sessions and platform admins need no special case.
	if u.Issuer != LocalIssuer || u.Subject != "alice" {
		t.Fatalf("identity = (%q, %q), want (%q, alice)", u.Issuer, u.Subject, LocalIssuer)
	}
	if u.Name != "alice" {
		t.Errorf("name = %q, want the username as the display hint", u.Name)
	}
	// No password material leaks into the user row.
	if got := count(t, s, `SELECT COUNT(*) FROM local_credentials WHERE user_id = ?`, u.ID); got != 1 {
		t.Fatalf("credentials rows = %d, want 1", got)
	}
}

func TestCreateLocalUserRefusesATakenUsername(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	mustCreateLocal(t, s, "alice", "hash-1")
	if _, err := s.CreateLocalUser(ctx, "alice", "hash-2", time.Now()); !errors.Is(err, ErrConflict) {
		t.Fatalf("second create = %v, want ErrConflict", err)
	}
	if got := count(t, s, `SELECT COUNT(*) FROM users WHERE subject = 'alice'`); got != 1 {
		t.Fatalf("users = %d, want 1: a refused create wrote a row", got)
	}
}

func TestLocalCredentialLookup(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	created := mustCreateLocal(t, s, "alice", "$argon2id$stored-hash")

	u, hash, err := s.LocalCredential(ctx, "alice")
	if err != nil {
		t.Fatalf("LocalCredential: %v", err)
	}
	if u.ID != created.ID || hash != "$argon2id$stored-hash" {
		t.Fatalf("got user %d hash %q", u.ID, hash)
	}
	if _, _, err = s.LocalCredential(ctx, "nobody"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown username = %v, want ErrNotFound", err)
	}
}

func TestSetLocalPasswordUpdatesTheHashAndTime(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	u := mustCreateLocal(t, s, "alice", "old-hash")
	later := time.Now().Add(time.Hour)

	if err := s.SetLocalPassword(ctx, u.ID, "new-hash", later); err != nil {
		t.Fatalf("SetLocalPassword: %v", err)
	}
	_, hash, err := s.LocalCredential(ctx, "alice")
	if err != nil || hash != "new-hash" {
		t.Fatalf("hash = %q, err = %v", hash, err)
	}
	users, err := s.ListLocalUsers(ctx)
	if err != nil || len(users) != 1 {
		t.Fatalf("ListLocalUsers = %+v, %v", users, err)
	}
	if !users[0].UpdatedAt.Equal(time.Unix(later.Unix(), 0)) {
		t.Errorf("updated_at = %v, want %v", users[0].UpdatedAt, later)
	}
	if err = s.SetLocalPassword(ctx, 9999, "x", later); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown user = %v, want ErrNotFound", err)
	}
}

func TestListLocalUsersIsOrderedById(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	mustCreateLocal(t, s, "alice", "h1")
	mustCreateLocal(t, s, "bob", "h2")

	users, err := s.ListLocalUsers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(users) != 2 || users[0].Username != "alice" || users[1].Username != "bob" {
		t.Fatalf("users = %+v, want alice then bob", users)
	}
}

// mustToken stores a bootstrap token and returns its hash.
func mustToken(t *testing.T, s *Store, token string, expires time.Time) []byte {
	t.Helper()
	hash := BootstrapTokenHash(token)
	if err := s.CreateBootstrapToken(context.Background(), hash, time.Now(), expires); err != nil {
		t.Fatal(err)
	}
	return hash
}

func TestCreateLocalUserFromBootstrapSpendsTheTokenAndGrantsAdmin(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	hash := mustToken(t, s, "the-token", time.Now().Add(time.Hour))

	u, err := s.CreateLocalUserFromBootstrap(ctx, "alice", "pw-hash", hash, time.Now())
	if err != nil {
		t.Fatalf("CreateLocalUserFromBootstrap: %v", err)
	}
	if u.Issuer != LocalIssuer || u.Subject != "alice" {
		t.Fatalf("identity = (%q, %q)", u.Issuer, u.Subject)
	}
	if got := count(t, s, `SELECT COUNT(*) FROM platform_admins WHERE user_id = ? AND granted_by = ?`,
		u.ID, GrantedByBootstrap); got != 1 {
		t.Fatalf("platform admin grants = %d, want 1", got)
	}
	// The token is spent, so a second account cannot be made with it.
	if _, err = s.CreateLocalUserFromBootstrap(ctx, "bob", "pw", BootstrapTokenHash("the-token"), time.Now()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("reused token = %v, want ErrNotFound", err)
	}
	if got := count(t, s, `SELECT COUNT(*) FROM users`); got != 1 {
		t.Fatalf("users = %d, want 1", got)
	}
}

func TestCreateLocalUserFromBootstrapWithAWrongTokenWritesNothing(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	mustToken(t, s, "the-token", time.Now().Add(time.Hour))

	_, err := s.CreateLocalUserFromBootstrap(ctx, "alice", "pw-hash", BootstrapTokenHash("wrong"), time.Now())
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("wrong token = %v, want ErrNotFound", err)
	}
	if got := count(t, s, `SELECT COUNT(*) FROM users`); got != 0 {
		t.Fatalf("users = %d, want 0", got)
	}
	// The real token is still redeemable: a wrong guess cost nothing.
	if _, err = s.CreateLocalUserFromBootstrap(ctx, "alice", "pw-hash", BootstrapTokenHash("the-token"), time.Now()); err != nil {
		t.Fatalf("the token does not redeem after a wrong guess: %v", err)
	}
}

func TestCreateLocalUserFromBootstrapLeavesTheTokenOnATakenUsername(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	mustCreateLocal(t, s, "alice", "existing-hash")
	token := mustToken(t, s, "the-token", time.Now().Add(time.Hour))

	_, err := s.CreateLocalUserFromBootstrap(ctx, "alice", "new-hash", token, time.Now())
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("taken username = %v, want ErrConflict", err)
	}
	if got := count(t, s, `SELECT COUNT(*) FROM platform_admins`); got != 0 {
		t.Fatalf("admin grants = %d, want 0", got)
	}
	// A typo in the username must not burn the one-time token.
	if _, err = s.CreateLocalUserFromBootstrap(ctx, "bob", "new-hash", token, time.Now()); err != nil {
		t.Fatalf("the token was spent by a refused username: %v", err)
	}
}
