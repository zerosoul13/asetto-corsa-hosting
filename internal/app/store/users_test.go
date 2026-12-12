package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func migrated(t *testing.T) *Store {
	t.Helper()
	s, _ := openTemp(t)
	if err := s.Migrate(context.Background()); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	return s
}

var t0 = time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)

func TestResolveUserCreatesThenResumesBySubject(t *testing.T) {
	ctx := context.Background()
	s := migrated(t)
	first, err := s.ResolveUser(ctx, "https://idp", "sub-1", "a@example.com", "Ann", t0)
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.ResolveUser(ctx, "https://idp", "sub-1", "", "", t0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if again.ID != first.ID {
		t.Fatalf("second sign-in got user %d, want %d", again.ID, first.ID)
	}
	if again.Email != "a@example.com" || again.Name != "Ann" {
		t.Errorf("empty claims erased the display hints: %+v", again)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM users`); n != 1 {
		t.Errorf("users = %d, want 1", n)
	}
}

func TestResolveUserKeysOnIssuerAndSubjectNotEmail(t *testing.T) {
	ctx := context.Background()
	s := migrated(t)
	a, _ := s.ResolveUser(ctx, "https://idp", "sub-1", "same@example.com", "A", t0)
	b, _ := s.ResolveUser(ctx, "https://idp", "sub-2", "same@example.com", "B", t0)
	c, _ := s.ResolveUser(ctx, "https://other", "sub-1", "same@example.com", "C", t0)
	if a.ID == b.ID || a.ID == c.ID || b.ID == c.ID {
		t.Fatalf("distinct identities collapsed: %d %d %d", a.ID, b.ID, c.ID)
	}
}

func TestResolveUserRefreshesDisplayHintsAndLastSeen(t *testing.T) {
	ctx := context.Background()
	s := migrated(t)
	if _, err := s.ResolveUser(ctx, "i", "s", "old@example.com", "Old", t0); err != nil {
		t.Fatal(err)
	}
	u, err := s.ResolveUser(ctx, "i", "s", "new@example.com", "New", t0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if u.Email != "new@example.com" || u.Name != "New" {
		t.Errorf("hints not refreshed: %+v", u)
	}
	if got := count(t, s, `SELECT last_seen FROM users`); got != int(t0.Add(time.Hour).Unix()) {
		t.Errorf("last_seen = %d", got)
	}
}

func TestResolveUserRejectsEmptyIdentity(t *testing.T) {
	s := migrated(t)
	if _, err := s.ResolveUser(context.Background(), "", "s", "", "", t0); err == nil {
		t.Error("empty issuer accepted")
	}
	if _, err := s.ResolveUser(context.Background(), "i", "", "", "", t0); err == nil {
		t.Error("empty subject accepted")
	}
}

func TestSessionLifecycle(t *testing.T) {
	ctx := context.Background()
	s := migrated(t)
	u, _ := s.ResolveUser(ctx, "i", "s", "", "Ann", t0)
	hash := []byte("0123456789abcdef0123456789abcdef")
	if err := s.CreateSession(ctx, hash, u.ID, t0, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	got, err := s.SessionUser(ctx, hash, t0.Add(time.Minute))
	if err != nil || got.ID != u.ID {
		t.Fatalf("SessionUser = %+v, %v", got, err)
	}
	if _, err := s.SessionUser(ctx, hash, t0.Add(time.Hour)); !errors.Is(err, ErrNoSession) {
		t.Errorf("expired session err = %v, want ErrNoSession", err)
	}
	if _, err := s.SessionUser(ctx, []byte("other"), t0); !errors.Is(err, ErrNoSession) {
		t.Errorf("unknown session err = %v, want ErrNoSession", err)
	}
	if err := s.DeleteSession(ctx, hash); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SessionUser(ctx, hash, t0); !errors.Is(err, ErrNoSession) {
		t.Errorf("deleted session err = %v, want ErrNoSession", err)
	}
}

func TestCreateSessionPurgesExpiredSessions(t *testing.T) {
	ctx := context.Background()
	s := migrated(t)
	u, _ := s.ResolveUser(ctx, "i", "s", "", "", t0)
	if err := s.CreateSession(ctx, []byte("old"), u.ID, t0, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateSession(ctx, []byte("new"), u.ID, t0.Add(time.Hour), t0.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM sessions`); n != 1 {
		t.Errorf("sessions = %d, want 1 after purge", n)
	}
}

func TestUserQueriesReportDatabaseFailures(t *testing.T) {
	ctx := context.Background()
	s := migrated(t)
	u, err := s.ResolveUser(ctx, "i", "s", "", "", t0)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := s.CountUsers(ctx); err != nil || n != 1 {
		t.Fatalf("CountUsers = %d, %v", n, err)
	}
	// A session for a user that does not exist violates the foreign key.
	if err := s.CreateSession(ctx, []byte("h"), u.ID+99, t0, t0.Add(time.Hour)); err == nil {
		t.Error("session for an unknown user accepted")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ResolveUser(ctx, "i", "s", "", "", t0); err == nil {
		t.Error("ResolveUser on a closed store succeeded")
	}
	if err := s.CreateSession(ctx, []byte("h"), u.ID, t0, t0.Add(time.Hour)); err == nil {
		t.Error("CreateSession on a closed store succeeded")
	}
	if _, err := s.SessionUser(ctx, []byte("h"), t0); err == nil || errors.Is(err, ErrNoSession) {
		t.Errorf("SessionUser on a closed store = %v, want a database error", err)
	}
	if err := s.DeleteSession(ctx, []byte("h")); err == nil {
		t.Error("DeleteSession on a closed store succeeded")
	}
	if _, err := s.CountUsers(ctx); err == nil {
		t.Error("CountUsers on a closed store succeeded")
	}
}
