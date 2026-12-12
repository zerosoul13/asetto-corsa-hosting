// Package tenant provides tenant provisioning and database-backed membership
// authorization for appd.
package tenant

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
)

// Role is a membership role, ordered from most to least privileged.
type Role string

const (
	Owner  Role = "owner"
	Admin  Role = "admin"
	Member Role = "member"
)

// Kind identifies a personal or team tenant.
type Kind string

const (
	Personal Kind = "personal"
	Team     Kind = "team"
)

var (
	ErrForbidden = errors.New("tenant: insufficient role")
	ErrNotFound  = store.ErrNotFound
)

// Tenant is a tenant visible to the authenticated user, including their role.
type Tenant struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	Kind      Kind      `json:"kind"`
	CreatedAt time.Time `json:"created_at"`
	Role      Role      `json:"role"`
}

// Store is the persistence required by Service.
type Store interface {
	PersonalTenantExists(context.Context, int64) (bool, error)
	EnsurePersonalTenant(context.Context, store.User) error
	ListTenants(context.Context, int64) ([]store.TenantMembership, error)
	TenantForUser(context.Context, int64, int64) (store.TenantMembership, error)
	TenantRole(context.Context, int64, int64) (string, error)
	CreateTeam(context.Context, string, int64, time.Time) (store.Tenant, error)
	RenameTeam(context.Context, int64, string) (store.Tenant, error)
	DeleteTeam(context.Context, int64) error
	TeamMembers(context.Context, int64) ([]store.TeamMember, error)
	CreateInvite(context.Context, int64, int64, []byte, time.Time, time.Time) error
	AcceptInvite(context.Context, []byte, int64, time.Time) (int64, error)
	RemoveTeamMember(context.Context, int64, int64) error
	SetMemberRole(context.Context, int64, int64, string) error
	TransferTeamOwnership(context.Context, int64, int64, int64) error
}

// Service provisions personal tenants and authorizes membership.
type Service struct {
	store Store
	now   func() time.Time
}

// New returns a tenant service backed by st.
func New(st Store) *Service { return NewWithClock(st, time.Now) }

// NewWithClock returns a tenant service that reads the current time from now.
// Tests inject a clock so invitation expiry is deterministic.
func NewWithClock(st Store, now func() time.Time) *Service {
	return &Service{store: st, now: now}
}

// EnsurePersonal creates a personal tenant only when the user has none.
func (s *Service) EnsurePersonal(ctx context.Context, user store.User) error {
	exists, err := s.store.PersonalTenantExists(ctx, user.ID)
	if err != nil {
		return fmt.Errorf("check personal tenant: %w", err)
	}
	if exists {
		return nil
	}
	if err = s.store.EnsurePersonalTenant(ctx, user); err != nil {
		return fmt.Errorf("ensure personal tenant: %w", err)
	}
	return nil
}

// List returns only the caller's tenants and their stored roles.
func (s *Service) List(ctx context.Context, user store.User) ([]Tenant, error) {
	rows, err := s.store.ListTenants(ctx, user.ID)
	if err != nil {
		return nil, err
	}
	out := make([]Tenant, 0, len(rows))
	for _, row := range rows {
		role, err := parseRole(row.Role)
		if err != nil {
			return nil, err
		}
		out = append(out, Tenant{
			ID: row.Tenant.ID, Name: row.Tenant.Name, Kind: Kind(row.Tenant.Kind),
			CreatedAt: row.Tenant.CreatedAt, Role: role,
		})
	}
	return out, nil
}

// Get returns a tenant only if the caller is a member.
func (s *Service) Get(ctx context.Context, user store.User, tenantID int64) (Tenant, error) {
	row, err := s.store.TenantForUser(ctx, user.ID, tenantID)
	if err != nil {
		return Tenant{}, err
	}
	role, err := parseRole(row.Role)
	if err != nil {
		return Tenant{}, err
	}
	return Tenant{
		ID: row.Tenant.ID, Name: row.Tenant.Name, Kind: Kind(row.Tenant.Kind),
		CreatedAt: row.Tenant.CreatedAt, Role: role,
	}, nil
}

// Authorize checks the user's database-stored membership against minRole.
func (s *Service) Authorize(ctx context.Context, user store.User, tenantID int64, minRole Role) (Role, error) {
	if roleLevel(minRole) == 0 {
		return "", fmt.Errorf("invalid minimum role %q", minRole)
	}
	raw, err := s.store.TenantRole(ctx, user.ID, tenantID)
	if err != nil {
		return "", err
	}
	role, err := parseRole(raw)
	if err != nil {
		return "", err
	}
	if roleLevel(role) < roleLevel(minRole) {
		return "", ErrForbidden
	}
	return role, nil
}

func parseRole(raw string) (Role, error) {
	role := Role(raw)
	if roleLevel(role) == 0 {
		return "", fmt.Errorf("unknown tenant role %q", raw)
	}
	return role, nil
}

func roleLevel(role Role) int {
	switch role {
	case Owner:
		return 3
	case Admin:
		return 2
	case Member:
		return 1
	default:
		return 0
	}
}
