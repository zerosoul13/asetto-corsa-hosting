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
