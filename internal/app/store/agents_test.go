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
	if err := s.CreateAgent(ctx, Agent{ID: "a1", Name: "vm", SecretHash: []byte{1}, CreatedAt: time.Now()}); err == nil {
		t.Fatal("CreateAgent on a closed database succeeded")
	}
	if _, err := s.AgentsForTenant(ctx, 1); err == nil {
		t.Fatal("AgentsForTenant on a closed database succeeded")
	}
}

// insertTenant creates a tenant row directly and returns its id. AgentsForTenant
// tests need one to satisfy the foreign key.
func insertTenant(t *testing.T, s *Store, name string) int64 {
	t.Helper()
	var id int64
	if err := s.db.QueryRowContext(context.Background(),
		`INSERT INTO tenants (name, kind, created_at) VALUES (?, 'team', 0) RETURNING id`, name).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// A CLI-minted agent (no tenant) and an API-enrolled one (with a tenant) are
// stored distinctly, and AgentByID reports the tenant it was bound to.
func TestAgentTenantBinding(t *testing.T) {
	ctx := context.Background()
	s := migrated(t)
	tenantID := insertTenant(t, s, "Team one")
	created := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	if err := s.CreateAgent(ctx, Agent{ID: "cli", Name: "vm-cli", SecretHash: []byte{1}, CreatedAt: created}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateAgent(ctx, Agent{ID: "enrolled", Name: "vm-team", SecretHash: []byte{2}, TenantID: tenantID, CreatedAt: created}); err != nil {
		t.Fatal(err)
	}

	cli, err := s.AgentByID(ctx, "cli")
	if err != nil || cli.TenantID != 0 {
		t.Fatalf("CLI agent tenant = %+v, %v; want no tenant", cli, err)
	}
	enrolled, err := s.AgentByID(ctx, "enrolled")
	if err != nil || enrolled.TenantID != tenantID {
		t.Fatalf("enrolled agent tenant = %+v, %v; want %d", enrolled, err, tenantID)
	}
}

func TestAgentsForTenantListsOnlyThatTenantsLiveAgents(t *testing.T) {
	ctx := context.Background()
	s := migrated(t)
	first, second := insertTenant(t, s, "Team one"), insertTenant(t, s, "Team two")
	created := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	for _, a := range []Agent{
		{ID: "a1", Name: "vm-1", SecretHash: []byte{1}, TenantID: first, CreatedAt: created},
		{ID: "a2", Name: "vm-2", SecretHash: []byte{2}, TenantID: first, CreatedAt: created.Add(time.Hour)},
		{ID: "b1", Name: "vm-3", SecretHash: []byte{3}, TenantID: second, CreatedAt: created},
		{ID: "cli", Name: "vm-cli", SecretHash: []byte{4}, CreatedAt: created},
	} {
		if err := s.CreateAgent(ctx, a); err != nil {
			t.Fatal(err)
		}
	}

	got, err := s.AgentsForTenant(ctx, first)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != "a1" || got[1].ID != "a2" {
		t.Fatalf("tenant one agents = %+v, want a1 then a2", got)
	}
	if got[0].Name != "vm-1" || !got[0].CreatedAt.Equal(created) || got[0].TenantID != first {
		t.Fatalf("agent fields = %+v", got[0])
	}

	if err = s.RevokeAgent(ctx, "a1", created.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	got, err = s.AgentsForTenant(ctx, first)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != "a2" {
		t.Fatalf("after revoke = %+v, want only a2", got)
	}

	empty, err := s.AgentsForTenant(ctx, 99999)
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("unknown tenant = %+v, %v; want an empty slice", empty, err)
	}
}

// A damaged timestamp in a tenant's agent must surface as an error, not as a
// zero-valued agent that looks valid.
func TestAgentsForTenantReportsACorruptTimestamp(t *testing.T) {
	ctx := context.Background()
	s := migrated(t)
	tenantID := insertTenant(t, s, "Team one")
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO agents (id, name, secret_hash, tenant_id, created_at) VALUES ('a1', 'vm', x'00', ?, 'not-a-time')`, tenantID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AgentsForTenant(ctx, tenantID); err == nil {
		t.Fatal("AgentsForTenant accepted a corrupt timestamp")
	}
}
