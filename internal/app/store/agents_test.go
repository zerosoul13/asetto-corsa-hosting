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
		t.Fatal(err)
	}
	return s
}

func TestAgentCreateLookupRevoke(t *testing.T) {
	ctx := context.Background()
	s := migrated(t)
	created := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	want := Agent{ID: "abc123", Name: "vm-1", SecretHash: []byte{1, 2, 3}, CreatedAt: created}
	if err := s.CreateAgent(ctx, want); err != nil {
		t.Fatalf("CreateAgent: %v", err)
	}
	if err := s.CreateAgent(ctx, want); err == nil {
		t.Fatal("duplicate id must fail")
	}

	got, err := s.AgentByID(ctx, "abc123")
	if err != nil {
		t.Fatalf("AgentByID: %v", err)
	}
	if got.Name != "vm-1" || string(got.SecretHash) != string(want.SecretHash) || !got.CreatedAt.Equal(created) || got.Revoked {
		t.Fatalf("got %+v", got)
	}

	if err = s.RevokeAgent(ctx, "abc123", created.Add(time.Hour)); err != nil {
		t.Fatalf("RevokeAgent: %v", err)
	}
	if got, _ = s.AgentByID(ctx, "abc123"); !got.Revoked {
		t.Fatal("agent should be revoked")
	}
	if err = s.RevokeAgent(ctx, "abc123", created.Add(2*time.Hour)); err != nil {
		t.Fatalf("revoking twice must be idempotent: %v", err)
	}
}

func TestAgentNotFound(t *testing.T) {
	s := migrated(t)
	if _, err := s.AgentByID(context.Background(), "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("AgentByID err = %v, want ErrNotFound", err)
	}
	if err := s.RevokeAgent(context.Background(), "nope", time.Now()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("RevokeAgent err = %v, want ErrNotFound", err)
	}
}

// A row whose timestamp was damaged outside appd must surface as an error,
// never as a zero-valued agent that looks valid.
func TestAgentByIDReportsACorruptTimestamp(t *testing.T) {
	ctx := context.Background()
	s := migrated(t)
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO agents (id, name, secret_hash, created_at) VALUES ('a1', 'vm', x'00', 'not-a-time')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AgentByID(ctx, "a1"); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want a read error", err)
	}
}

// With the database gone, lookups and revocation fail loudly: a caller that
// treats an error as "allowed" would fail open.
func TestAgentQueriesFailWhenTheDatabaseIsClosed(t *testing.T) {
	ctx := context.Background()
	s := migrated(t)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AgentByID(ctx, "a1"); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("AgentByID err = %v, want a read error", err)
	}
	if err := s.RevokeAgent(ctx, "a1", time.Now()); err == nil {
		t.Fatal("RevokeAgent on a closed database succeeded")
	}
}
