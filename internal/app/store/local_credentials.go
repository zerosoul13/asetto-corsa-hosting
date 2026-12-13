package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// LocalIssuer marks a user who signs in with appd's own username and password
// instead of an OIDC provider. The subject is the lower-cased username, so a
// local user is an ordinary users row: tenants, teams, sessions and platform
// admins need no special case, and appd never mixes the two modes.
const LocalIssuer = "appd-local"

// LocalUser is one username with a password, for `appd user list`. The
// password hash itself is never returned.
type LocalUser struct {
	UserID    int64
	Username  string
	UpdatedAt time.Time
}

// CreateLocalUser creates the identity row and its credentials together, so a
// username never exists without a password or the other way round. callers
// pass an already normalized username and an argon2id PHC string. A username
// that is taken is ErrConflict.
func (s *Store) CreateLocalUser(ctx context.Context, username, passwordHash string, now time.Time) (User, error) {
	if username == "" || passwordHash == "" {
		return User{}, fmt.Errorf("%w: username and password hash are required", ErrInvalid)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return User{}, fmt.Errorf("begin local user: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	u, err := createLocalUser(ctx, tx, username, passwordHash, now)
	if err != nil {
		return User{}, err
	}
	if err = tx.Commit(); err != nil {
		return User{}, fmt.Errorf("commit local user: %w", err)
	}
	return u, nil
}

// localUsernameTaken reports whether a username already exists, as a user or as
// a credential. Both are checked so a half-finished earlier attempt cannot be
// reused.
func localUsernameTaken(ctx context.Context, tx *sql.Tx, username string) (bool, error) {
	var exists bool
	if err := tx.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM users WHERE issuer = ? AND subject = ?)
		    OR EXISTS (SELECT 1 FROM local_credentials WHERE username = ?)`,
		LocalIssuer, username, username).Scan(&exists); err != nil {
		return false, fmt.Errorf("check local username: %w", err)
	}
	return exists, nil
}

// createLocalUser checks that username is free, then inserts both rows. A taken
// username is ErrConflict and inserts nothing.
func createLocalUser(ctx context.Context, tx *sql.Tx, username, passwordHash string, now time.Time) (User, error) {
	exists, err := localUsernameTaken(ctx, tx, username)
	if err != nil {
		return User{}, err
	}
	if exists {
		return User{}, ErrConflict
	}
	return insertLocalUserRow(ctx, tx, username, passwordHash, now)
}

// insertLocalUserRow writes the users row and its single credentials row.
func insertLocalUserRow(ctx context.Context, tx *sql.Tx, username, passwordHash string, now time.Time) (User, error) {
	u := User{Issuer: LocalIssuer, Subject: username, Name: username}
	if err := tx.QueryRowContext(ctx, `
		INSERT INTO users (issuer, subject, email, name, created_at, last_seen)
		VALUES (?, ?, '', ?, ?, ?) RETURNING id`,
		LocalIssuer, username, username, now.Unix(), now.Unix()).Scan(&u.ID); err != nil {
		return User{}, fmt.Errorf("create local user: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO local_credentials (user_id, username, password_hash, updated_at)
		VALUES (?, ?, ?, ?)`, u.ID, username, passwordHash, now.Unix()); err != nil {
		return User{}, fmt.Errorf("create local credentials: %w", err)
	}
	return u, nil
}

// LocalCredential returns the user and stored password hash for username, or
// ErrNotFound. The hash is a PHC string the caller verifies; the raw password
// is never stored.
func (s *Store) LocalCredential(ctx context.Context, username string) (User, string, error) {
	var u User
	var hash string
	err := s.db.QueryRowContext(ctx, `
		SELECT u.id, u.issuer, u.subject, u.email, u.name, c.password_hash
		FROM local_credentials c JOIN users u ON u.id = c.user_id
		WHERE c.username = ?`, username).Scan(&u.ID, &u.Issuer, &u.Subject, &u.Email, &u.Name, &hash)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, "", ErrNotFound
	}
	if err != nil {
		return User{}, "", fmt.Errorf("load local credential: %w", err)
	}
	return u, hash, nil
}

// SetLocalPassword replaces a user's password hash. An unknown user is
// ErrNotFound.
func (s *Store) SetLocalPassword(ctx context.Context, userID int64, passwordHash string, now time.Time) error {
	if userID <= 0 || passwordHash == "" {
		return fmt.Errorf("%w: user id and password hash are required", ErrInvalid)
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE local_credentials SET password_hash = ?, updated_at = ? WHERE user_id = ?`,
		passwordHash, now.Unix(), userID)
	if err != nil {
		return fmt.Errorf("update local password: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return fmt.Errorf("update local password: %w", err)
	} else if n == 0 {
		return ErrNotFound
	}
	return nil
}

// ListLocalUsers returns every local account, oldest id first.
func (s *Store) ListLocalUsers(ctx context.Context) ([]LocalUser, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT user_id, username, updated_at FROM local_credentials ORDER BY user_id`)
	if err != nil {
		return nil, fmt.Errorf("list local users: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]LocalUser, 0)
	for rows.Next() {
		var l LocalUser
		var updated int64
		if err := rows.Scan(&l.UserID, &l.Username, &updated); err != nil {
			return nil, fmt.Errorf("scan local user: %w", err)
		}
		l.UpdatedAt = time.Unix(updated, 0).UTC()
		out = append(out, l)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read local users: %w", err)
	}
	return out, nil
}

// CreateLocalUserFromBootstrap makes the first local account in one
// transaction: it spends the one-time bootstrap token, creates the user with
// its password, and grants platform admin with the same grant any other
// redemption records. A wrong, used or expired token is ErrNotFound; a taken
// username is ErrConflict and leaves the token unspent, so a mistyped name
// costs no attempt. Either way nothing is written.
func (s *Store) CreateLocalUserFromBootstrap(ctx context.Context, username, passwordHash string, tokenHash []byte, now time.Time) (User, error) {
	if username == "" || passwordHash == "" || len(tokenHash) == 0 {
		return User{}, fmt.Errorf("%w: username, password hash and token are required", ErrInvalid)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return User{}, fmt.Errorf("begin local bootstrap: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	u, err := bootstrapLocalTx(ctx, tx, username, passwordHash, tokenHash, now)
	if err != nil {
		return User{}, err
	}
	if err = tx.Commit(); err != nil {
		return User{}, fmt.Errorf("commit local bootstrap: %w", err)
	}
	return u, nil
}

// bootstrapLocalTx checks the username, spends the token and creates the
// account with its admin grant inside tx. The username is checked before the
// token is touched, so a mistyped or taken name does not burn the one-time
// token; any later failure rolls back the spend with the rest.
func bootstrapLocalTx(ctx context.Context, tx *sql.Tx, username, passwordHash string, tokenHash []byte, now time.Time) (User, error) {
	live, err := liveBootstrapHashes(ctx, tx, now)
	if err != nil {
		return User{}, err
	}
	if !anyHashMatches(live, tokenHash) {
		return User{}, ErrNotFound
	}
	taken, err := localUsernameTaken(ctx, tx, username)
	if err != nil {
		return User{}, err
	}
	if taken {
		return User{}, ErrConflict
	}
	if err = spendBootstrapToken(ctx, tx, tokenHash, now.Unix()); err != nil {
		return User{}, err
	}
	u, err := insertLocalUserRow(ctx, tx, username, passwordHash, now)
	if err != nil {
		return User{}, err
	}
	if err = grantBootstrapAdmin(ctx, tx, u.ID, now); err != nil {
		return User{}, err
	}
	return u, nil
}

// grantBootstrapAdmin records the same grant any other token redemption does.
func grantBootstrapAdmin(ctx context.Context, tx *sql.Tx, userID int64, now time.Time) error {
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO platform_admins (user_id, granted_at, granted_by) VALUES (?, ?, ?)
		ON CONFLICT (user_id) DO NOTHING`, userID, now.Unix(), GrantedByBootstrap); err != nil {
		return fmt.Errorf("grant platform admin from local bootstrap: %w", err)
	}
	return nil
}
