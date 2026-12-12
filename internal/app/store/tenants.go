package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Tenant is a workspace stored by appd.
type Tenant struct {
	ID        int64
	Name      string
	Kind      string
	CreatedAt time.Time
}

// TenantMembership pairs a tenant with the caller's database-stored role.
type TenantMembership struct {
	Tenant Tenant
	Role   string
}

// PersonalTenantExists reports whether the user already has a personal tenant.
func (s *Store) PersonalTenantExists(ctx context.Context, userID int64) (bool, error) {
	var exists int
	err := s.db.QueryRowContext(ctx,
		`SELECT 1 FROM personal_tenants WHERE user_id = ?`, userID).Scan(&exists)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	default:
		return false, fmt.Errorf("check personal tenant: %w", err)
	}
}

// EnsurePersonalTenant creates the user's personal tenant and owner membership
// once. The unique personal_tenants.user_id constraint arbitrates concurrent
// first sign-ins.
func (s *Store) EnsurePersonalTenant(ctx context.Context, user User) error {
	if user.ID <= 0 {
		return errors.New("ensure personal tenant: user id is required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin personal tenant: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var tenantID int64
	err = tx.QueryRowContext(ctx, `
		INSERT INTO tenants (name, kind, created_at)
		SELECT 'Personal', 'personal', ?
		WHERE NOT EXISTS (SELECT 1 FROM personal_tenants WHERE user_id = ?)
		RETURNING id`, time.Now().UTC().Unix(), user.ID).Scan(&tenantID)
	if errors.Is(err, sql.ErrNoRows) {
		return commit(tx, "personal tenant already exists")
	}
	if err != nil {
		return fmt.Errorf("create personal tenant: %w", err)
	}
	if _, err = tx.ExecContext(ctx,
		`INSERT INTO personal_tenants (user_id, tenant_id) VALUES (?, ?)`, user.ID, tenantID); err != nil {
		return fmt.Errorf("link personal tenant: %w", err)
	}
	if _, err = tx.ExecContext(ctx,
		`INSERT INTO memberships (tenant_id, user_id, role) VALUES (?, ?, 'owner')`, tenantID, user.ID); err != nil {
		return fmt.Errorf("create personal tenant owner: %w", err)
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("commit personal tenant: %w", err)
	}
	return nil
}

func commit(tx *sql.Tx, action string) error {
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit %s: %w", action, err)
	}
	return nil
}

// ListTenants returns only tenants the user belongs to.
func (s *Store) ListTenants(ctx context.Context, userID int64) ([]TenantMembership, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT t.id, t.name, t.kind, t.created_at, m.role
		FROM tenants t JOIN memberships m ON m.tenant_id = t.id
		WHERE m.user_id = ? ORDER BY t.id`, userID)
	if err != nil {
		return nil, fmt.Errorf("list tenants: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []TenantMembership
	for rows.Next() {
		var item TenantMembership
		var created int64
		if err = rows.Scan(&item.Tenant.ID, &item.Tenant.Name, &item.Tenant.Kind, &created, &item.Role); err != nil {
			return nil, fmt.Errorf("scan tenant: %w", err)
		}
		item.Tenant.CreatedAt = time.Unix(created, 0).UTC()
		out = append(out, item)
	}
	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("read tenants: %w", err)
	}
	if out == nil {
		out = []TenantMembership{}
	}
	return out, nil
}

// TenantForUser returns a tenant only when the user has a membership.
func (s *Store) TenantForUser(ctx context.Context, userID, tenantID int64) (TenantMembership, error) {
	item, err := scanTenant(s.db.QueryRowContext(ctx, `
		SELECT t.id, t.name, t.kind, t.created_at, m.role
		FROM tenants t JOIN memberships m ON m.tenant_id = t.id
		WHERE m.user_id = ? AND t.id = ?`, userID, tenantID))
	if errors.Is(err, sql.ErrNoRows) {
		return TenantMembership{}, ErrNotFound
	}
	if err != nil {
		return TenantMembership{}, fmt.Errorf("get tenant: %w", err)
	}
	return item, nil
}

// TenantRole returns the membership role stored for this user and tenant.
func (s *Store) TenantRole(ctx context.Context, userID, tenantID int64) (string, error) {
	var role string
	err := s.db.QueryRowContext(ctx,
		`SELECT role FROM memberships WHERE user_id = ? AND tenant_id = ?`, userID, tenantID).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("get tenant role: %w", err)
	}
	return role, nil
}

// TenantExists reports whether a tenant with this id exists, regardless of
// membership.
func (s *Store) TenantExists(ctx context.Context, tenantID int64) (bool, error) {
	var exists int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM tenants WHERE id = ?`, tenantID).Scan(&exists)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	default:
		return false, fmt.Errorf("check tenant: %w", err)
	}
}

type rowScanner interface {
	Scan(...any) error
}

func scanTenant(row rowScanner) (TenantMembership, error) {
	var item TenantMembership
	var created int64
	err := row.Scan(&item.Tenant.ID, &item.Tenant.Name, &item.Tenant.Kind, &created, &item.Role)
	if err != nil {
		return TenantMembership{}, err
	}
	item.Tenant.CreatedAt = time.Unix(created, 0).UTC()
	return item, nil
}
