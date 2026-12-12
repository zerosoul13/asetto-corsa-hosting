package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// TeamNameLimit is the longest team name, in characters after trimming
// surrounding spaces.
const TeamNameLimit = 64

var (
	// ErrAlreadyMember means the user already belongs to the team.
	ErrAlreadyMember = errors.New("store: already a member")
	// ErrLastOwner means the change would leave the team without an owner.
	// Ownership must be transferred to another member first.
	ErrLastOwner = errors.New("store: the team must keep an owner")
)

// TeamMember is one member of a team and the role stored for them.
type TeamMember struct {
	UserID int64  `json:"user_id"`
	Name   string `json:"name"`
	Role   string `json:"role"`
}

// ValidateTeamName checks a team name the way the API does: 1 to 64 characters
// after trimming surrounding spaces.
func ValidateTeamName(name string) error {
	if n := len([]rune(strings.TrimSpace(name))); n < 1 || n > TeamNameLimit {
		return fmt.Errorf("%w: team name must contain 1 to %d characters", ErrInvalid, TeamNameLimit)
	}
	return nil
}

// CreateTeam creates a team tenant and the caller's owner membership in one
// transaction, and returns the new tenant. The name is stored trimmed.
func (s *Store) CreateTeam(ctx context.Context, name string, ownerID int64, now time.Time) (Tenant, error) {
	name = strings.TrimSpace(name)
	if err := ValidateTeamName(name); err != nil {
		return Tenant{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Tenant{}, fmt.Errorf("begin team: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	team, err := insertTeam(ctx, tx, name, ownerID, now)
	if err != nil {
		return Tenant{}, err
	}
	return team, commit(tx, "team")
}

// insertTeam writes the tenant row and its owner membership inside tx.
func insertTeam(ctx context.Context, tx *sql.Tx, name string, ownerID int64, now time.Time) (Tenant, error) {
	team := Tenant{Name: name, Kind: "team"}
	if err := tx.QueryRowContext(ctx, `
		INSERT INTO tenants (name, kind, created_at) VALUES (?, 'team', ?)
		RETURNING id`, name, now.Unix()).Scan(&team.ID); err != nil {
		return Tenant{}, fmt.Errorf("create team: %w", err)
	}
	team.CreatedAt = time.Unix(now.Unix(), 0).UTC()
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO memberships (tenant_id, user_id, role) VALUES (?, ?, 'owner')`,
		team.ID, ownerID); err != nil {
		return Tenant{}, fmt.Errorf("create team owner: %w", err)
	}
	return team, nil
}

// RenameTeam renames a team. A personal tenant, or an unknown id, is
// ErrNotFound: this API can never rename a personal tenant.
func (s *Store) RenameTeam(ctx context.Context, tenantID int64, name string) (Tenant, error) {
	name = strings.TrimSpace(name)
	if err := ValidateTeamName(name); err != nil {
		return Tenant{}, err
	}
	team, err := scanTeam(s.db.QueryRowContext(ctx, `
		UPDATE tenants SET name = ? WHERE id = ? AND kind = 'team'
		RETURNING id, name, kind, created_at`, name, tenantID))
	if errors.Is(err, sql.ErrNoRows) {
		return Tenant{}, ErrNotFound
	}
	if err != nil {
		return Tenant{}, fmt.Errorf("rename team: %w", err)
	}
	return team, nil
}

// scanTeam reads one id, name, kind, created_at row.
func scanTeam(row rowScanner) (Tenant, error) {
	var team Tenant
	var created int64
	if err := row.Scan(&team.ID, &team.Name, &team.Kind, &created); err != nil {
		return Tenant{}, err
	}
	team.CreatedAt = time.Unix(created, 0).UTC()
	return team, nil
}

// DeleteTeam deletes a team and, by cascade, its memberships and invites. A
// personal tenant, or an unknown id, is ErrNotFound: this API can never delete
// a personal tenant.
func (s *Store) DeleteTeam(ctx context.Context, tenantID int64) error {
	var id int64
	err := s.db.QueryRowContext(ctx,
		`DELETE FROM tenants WHERE id = ? AND kind = 'team' RETURNING id`, tenantID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("delete team: %w", err)
	}
	return nil
}

// TeamMembers returns a team's members with their stored roles, ordered by user
// id. A personal tenant, or an unknown id, is ErrNotFound.
func (s *Store) TeamMembers(ctx context.Context, tenantID int64) ([]TeamMember, error) {
	if err := s.requireTeam(ctx, tenantID); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT m.user_id, u.name, m.role
		FROM memberships m JOIN users u ON u.id = m.user_id
		WHERE m.tenant_id = ? ORDER BY m.user_id`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("list team members: %w", err)
	}
	return scanTeamMembers(rows)
}

func scanTeamMembers(rows *sql.Rows) ([]TeamMember, error) {
	defer func() { _ = rows.Close() }()
	out := make([]TeamMember, 0)
	for rows.Next() {
		var member TeamMember
		if err := rows.Scan(&member.UserID, &member.Name, &member.Role); err != nil {
			return nil, fmt.Errorf("scan team member: %w", err)
		}
		out = append(out, member)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read team members: %w", err)
	}
	return out, nil
}

// CreateInvite stores the hash of a one-time team invitation. The token itself
// is never stored. A personal tenant, or an unknown id, is ErrNotFound, so no
// invite can ever point at a personal tenant.
func (s *Store) CreateInvite(ctx context.Context, tenantID, createdBy int64, tokenHash []byte, now, expires time.Time) error {
	var id int64
	err := s.db.QueryRowContext(ctx, `
		INSERT INTO team_invites (tenant_id, created_by, token_hash, created_at, expires_at)
		SELECT ?, ?, ?, ?, ?
		WHERE EXISTS (SELECT 1 FROM tenants WHERE id = ? AND kind = 'team')
		RETURNING id`,
		tenantID, createdBy, tokenHash, now.Unix(), expires.Unix(), tenantID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("create team invite: %w", err)
	}
	return nil
}

// AcceptInvite consumes an unexpired, unused invitation and adds the user to
// the team as a member in one transaction, returning the team id. Expired, used
// and unknown tokens are all ErrNotFound. A user who is already a member gets
// ErrAlreadyMember and the invitation stays unused.
func (s *Store) AcceptInvite(ctx context.Context, tokenHash []byte, userID int64, now time.Time) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin invite acceptance: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	tenantID, err := consumeInvite(ctx, tx, tokenHash, now)
	if err != nil {
		return 0, err
	}
	if err = joinTeam(ctx, tx, tenantID, userID); err != nil {
		return 0, err
	}
	if err = tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit invite acceptance: %w", err)
	}
	return tenantID, nil
}

// consumeInvite spends the invitation in one guarded UPDATE, so two concurrent
// acceptances cannot both succeed.
func consumeInvite(ctx context.Context, tx *sql.Tx, tokenHash []byte, now time.Time) (int64, error) {
	var tenantID int64
	secs := now.Unix()
	err := tx.QueryRowContext(ctx, `
		UPDATE team_invites SET used_at = ?
		WHERE token_hash = ? AND used_at IS NULL AND expires_at > ?
		RETURNING tenant_id`, secs, tokenHash, secs).Scan(&tenantID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("consume team invite: %w", err)
	}
	return tenantID, nil
}

func joinTeam(ctx context.Context, tx *sql.Tx, tenantID, userID int64) error {
	_, err := tx.ExecContext(ctx,
		`INSERT INTO memberships (tenant_id, user_id, role) VALUES (?, ?, 'member')`,
		tenantID, userID)
	if err == nil {
		return nil
	}
	if strings.Contains(err.Error(), "UNIQUE constraint failed") {
		return ErrAlreadyMember
	}
	return fmt.Errorf("join team: %w", err)
}

// RemoveTeamMember removes a member from a team. The owner is never removable
// here: it returns ErrLastOwner, so ownership must be transferred first. An
// unknown team, or a target who is not a member, is ErrNotFound.
func (s *Store) RemoveTeamMember(ctx context.Context, tenantID, userID int64) error {
	if err := s.requireTeam(ctx, tenantID); err != nil {
		return err
	}
	var removed int64
	err := s.db.QueryRowContext(ctx, `
		DELETE FROM memberships
		WHERE tenant_id = ? AND user_id = ? AND role <> 'owner'
		RETURNING user_id`, tenantID, userID).Scan(&removed)
	if err == nil {
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("remove team member: %w", err)
	}
	return s.membershipError(ctx, tenantID, userID, "remove team member")
}

// SetMemberRole sets a member's role to admin or member. The owner cannot be
// changed this way (ErrLastOwner); transfer ownership instead. An unknown team,
// or a target who is not a member, is ErrNotFound.
func (s *Store) SetMemberRole(ctx context.Context, tenantID, userID int64, role string) error {
	if role != "admin" && role != "member" {
		return fmt.Errorf("%w: role must be admin or member", ErrInvalid)
	}
	if err := s.requireTeam(ctx, tenantID); err != nil {
		return err
	}
	var updated int64
	err := s.db.QueryRowContext(ctx, `
		UPDATE memberships SET role = ?
		WHERE tenant_id = ? AND user_id = ? AND role <> 'owner'
		RETURNING user_id`, role, tenantID, userID).Scan(&updated)
	if err == nil {
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("set member role: %w", err)
	}
	return s.membershipError(ctx, tenantID, userID, "set member role")
}

// TransferTeamOwnership makes toUserID the team's owner and demotes fromUserID
// to admin in one transaction. fromUserID must be the owner and toUserID must
// already be a member; anything else is ErrNotFound or ErrInvalid, and the
// transaction is rolled back so no partial change survives.
func (s *Store) TransferTeamOwnership(ctx context.Context, tenantID, fromUserID, toUserID int64) error {
	if fromUserID == toUserID {
		return fmt.Errorf("%w: the owner cannot transfer ownership to themselves", ErrInvalid)
	}
	if err := s.requireTeam(ctx, tenantID); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin ownership transfer: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if err = demoteOwner(ctx, tx, tenantID, fromUserID); err != nil {
		return fmt.Errorf("demote the old owner: %w", err)
	}
	// Demote first: memberships_one_owner allows a single owner row at a time.
	if err = promoteMember(ctx, tx, tenantID, toUserID); err != nil {
		return fmt.Errorf("promote the new owner: %w", err)
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("commit ownership transfer: %w", err)
	}
	return nil
}

// demoteOwner turns the current owner into an admin, failing with ErrNotFound
// when fromUserID is not the owner.
func demoteOwner(ctx context.Context, tx *sql.Tx, tenantID, fromUserID int64) error {
	var got int64
	err := tx.QueryRowContext(ctx, `
		UPDATE memberships SET role = 'admin'
		WHERE tenant_id = ? AND user_id = ? AND role = 'owner'
		RETURNING user_id`, tenantID, fromUserID).Scan(&got)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// promoteMember makes any non-owner member the owner, failing with ErrNotFound
// when toUserID does not belong to the team.
func promoteMember(ctx context.Context, tx *sql.Tx, tenantID, toUserID int64) error {
	var got int64
	err := tx.QueryRowContext(ctx, `
		UPDATE memberships SET role = 'owner'
		WHERE tenant_id = ? AND user_id = ? AND role <> 'owner'
		RETURNING user_id`, tenantID, toUserID).Scan(&got)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// requireTeam returns ErrNotFound unless the tenant exists and is a team, so
// every team operation treats a personal tenant as absent.
func (s *Store) requireTeam(ctx context.Context, tenantID int64) error {
	var one int
	err := s.db.QueryRowContext(ctx,
		`SELECT 1 FROM tenants WHERE id = ? AND kind = 'team'`, tenantID).Scan(&one)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, sql.ErrNoRows):
		return ErrNotFound
	default:
		return fmt.Errorf("check team: %w", err)
	}
}

// membershipError explains a membership write that matched no row: the target
// is the owner (ErrLastOwner) or does not belong to the team (ErrNotFound).
func (s *Store) membershipError(ctx context.Context, tenantID, userID int64, action string) error {
	var role string
	err := s.db.QueryRowContext(ctx,
		`SELECT role FROM memberships WHERE tenant_id = ? AND user_id = ?`,
		tenantID, userID).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("%s: %w", action, err)
	}
	if role == "owner" {
		return ErrLastOwner
	}
	return ErrNotFound
}
