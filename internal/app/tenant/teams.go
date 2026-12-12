package tenant

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
)

// InviteTTL is how long a team invitation stays usable.
const InviteTTL = 7 * 24 * time.Hour

// Invite is a newly minted team invitation. Token is shown to the caller once
// and never stored or logged: only its SHA-256 hash reaches the database.
type Invite struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
}

// CreateTeam creates a team owned by the caller and returns it with the owner
// role.
func (s *Service) CreateTeam(ctx context.Context, user store.User, name string) (Tenant, error) {
	team, err := s.store.CreateTeam(ctx, name, user.ID, s.now())
	if err != nil {
		return Tenant{}, err
	}
	return Tenant{
		ID: team.ID, Name: team.Name, Kind: Kind(team.Kind),
		CreatedAt: team.CreatedAt, Role: Owner,
	}, nil
}

// RenameTeam renames a team for its owner or an admin. A personal tenant is
// reported as ErrNotFound and cannot be renamed through this path.
func (s *Service) RenameTeam(ctx context.Context, user store.User, tenantID int64, name string) (Tenant, error) {
	role, err := s.Authorize(ctx, user, tenantID, Admin)
	if err != nil {
		return Tenant{}, err
	}
	team, err := s.store.RenameTeam(ctx, tenantID, name)
	if err != nil {
		return Tenant{}, err
	}
	return Tenant{
		ID: team.ID, Name: team.Name, Kind: Kind(team.Kind),
		CreatedAt: team.CreatedAt, Role: role,
	}, nil
}

// DeleteTeam deletes a team on behalf of its owner. A personal tenant is
// reported as ErrNotFound and is never deleted.
func (s *Service) DeleteTeam(ctx context.Context, user store.User, tenantID int64) error {
	if _, err := s.Authorize(ctx, user, tenantID, Owner); err != nil {
		return err
	}
	return s.store.DeleteTeam(ctx, tenantID)
}

// Members returns a team's members to any member. A personal tenant has no
// members list here and is reported as ErrNotFound.
func (s *Service) Members(ctx context.Context, user store.User, tenantID int64) ([]store.TeamMember, error) {
	if _, err := s.Authorize(ctx, user, tenantID, Member); err != nil {
		return nil, err
	}
	return s.store.TeamMembers(ctx, tenantID)
}

// Invite mints a one-time invitation for a team on behalf of its owner or an
// admin. Only the token's hash is stored.
func (s *Service) Invite(ctx context.Context, user store.User, tenantID int64) (Invite, error) {
	if _, err := s.Authorize(ctx, user, tenantID, Admin); err != nil {
		return Invite{}, err
	}
	now := s.now().UTC()
	token, hash, err := newInviteToken()
	if err != nil {
		return Invite{}, err
	}
	expires := now.Add(InviteTTL)
	if err = s.store.CreateInvite(ctx, tenantID, user.ID, hash, now, expires); err != nil {
		return Invite{}, err
	}
	return Invite{Token: token, ExpiresAt: expires}, nil
}

// Accept consumes an invitation and adds the caller to the team as a member.
// An expired, used or unknown token is ErrNotFound; an existing member is
// store.ErrAlreadyMember and the invitation stays unused.
func (s *Service) Accept(ctx context.Context, user store.User, token string) (int64, error) {
	if token == "" {
		return 0, fmt.Errorf("%w: token is required", store.ErrInvalid)
	}
	return s.store.AcceptInvite(ctx, tokenHash(token), user.ID, s.now())
}

// RemoveMember removes one member from a team. Anyone may remove themselves
// except the owner; an owner may remove anyone else; an admin may remove
// members but neither the owner nor another admin.
func (s *Service) RemoveMember(ctx context.Context, user store.User, tenantID, targetID int64) error {
	caller, err := s.Authorize(ctx, user, tenantID, Member)
	if err != nil {
		return err
	}
	target, err := s.memberRole(ctx, tenantID, targetID)
	if err != nil {
		return err
	}
	if err = canRemove(caller, target, user.ID == targetID); err != nil {
		return err
	}
	return s.store.RemoveTeamMember(ctx, tenantID, targetID)
}

// SetRole changes a member's role. Only the owner may do it, and only to admin
// or member: the owner's own role cannot be changed here.
func (s *Service) SetRole(ctx context.Context, user store.User, tenantID, targetID int64, role Role) error {
	if _, err := s.Authorize(ctx, user, tenantID, Owner); err != nil {
		return err
	}
	if role != Admin && role != Member {
		return fmt.Errorf("%w: role must be admin or member", store.ErrInvalid)
	}
	return s.store.SetMemberRole(ctx, tenantID, targetID, string(role))
}

// Transfer hands ownership to another member, who must already belong to the
// team. Only the current owner may do it.
func (s *Service) Transfer(ctx context.Context, user store.User, tenantID, toUserID int64) error {
	if _, err := s.Authorize(ctx, user, tenantID, Owner); err != nil {
		return err
	}
	return s.store.TransferTeamOwnership(ctx, tenantID, user.ID, toUserID)
}

// memberRole returns a member's stored role, or ErrNotFound when they do not
// belong to the team.
func (s *Service) memberRole(ctx context.Context, tenantID, userID int64) (Role, error) {
	members, err := s.store.TeamMembers(ctx, tenantID)
	if err != nil {
		return "", err
	}
	for _, member := range members {
		if member.UserID == userID {
			return parseRole(member.Role)
		}
	}
	return "", ErrNotFound
}

// canRemove reports whether a caller with role caller may remove a target with
// role target, given whether the target is the caller themselves.
func canRemove(caller, target Role, self bool) error {
	if self {
		if target == Owner {
			return store.ErrLastOwner // the owner must transfer ownership first
		}
		return nil
	}
	if caller == Owner {
		return nil
	}
	if caller == Admin && target == Member {
		return nil
	}
	return ErrForbidden
}

// newInviteToken returns a 256-bit random token, URL-safe and unpadded, and the
// SHA-256 hash that is stored in its place.
func newInviteToken() (string, []byte, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", nil, fmt.Errorf("generate invite token: %w", err)
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	return token, tokenHash(token), nil
}

// tokenHash is the only form of an invite token that is ever persisted.
func tokenHash(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}
