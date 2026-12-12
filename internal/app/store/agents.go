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
type Agent struct {
	ID         string
	Name       string
	SecretHash []byte
	CreatedAt  time.Time
	Revoked    bool
}

// CreateAgent stores a new credential record. The ID must be unused.
func (s *Store) CreateAgent(ctx context.Context, a Agent) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO agents (id, name, secret_hash, created_at) VALUES (?, ?, ?, ?)`,
		a.ID, a.Name, a.SecretHash, a.CreatedAt.UTC().Format(timeLayout))
	if err != nil {
		return fmt.Errorf("create agent: %w", err)
	}
	return nil
}

// AgentByID returns the agent, revoked or not, or ErrNotFound.
func (s *Store) AgentByID(ctx context.Context, id string) (Agent, error) {
	var a Agent
	var created string
	var revoked sql.NullString
	err := s.db.QueryRowContext(ctx,
		`SELECT id, name, secret_hash, created_at, revoked_at FROM agents WHERE id = ?`, id).
		Scan(&a.ID, &a.Name, &a.SecretHash, &created, &revoked)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return Agent{}, ErrNotFound
	case err != nil:
		return Agent{}, fmt.Errorf("read agent: %w", err)
	}
	if a.CreatedAt, err = time.Parse(timeLayout, created); err != nil {
		return Agent{}, fmt.Errorf("read agent %q: %w", id, err)
	}
	a.Revoked = revoked.Valid
	return a, nil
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
