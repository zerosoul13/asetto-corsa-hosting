package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// ErrNotFound means the requested row does not exist.
var ErrNotFound = errors.New("store: not found")

const timeLayout = time.RFC3339

// Agent is the credential record of one hostd. SecretHash is the SHA-256 of
// the secret half of the credential; the secret itself is never stored.
// TenantID is the tenant the agent was enrolled for, or 0 for an agent minted
// from the command line with no tenant.
type Agent struct {
	ID         string
	Name       string
	SecretHash []byte
	TenantID   int64
	CreatedAt  time.Time
	Revoked    bool
}

// CreateAgent stores a new credential record. The ID must be unused. A zero
// TenantID stores no tenant, which is how command-line minted agents remain.
func (s *Store) CreateAgent(ctx context.Context, a Agent) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO agents (id, name, secret_hash, tenant_id, created_at) VALUES (?, ?, ?, ?, ?)`,
		a.ID, a.Name, a.SecretHash, nullableTenant(a.TenantID), a.CreatedAt.UTC().Format(timeLayout))
	if err != nil {
		return fmt.Errorf("create agent: %w", err)
	}
	return nil
}

// nullableTenant maps the zero tenant to SQL NULL, so a CLI-minted agent holds
// no tenant rather than a row that does not exist.
func nullableTenant(tenantID int64) any {
	if tenantID == 0 {
		return nil
	}
	return tenantID
}

// AgentByID returns the agent, revoked or not, or ErrNotFound.
func (s *Store) AgentByID(ctx context.Context, id string) (Agent, error) {
	var a Agent
	var created string
	var revoked sql.NullString
	var tenantID sql.NullInt64
	err := s.db.QueryRowContext(ctx,
		`SELECT id, name, secret_hash, tenant_id, created_at, revoked_at FROM agents WHERE id = ?`, id).
		Scan(&a.ID, &a.Name, &a.SecretHash, &tenantID, &created, &revoked)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return Agent{}, ErrNotFound
	case err != nil:
		return Agent{}, fmt.Errorf("read agent: %w", err)
	}
	if a.CreatedAt, err = time.Parse(timeLayout, created); err != nil {
		return Agent{}, fmt.Errorf("read agent %q: %w", id, err)
	}
	if tenantID.Valid {
		a.TenantID = tenantID.Int64
	}
	a.Revoked = revoked.Valid
	return a, nil
}

// AgentsForTenant returns a tenant's non-revoked agents, oldest first, with
// their ID, name, tenant and creation time. The secret hash is left unread.
func (s *Store) AgentsForTenant(ctx context.Context, tenantID int64) ([]Agent, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, name, created_at FROM agents
		 WHERE tenant_id = ? AND revoked_at IS NULL ORDER BY created_at, id`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("list tenant agents: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]Agent, 0)
	for rows.Next() {
		var a Agent
		var created string
		if err = rows.Scan(&a.ID, &a.Name, &created); err != nil {
			return nil, fmt.Errorf("scan agent: %w", err)
		}
		if a.CreatedAt, err = time.Parse(timeLayout, created); err != nil {
			return nil, fmt.Errorf("read agent %q: %w", a.ID, err)
		}
		a.TenantID = tenantID
		out = append(out, a)
	}
	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("read tenant agents: %w", err)
	}
	return out, nil
}

// RevokeAgent marks the credential revoked. Revoking again keeps the first
// revocation time. It returns ErrNotFound for an unknown ID.
func (s *Store) RevokeAgent(ctx context.Context, id string, at time.Time) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE agents SET revoked_at = COALESCE(revoked_at, ?) WHERE id = ?`,
		at.UTC().Format(timeLayout), id)
	if err != nil {
		return fmt.Errorf("revoke agent: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return ErrNotFound
	}
	return nil
}
