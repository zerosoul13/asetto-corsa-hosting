package tenant

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
)

var fixedTime = time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)

// fakeTeams stands in for the store so the service's role and clock handling
// can be tested without a database. The embedded interface leaves every method
// the test does not exercise nil, so an unexpected call panics loudly.
type fakeTeams struct {
	Store

	role        string
	roleErr     error
	teamErr     error
	members     []store.TeamMember
	memberErr   error
	inviteCall  int
	storedHash  []byte
	inviteNow   time.Time
	inviteExp   time.Time
	removed     int64
	transferred [2]int64
}

func (f *fakeTeams) TenantRole(context.Context, int64, int64) (string, error) {
	return f.role, f.roleErr
}

func (f *fakeTeams) CreateTeam(_ context.Context, name string, _ int64, now time.Time) (store.Tenant, error) {
	if f.teamErr != nil {
		return store.Tenant{}, f.teamErr
	}
	return store.Tenant{ID: 7, Name: name, Kind: "team", CreatedAt: now}, nil
}

func (f *fakeTeams) RenameTeam(_ context.Context, id int64, name string) (store.Tenant, error) {
	if f.teamErr != nil {
		return store.Tenant{}, f.teamErr
	}
	return store.Tenant{ID: id, Name: name, Kind: "team"}, nil
}

func (f *fakeTeams) DeleteTeam(context.Context, int64) error { return f.teamErr }

func (f *fakeTeams) TeamMembers(context.Context, int64) ([]store.TeamMember, error) {
	return f.members, f.memberErr
}

func (f *fakeTeams) CreateInvite(_ context.Context, _, _ int64, hash []byte, now, expires time.Time) error {
	f.inviteCall++
	f.storedHash, f.inviteNow, f.inviteExp = hash, now, expires
	return f.teamErr
}

func (f *fakeTeams) AcceptInvite(_ context.Context, hash []byte, _ int64, _ time.Time) (int64, error) {
	f.storedHash = hash
	return 42, f.teamErr
}

func (f *fakeTeams) RemoveTeamMember(_ context.Context, _, userID int64) error {
	f.removed = userID
	return f.teamErr
}

func (f *fakeTeams) SetMemberRole(context.Context, int64, int64, string) error { return f.teamErr }

func (f *fakeTeams) TransferTeamOwnership(_ context.Context, _, from, to int64) error {
	f.transferred = [2]int64{from, to}
	return f.teamErr
}

func newFakeService(f *fakeTeams) *Service {
	return NewWithClock(f, func() time.Time { return fixedTime })
}

func TestCreateTeamServiceReturnsTheCallerAsOwner(t *testing.T) {
	f := &fakeTeams{}
	team, err := newFakeService(f).CreateTeam(context.Background(), store.User{ID: 3}, "Squad")
	if err != nil || team.Role != Owner || team.Kind != Team || team.ID != 7 || !team.CreatedAt.Equal(fixedTime) {
		t.Fatalf("team = %+v, %v", team, err)
	}
}

func TestRenameAndDeleteReportAMissingTeam(t *testing.T) {
	f := &fakeTeams{role: "owner", teamErr: store.ErrNotFound}
	svc := newFakeService(f)
	if _, err := svc.RenameTeam(context.Background(), store.User{ID: 1}, 5, "New"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("rename err = %v, want ErrNotFound", err)
	}
	if err := svc.DeleteTeam(context.Background(), store.User{ID: 1}, 5); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("delete err = %v, want ErrNotFound", err)
	}
}

func TestTeamActionsRequireTheRightRole(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name string
		role string
		call func(*Service) error
		want error
	}{
		{"member cannot rename", "member", func(s *Service) error {
			_, err := s.RenameTeam(ctx, store.User{ID: 1}, 5, "New")
			return err
		}, ErrForbidden},
		{"admin cannot delete", "admin", func(s *Service) error {
			return s.DeleteTeam(ctx, store.User{ID: 1}, 5)
		}, ErrForbidden},
		{"member cannot invite", "member", func(s *Service) error {
			_, err := s.Invite(ctx, store.User{ID: 1}, 5)
			return err
		}, ErrForbidden},
		{"member cannot transfer", "member", func(s *Service) error {
			return s.Transfer(ctx, store.User{ID: 1}, 5, 2)
		}, ErrForbidden},
		{"admin cannot set a role", "admin", func(s *Service) error {
			return s.SetRole(ctx, store.User{ID: 1}, 5, 2, Admin)
		}, ErrForbidden},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.call(newFakeService(&fakeTeams{role: tc.role})); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestInviteUsesTheInjectedClockAndStoresOnlyTheHash(t *testing.T) {
	f := &fakeTeams{role: "admin"}
	invite, err := newFakeService(f).Invite(context.Background(), store.User{ID: 5}, 9)
	if err != nil {
		t.Fatal(err)
	}
	if len(invite.Token) != 43 {
		t.Fatalf("token %q is %d characters, want 43", invite.Token, len(invite.Token))
	}
	if _, err = base64.RawURLEncoding.DecodeString(invite.Token); err != nil {
		t.Fatalf("token is not base64url: %v", err)
	}
	want := sha256.Sum256([]byte(invite.Token))
	if string(f.storedHash) != string(want[:]) {
		t.Fatal("the store received something other than the token's SHA-256")
	}
	if string(f.storedHash) == invite.Token {
		t.Fatal("the raw token reached the store")
	}
	if !f.inviteNow.Equal(fixedTime) || !invite.ExpiresAt.Equal(fixedTime.Add(InviteTTL)) {
		t.Fatalf("invite window = %v to %v, want %v to %v", f.inviteNow, invite.ExpiresAt, fixedTime, fixedTime.Add(InviteTTL))
	}
	if !f.inviteExp.Equal(invite.ExpiresAt) {
		t.Fatalf("stored expiry %v, returned %v", f.inviteExp, invite.ExpiresAt)
	}
}

func TestInviteStopsBeforeStoringWhenDenied(t *testing.T) {
	f := &fakeTeams{role: "member"}
	if _, err := newFakeService(f).Invite(context.Background(), store.User{ID: 5}, 9); !errors.Is(err, ErrForbidden) {
		t.Fatalf("err = %v, want ErrForbidden", err)
	}
	if f.inviteCall != 0 {
		t.Fatal("a denied invite still reached the store")
	}
}

func TestAcceptRejectsAnEmptyTokenAndHashesARealOne(t *testing.T) {
	f := &fakeTeams{}
	svc := newFakeService(f)
	if _, err := svc.Accept(context.Background(), store.User{ID: 5}, ""); !errors.Is(err, store.ErrInvalid) {
		t.Fatalf("empty token err = %v, want ErrInvalid", err)
	}
	if f.storedHash != nil {
		t.Fatal("an empty token reached the store")
	}
	teamID, err := svc.Accept(context.Background(), store.User{ID: 5}, "a-token")
	want := sha256.Sum256([]byte("a-token"))
	if err != nil || teamID != 42 || string(f.storedHash) != string(want[:]) {
		t.Fatalf("accept = %d, %v; hash %x", teamID, err, f.storedHash)
	}
}

func TestRemoveMemberAppliesTheRoleRules(t *testing.T) {
	ctx := context.Background()
	members := []store.TeamMember{
		{UserID: 1, Role: "owner"},
		{UserID: 2, Role: "admin"},
		{UserID: 3, Role: "member"},
		{UserID: 10, Role: "member"},
	}
	tests := []struct {
		name   string
		caller string
		target int64
		want   error
		remove bool
	}{
		{"owner removes an admin", "owner", 2, nil, true},
		{"owner removes a non-member", "owner", 99, store.ErrNotFound, false},
		{"admin removes a member", "admin", 3, nil, true},
		{"admin removes another admin", "admin", 2, ErrForbidden, false},
		{"admin removes the owner", "admin", 1, ErrForbidden, false},
		{"member removes themselves", "member", 10, nil, true},
		{"member removes another member", "member", 3, ErrForbidden, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeTeams{role: tc.caller, members: members}
			err := newFakeService(f).RemoveMember(ctx, store.User{ID: 10}, 5, tc.target)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if tc.remove && f.removed != tc.target {
				t.Fatalf("store removed %d, want %d", f.removed, tc.target)
			}
			if !tc.remove && f.removed != 0 {
				t.Fatalf("a refused removal still reached the store")
			}
		})
	}
}

// The owner's own row is the only owner row, so leaving means removing it; that
// must be refused until ownership is transferred.
func TestOwnerCannotLeaveTheTeam(t *testing.T) {
	f := &fakeTeams{
		role:    "owner",
		members: []store.TeamMember{{UserID: 1, Role: "owner"}, {UserID: 2, Role: "admin"}},
	}
	err := newFakeService(f).RemoveMember(context.Background(), store.User{ID: 1}, 5, 1)
	if !errors.Is(err, store.ErrLastOwner) {
		t.Fatalf("err = %v, want ErrLastOwner", err)
	}
	if f.removed != 0 {
		t.Fatal("the owner was removed from the store")
	}
}

func TestSetRoleRejectsRolesOtherThanAdminOrMember(t *testing.T) {
	ctx := context.Background()
	f := &fakeTeams{role: "owner"}
	svc := newFakeService(f)
	for _, role := range []Role{Owner, "", "root"} {
		if err := svc.SetRole(ctx, store.User{ID: 1}, 5, 2, role); !errors.Is(err, store.ErrInvalid) {
			t.Errorf("role %q: err = %v, want ErrInvalid", role, err)
		}
	}
	for _, role := range []Role{Admin, Member} {
		if err := svc.SetRole(ctx, store.User{ID: 1}, 5, 2, role); err != nil {
			t.Errorf("role %q: %v", role, err)
		}
	}
}

func TestTransferHandsOverFromTheCaller(t *testing.T) {
	f := &fakeTeams{role: "owner"}
	if err := newFakeService(f).Transfer(context.Background(), store.User{ID: 4}, 5, 6); err != nil {
		t.Fatal(err)
	}
	if f.transferred != [2]int64{4, 6} {
		t.Fatalf("transfer = %v, want from 4 to 6", f.transferred)
	}
}

func TestMembersStoreErrorsAndUnknownRolesSurface(t *testing.T) {
	ctx := context.Background()
	f := &fakeTeams{role: "owner", memberErr: store.ErrNotFound}
	if _, err := newFakeService(f).Members(ctx, store.User{ID: 1}, 5); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("members err = %v, want ErrNotFound", err)
	}
	// A role the schema should never hold is reported, not guessed at.
	bad := &fakeTeams{role: "owner", members: []store.TeamMember{{UserID: 2, Role: "overlord"}}}
	if err := newFakeService(bad).RemoveMember(ctx, store.User{ID: 1}, 5, 2); err == nil {
		t.Fatal("an unknown stored role was accepted")
	}
	if bad.removed != 0 {
		t.Fatal("a removal reached the store with an unknown role")
	}
}

func TestRemoveMemberPropagatesTheRosterError(t *testing.T) {
	f := &fakeTeams{role: "owner", memberErr: store.ErrNotFound}
	if err := newFakeService(f).RemoveMember(context.Background(), store.User{ID: 1}, 5, 2); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("err = %v, want the roster error", err)
	}
}

// Every token must be independent, so one leaked invite never reveals another.
func TestNewInviteTokensAreDistinct(t *testing.T) {
	seen := map[string]bool{}
	for range 16 {
		token, hash, err := newInviteToken()
		if err != nil {
			t.Fatal(err)
		}
		if seen[token] {
			t.Fatalf("token %q repeated", token)
		}
		seen[token] = true
		sum := sha256.Sum256([]byte(token))
		if string(hash) != string(sum[:]) {
			t.Fatal("hash is not the SHA-256 of the token")
		}
	}
}
