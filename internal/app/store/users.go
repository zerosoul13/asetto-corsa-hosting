package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// ErrNoSession means the session is unknown or expired.
var ErrNoSession = errors.New("no such session")

// User is a person known by their verified OIDC identity. Email and Name are
// display hints only.
type User struct {
	ID      int64
	Issuer  string
	Subject string
	Email   string
	Name    string
}

// ResolveUser returns the user for (issuer, subject), creating it on first
// sight, and records now as the last time it was seen. Non-empty email and
// name refresh the display hints; empty ones leave them as they were, since
// an access token may carry fewer claims than an ID token.
func (s *Store) ResolveUser(ctx context.Context, issuer, subject, email, name string, now time.Time) (User, error) {
	if issuer == "" || subject == "" {
		return User{}, errors.New("resolve user: issuer and subject are required")
	}
	u := User{Issuer: issuer, Subject: subject}
	err := s.db.QueryRowContext(ctx, `
		INSERT INTO users (issuer, subject, email, name, created_at, last_seen)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (issuer, subject) DO UPDATE SET
			last_seen = excluded.last_seen,
			email = CASE WHEN excluded.email <> '' THEN excluded.email ELSE users.email END,
			name  = CASE WHEN excluded.name  <> '' THEN excluded.name  ELSE users.name  END
		RETURNING id, email, name`,
		issuer, subject, email, name, now.Unix(), now.Unix()).Scan(&u.ID, &u.Email, &u.Name)
	if err != nil {
		return User{}, fmt.Errorf("resolve user: %w", err)
	}
	return u, nil
}

// CreateSession stores a session keyed by the SHA-256 of its id, and drops
// sessions that have already expired.
func (s *Store) CreateSession(ctx context.Context, tokenHash []byte, userID int64, now, expires time.Time) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at <= ?`, now.Unix()); err != nil {
		return fmt.Errorf("purge sessions: %w", err)
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO sessions (token_hash, user_id, created_at, expires_at) VALUES (?, ?, ?, ?)`,
		tokenHash, userID, now.Unix(), expires.Unix()); err != nil {
		return fmt.Errorf("create session: %w", err)
	}
	return nil
}

// SessionUser returns the user of a live session, or ErrNoSession.
func (s *Store) SessionUser(ctx context.Context, tokenHash []byte, now time.Time) (User, error) {
	var u User
	err := s.db.QueryRowContext(ctx, `
		SELECT u.id, u.issuer, u.subject, u.email, u.name
		FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.token_hash = ? AND s.expires_at > ?`, tokenHash, now.Unix()).
		Scan(&u.ID, &u.Issuer, &u.Subject, &u.Email, &u.Name)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNoSession
	}
	if err != nil {
		return User{}, fmt.Errorf("load session: %w", err)
	}
	return u, nil
}

// DeleteSession ends a session. Deleting an unknown one is not an error.
func (s *Store) DeleteSession(ctx context.Context, tokenHash []byte) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, tokenHash); err != nil {
		return fmt.Errorf("delete session: %w", err)
	}
	return nil
}

// CountUsers returns how many users exist.
func (s *Store) CountUsers(ctx context.Context) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&n); err != nil {
		return 0, fmt.Errorf("count users: %w", err)
	}
	return n, nil
}
