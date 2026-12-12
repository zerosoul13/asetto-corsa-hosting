package store

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// BootstrapTokenHash is the only form of a bootstrap token ever stored or
// compared: the raw token exists in appd's output and in the operator's hands,
// never in the database or the log.
func BootstrapTokenHash(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

// Platform admin grants recorded in the database. The legacy
// -platform-admins-file is read separately by appd, and remains a second way
// to be a platform admin for one release.

// PlatformAdmin is one row of platform_admins, with the display name the
// `appd admin list` command prints.
type PlatformAdmin struct {
	UserID    int64     `json:"user_id"`
	Name      string    `json:"name"`
	GrantedAt time.Time `json:"granted_at"`
	GrantedBy string    `json:"granted_by"`
}

// Grant platform admin sources, recorded in granted_by.
const (
	// GrantedByBootstrap is a grant made by redeeming the bootstrap token.
	GrantedByBootstrap = "bootstrap"
	// GrantedByCLI is a grant made by `appd admin grant`.
	GrantedByCLI = "cli"
)

// GrantPlatformAdmin makes userID a platform admin. Granting again keeps the
// first grant, so a repeat is harmless. An unknown user is ErrNotFound, which
// is checked by the insert itself: the foreign key refuses it.
func (s *Store) GrantPlatformAdmin(ctx context.Context, userID int64, grantedBy string, now time.Time) error {
	if userID <= 0 {
		return fmt.Errorf("%w: user id must be positive", ErrInvalid)
	}
	if grantedBy == "" {
		return fmt.Errorf("%w: granted_by is required", ErrInvalid)
	}
	var exists bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE id = ?)`, userID).Scan(&exists); err != nil {
		return fmt.Errorf("check platform admin user: %w", err)
	}
	if !exists {
		return ErrNotFound
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO platform_admins (user_id, granted_at, granted_by) VALUES (?, ?, ?)
		ON CONFLICT (user_id) DO NOTHING`, userID, now.Unix(), grantedBy); err != nil {
		return fmt.Errorf("grant platform admin: %w", err)
	}
	return nil
}

// RevokePlatformAdmin removes a grant. An unknown user, or one who is not a
// platform admin, is ErrNotFound.
func (s *Store) RevokePlatformAdmin(ctx context.Context, userID int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM platform_admins WHERE user_id = ?`, userID)
	if err != nil {
		return fmt.Errorf("revoke platform admin: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return ErrNotFound
	}
	return nil
}

// ListPlatformAdmins returns every grant, oldest first, with each admin's
// display name falling back to the email.
func (s *Store) ListPlatformAdmins(ctx context.Context) ([]PlatformAdmin, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT p.user_id, COALESCE(NULLIF(u.name, ''), u.email), p.granted_at, p.granted_by
		FROM platform_admins p JOIN users u ON u.id = p.user_id
		ORDER BY p.granted_at, p.user_id`)
	if err != nil {
		return nil, fmt.Errorf("list platform admins: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]PlatformAdmin, 0)
	for rows.Next() {
		var a PlatformAdmin
		var granted int64
		if err := rows.Scan(&a.UserID, &a.Name, &granted, &a.GrantedBy); err != nil {
			return nil, fmt.Errorf("scan platform admin: %w", err)
		}
		a.GrantedAt = time.Unix(granted, 0).UTC()
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read platform admins: %w", err)
	}
	return out, nil
}

// PlatformAdminExists reports whether userID holds a database grant. It is the
// per-request check behind "is this user a platform admin".
func (s *Store) PlatformAdminExists(ctx context.Context, userID int64) (bool, error) {
	var exists bool
	if err := s.db.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM platform_admins WHERE user_id = ?)`, userID).Scan(&exists); err != nil {
		return false, fmt.Errorf("check platform admin: %w", err)
	}
	return exists, nil
}

// CountPlatformAdmins returns how many platform admins the database records.
// The bootstrap token is minted only while it is zero.
func (s *Store) CountPlatformAdmins(ctx context.Context) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM platform_admins`).Scan(&n); err != nil {
		return 0, fmt.Errorf("count platform admins: %w", err)
	}
	return n, nil
}

// CreateBootstrapToken stores the hash of a new one-time bootstrap token and
// drops any unused or expired earlier token, so only the newest can be
// redeemed and the table cannot grow without bound. The token itself is never
// stored.
func (s *Store) CreateBootstrapToken(ctx context.Context, tokenHash []byte, now, expires time.Time) error {
	if len(tokenHash) == 0 {
		return fmt.Errorf("%w: token hash is required", ErrInvalid)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin bootstrap token: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err = tx.ExecContext(ctx, `DELETE FROM bootstrap_tokens WHERE used_at IS NULL OR expires_at <= ?`, now.Unix()); err != nil {
		return fmt.Errorf("replace bootstrap token: %w", err)
	}
	if _, err = tx.ExecContext(ctx, `
		INSERT INTO bootstrap_tokens (token_hash, created_at, expires_at) VALUES (?, ?, ?)`,
		tokenHash, now.Unix(), expires.Unix()); err != nil {
		return fmt.Errorf("create bootstrap token: %w", err)
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("commit bootstrap token: %w", err)
	}
	return nil
}

// ConsumeBootstrapToken redeems a token for userID: it spends the token and
// grants platform admin in one transaction. Expired, used and unknown tokens are
// all ErrNotFound, and the hash is compared in constant time. A user who is
// already a platform admin still spends the token, keeping its single use.
func (s *Store) ConsumeBootstrapToken(ctx context.Context, tokenHash []byte, userID int64, now time.Time) error {
	if len(tokenHash) == 0 || userID <= 0 {
		return ErrNotFound
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin bootstrap redemption: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	live, err := liveBootstrapHashes(ctx, tx, now)
	if err != nil {
		return err
	}
	if !anyHashMatches(live, tokenHash) {
		return ErrNotFound
	}
	secs := now.Unix()
	if err = spendBootstrapToken(ctx, tx, tokenHash, secs); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `
		INSERT INTO platform_admins (user_id, granted_at, granted_by) VALUES (?, ?, ?)
		ON CONFLICT (user_id) DO NOTHING`, userID, secs, GrantedByBootstrap); err != nil {
		return fmt.Errorf("grant platform admin from bootstrap: %w", err)
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("commit bootstrap redemption: %w", err)
	}
	return nil
}

// spendBootstrapToken marks a live token used. A token that is used or
// expired by now, perhaps by a concurrent redemption, is ErrNotFound.
func spendBootstrapToken(ctx context.Context, tx *sql.Tx, tokenHash []byte, secs int64) error {
	var spent []byte
	err := tx.QueryRowContext(ctx, `
		UPDATE bootstrap_tokens SET used_at = ?
		WHERE token_hash = ? AND used_at IS NULL AND expires_at > ?
		RETURNING token_hash`, secs, tokenHash, secs).Scan(&spent)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("consume bootstrap token: %w", err)
	}
	return nil
}

// BootstrapTokenLive reports whether tokenHash names an unused, unexpired
// token. It is a cheap check before expensive work; redemption checks again
// inside its own transaction.
func (s *Store) BootstrapTokenLive(ctx context.Context, tokenHash []byte, now time.Time) (bool, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return false, fmt.Errorf("begin bootstrap check: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	live, err := liveBootstrapHashes(ctx, tx, now)
	if err != nil {
		return false, err
	}
	return anyHashMatches(live, tokenHash), nil
}

// liveBootstrapHashes reads every unused, unexpired token hash. At most one
// exists, but reading all of them lets the caller compare in constant time
// without trusting a SQL equality test.
func liveBootstrapHashes(ctx context.Context, tx *sql.Tx, now time.Time) ([][]byte, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT token_hash FROM bootstrap_tokens WHERE used_at IS NULL AND expires_at > ?`, now.Unix())
	if err != nil {
		return nil, fmt.Errorf("read bootstrap token: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out [][]byte
	for rows.Next() {
		var h []byte
		if err := rows.Scan(&h); err != nil {
			return nil, fmt.Errorf("scan bootstrap token: %w", err)
		}
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read bootstrap tokens: %w", err)
	}
	return out, nil
}

// anyHashMatches compares candidate against every stored hash in constant time,
// so a wrong token learns nothing from how long the answer took.
func anyHashMatches(stored [][]byte, candidate []byte) bool {
	match := 0
	for _, h := range stored {
		if len(h) == len(candidate) {
			match |= subtle.ConstantTimeCompare(h, candidate)
		}
	}
	return match == 1
}
