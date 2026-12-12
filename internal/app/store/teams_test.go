package store

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

var (
	teamTestTime = time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	inviteSeq    int
)

// newTeam creates a team owned by owner and returns its id.
func newTeam(t *testing.T, s *Store, name string, owner User) int64 {
	t.Helper()
	team, err := s.CreateTeam(context.Background(), name, owner.ID, teamTestTime)
	if err != nil {
		t.Fatalf("CreateTeam: %v", err)
	}
	return team.ID
}

// addMember joins userID to tenantID as a member through an invite, so the
// membership path under test is the real one. Every invite gets a unique token
// because token_hash is unique across the table.
func addMember(t *testing.T, s *Store, tenantID, userID int64) {
	t.Helper()
	inviteSeq++
	token := []byte(fmt.Sprintf("invite-%d", inviteSeq))
	hash := sha256.Sum256(token)
	if err := s.CreateInvite(context.Background(), tenantID, userID, hash[:], teamTestTime, teamTestTime.Add(time.Hour)); err != nil {
		t.Fatalf("CreateInvite: %v", err)
	}
	if _, err := s.AcceptInvite(context.Background(), hash[:], userID, teamTestTime); err != nil {
		t.Fatalf("AcceptInvite: %v", err)
	}
}

func TestCreateTeamMakesTheCallerOwner(t *testing.T) {
	ctx := context.Background()
	s := migrated(t)
	alice := newUser(t, s, "alice")
	team, err := s.CreateTeam(ctx, "  Friday Squad  ", alice.ID, teamTestTime)
	if err != nil {
		t.Fatal(err)
	}
	if team.Name != "Friday Squad" || team.Kind != "team" || team.ID == 0 || team.CreatedAt.IsZero() {
		t.Fatalf("team = %+v", team)
	}
	list, err := s.ListTenants(ctx, alice.ID)
	if err != nil || len(list) != 1 {
		t.Fatalf("ListTenants = %+v, %v", list, err)
	}
	if list[0].Tenant.Kind != "team" || list[0].Role != "owner" {
		t.Fatalf("membership = %+v, want team with owner role", list[0])
	}
	if role, err := s.TenantRole(ctx, alice.ID, team.ID); err != nil || role != "owner" {
		t.Fatalf("TenantRole = %q, %v", role, err)
	}
}

func TestCreateTeamValidatesTheName(t *testing.T) {
	ctx := context.Background()
	s := migrated(t)
	alice := newUser(t, s, "alice")
	for _, bad := range []string{"", "   ", strings.Repeat("a", 65), " " + strings.Repeat(" ", 70)} {
		if _, err := s.CreateTeam(ctx, bad, alice.ID, teamTestTime); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: err = %v, want ErrInvalid", bad, err)
		}
	}
	for _, ok := range []string{"A", strings.Repeat("a", 64), strings.Repeat("é", 64)} {
		if _, err := s.CreateTeam(ctx, ok, alice.ID, teamTestTime); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	if err := ValidateTeamName("ok"); err != nil {
		t.Errorf("ValidateTeamName(ok) = %v", err)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM tenants`); n != 3 {
		t.Fatalf("teams created = %d, want 3", n)
	}
}

func TestRenameTeamNeverTouchesAPersonalTenant(t *testing.T) {
	ctx := context.Background()
	s := migrated(t)
	alice, bob := newUser(t, s, "alice"), newUser(t, s, "bob")
	if err := s.EnsurePersonalTenant(ctx, alice); err != nil {
		t.Fatal(err)
	}
	personal, err := s.TenantForUser(ctx, alice.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, renameErr := s.RenameTeam(ctx, personal.Tenant.ID, "Mine"); !errors.Is(renameErr, ErrNotFound) {
		t.Fatalf("rename personal err = %v, want ErrNotFound", renameErr)
	}
	if got, getErr := s.TenantForUser(ctx, alice.ID, personal.Tenant.ID); getErr != nil || got.Tenant.Name != "Personal" {
		t.Fatalf("personal tenant changed: %+v, %v", got, getErr)
	}
	team := newTeam(t, s, "Old", bob)
	renamed, err := s.RenameTeam(ctx, team, " New ")
	if err != nil || renamed.Name != "New" || renamed.Kind != "team" || renamed.ID != team {
		t.Fatalf("rename = %+v, %v", renamed, err)
	}
	if _, err = s.RenameTeam(ctx, team, ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty rename err = %v, want ErrInvalid", err)
	}
	if _, err = s.RenameTeam(ctx, 9999, "Ghost"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown team err = %v, want ErrNotFound", err)
	}
}

func TestDeleteTeamRemovesMembershipsAndInvites(t *testing.T) {
	ctx := context.Background()
	s := migrated(t)
	alice, bob := newUser(t, s, "alice"), newUser(t, s, "bob")
	if err := s.EnsurePersonalTenant(ctx, alice); err != nil {
		t.Fatal(err)
	}
	personal, err := s.TenantForUser(ctx, alice.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	team := newTeam(t, s, "Doomed", bob)
	addMember(t, s, team, alice.ID)
	hash := sha256.Sum256([]byte("pending-invite"))
	if err = s.CreateInvite(ctx, team, bob.ID, hash[:], teamTestTime, teamTestTime.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	if err = s.DeleteTeam(ctx, personal.Tenant.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete personal err = %v, want ErrNotFound", err)
	}
	if _, err = s.TenantForUser(ctx, alice.ID, personal.Tenant.ID); err != nil {
		t.Fatalf("personal tenant was deleted: %v", err)
	}
	if err = s.DeleteTeam(ctx, team); err != nil {
		t.Fatalf("delete team: %v", err)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM memberships WHERE tenant_id = ?`, team); n != 0 {
		t.Errorf("memberships left = %d", n)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM team_invites WHERE tenant_id = ?`, team); n != 0 {
		t.Errorf("invites left = %d", n)
	}
	if err = s.DeleteTeam(ctx, team); !errors.Is(err, ErrNotFound) {
		t.Errorf("second delete err = %v, want ErrNotFound", err)
	}
}

func TestTeamMembersReturnsRolesAndRefusesAPersonalTenant(t *testing.T) {
	ctx := context.Background()
	s := migrated(t)
	alice, bob := newUser(t, s, "alice"), newUser(t, s, "bob")
	if err := s.EnsurePersonalTenant(ctx, alice); err != nil {
		t.Fatal(err)
	}
	personal, err := s.TenantForUser(ctx, alice.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.TeamMembers(ctx, personal.Tenant.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("members of a personal tenant err = %v, want ErrNotFound", err)
	}
	if _, err = s.TeamMembers(ctx, 9999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("members of an unknown tenant err = %v, want ErrNotFound", err)
	}
	team := newTeam(t, s, "Squad", alice)
	addMember(t, s, team, bob.ID)
	members, err := s.TeamMembers(ctx, team)
	if err != nil || len(members) != 2 {
		t.Fatalf("members = %+v, %v", members, err)
	}
	byID := map[int64]TeamMember{}
	for _, m := range members {
		byID[m.UserID] = m
	}
	if byID[alice.ID].Role != "owner" || byID[bob.ID].Role != "member" || byID[bob.ID].Name != "bob" {
		t.Fatalf("members = %+v", members)
	}
	empty := newTeam(t, s, "Empty", alice)
	list, err := s.TeamMembers(ctx, empty)
	if err != nil || list == nil || len(list) != 1 {
		t.Fatalf("empty team members = %#v, %v (want the owner only, non-nil)", list, err)
	}
}

func TestAcceptInviteIsSingleUseAndRejectsExpiry(t *testing.T) {
	ctx := context.Background()
	s := migrated(t)
	alice, bob, carol := newUser(t, s, "alice"), newUser(t, s, "bob"), newUser(t, s, "carol")
	team := newTeam(t, s, "Squad", alice)

	hash := sha256.Sum256([]byte("token-bob"))
	if err := s.CreateInvite(ctx, team, alice.ID, hash[:], teamTestTime, teamTestTime.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	joined, err := s.AcceptInvite(ctx, hash[:], bob.ID, teamTestTime)
	if err != nil || joined != team {
		t.Fatalf("first accept = %d, %v", joined, err)
	}
	if _, err = s.AcceptInvite(ctx, hash[:], bob.ID, teamTestTime); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second accept err = %v, want ErrNotFound", err)
	}
	if _, err = s.AcceptInvite(ctx, hash[:], carol.ID, teamTestTime); !errors.Is(err, ErrNotFound) {
		t.Fatalf("used token for another user err = %v, want ErrNotFound", err)
	}
	// Already a member through a fresh invite.
	fresh := sha256.Sum256([]byte("token-bob-again"))
	if err = s.CreateInvite(ctx, team, alice.ID, fresh[:], teamTestTime, teamTestTime.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err = s.AcceptInvite(ctx, fresh[:], bob.ID, teamTestTime); !errors.Is(err, ErrAlreadyMember) {
		t.Fatalf("rejoin err = %v, want ErrAlreadyMember", err)
	}
	// The refused join leaves the fresh invite unused, so it still works for carol.
	if _, err = s.AcceptInvite(ctx, fresh[:], carol.ID, teamTestTime); err != nil {
		t.Fatalf("invite spent by a refused join: %v", err)
	}
	// Expiry and unknown tokens are the same 404.
	expired := sha256.Sum256([]byte("token-expired"))
	if err = s.CreateInvite(ctx, team, alice.ID, expired[:], teamTestTime, teamTestTime.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err = s.AcceptInvite(ctx, expired[:], bob.ID, teamTestTime.Add(2*time.Hour)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired err = %v, want ErrNotFound", err)
	}
	if _, err = s.AcceptInvite(ctx, sha256.New().Sum(nil), bob.ID, teamTestTime); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown err = %v, want ErrNotFound", err)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM memberships WHERE tenant_id = ?`, team); n != 3 {
		t.Fatalf("members = %d, want owner plus bob plus carol", n)
	}
}

func TestCreateInviteRefusesAPersonalTenant(t *testing.T) {
	ctx := context.Background()
	s := migrated(t)
	alice := newUser(t, s, "alice")
	if err := s.EnsurePersonalTenant(ctx, alice); err != nil {
		t.Fatal(err)
	}
	personal, err := s.TenantForUser(ctx, alice.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256([]byte("token"))
	if err = s.CreateInvite(ctx, personal.Tenant.ID, alice.ID, hash[:], teamTestTime, teamTestTime.Add(time.Hour)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("invite to a personal tenant err = %v, want ErrNotFound", err)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM team_invites`); n != 0 {
		t.Fatalf("invites = %d, want none", n)
	}
}

func TestRemoveTeamMemberProtectsTheOwner(t *testing.T) {
	ctx := context.Background()
	s := migrated(t)
	alice, bob, carol := newUser(t, s, "alice"), newUser(t, s, "bob"), newUser(t, s, "carol")
	if err := s.EnsurePersonalTenant(ctx, alice); err != nil {
		t.Fatal(err)
	}
	personal, err := s.TenantForUser(ctx, alice.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	team := newTeam(t, s, "Squad", alice)
	addMember(t, s, team, bob.ID)

	if err = s.RemoveTeamMember(ctx, personal.Tenant.ID, alice.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("remove from a personal tenant err = %v, want ErrNotFound", err)
	}
	if err = s.RemoveTeamMember(ctx, team, alice.ID); !errors.Is(err, ErrLastOwner) {
		t.Fatalf("remove the owner err = %v, want ErrLastOwner", err)
	}
	if err = s.RemoveTeamMember(ctx, team, carol.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("remove a non-member err = %v, want ErrNotFound", err)
	}
	if err = s.RemoveTeamMember(ctx, team, bob.ID); err != nil {
		t.Fatalf("remove a member: %v", err)
	}
	if _, err = s.TenantRole(ctx, bob.ID, team); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob still a member: %v", err)
	}
	if err = s.RemoveTeamMember(ctx, 9999, bob.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown team err = %v, want ErrNotFound", err)
	}
}

func TestSetMemberRoleOnlyChangesNonOwners(t *testing.T) {
	ctx := context.Background()
	s := migrated(t)
	alice, bob, carol := newUser(t, s, "alice"), newUser(t, s, "bob"), newUser(t, s, "carol")
	team := newTeam(t, s, "Squad", alice)
	addMember(t, s, team, bob.ID)

	if err := s.SetMemberRole(ctx, team, bob.ID, "admin"); err != nil {
		t.Fatalf("promote: %v", err)
	}
	if role, err := s.TenantRole(ctx, bob.ID, team); err != nil || role != "admin" {
		t.Fatalf("role = %q, %v", role, err)
	}
	if err := s.SetMemberRole(ctx, team, bob.ID, "member"); err != nil {
		t.Fatalf("demote: %v", err)
	}
	for name, role := range map[string]string{"owner": "owner", "bogus": "superuser", "empty": ""} {
		if err := s.SetMemberRole(ctx, team, bob.ID, role); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
	if err := s.SetMemberRole(ctx, team, alice.ID, "admin"); !errors.Is(err, ErrLastOwner) {
		t.Fatalf("demote the owner err = %v, want ErrLastOwner", err)
	}
	if err := s.SetMemberRole(ctx, team, carol.ID, "admin"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("promote a non-member err = %v, want ErrNotFound", err)
	}
	if err := s.SetMemberRole(ctx, 9999, bob.ID, "admin"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown team err = %v, want ErrNotFound", err)
	}
}

func TestTransferTeamOwnershipSwapsRolesAtomically(t *testing.T) {
	ctx := context.Background()
	s := migrated(t)
	alice, bob, carol := newUser(t, s, "alice"), newUser(t, s, "bob"), newUser(t, s, "carol")
	team := newTeam(t, s, "Squad", alice)
	addMember(t, s, team, bob.ID)

	if err := s.TransferTeamOwnership(ctx, team, alice.ID, alice.ID); !errors.Is(err, ErrInvalid) {
		t.Fatalf("transfer to self err = %v, want ErrInvalid", err)
	}
	if err := s.TransferTeamOwnership(ctx, team, alice.ID, carol.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("transfer to a non-member err = %v, want ErrNotFound", err)
	}
	if err := s.TransferTeamOwnership(ctx, team, bob.ID, alice.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("transfer by a non-owner err = %v, want ErrNotFound", err)
	}
	// The failed transfers changed nothing.
	if role, _ := s.TenantRole(ctx, alice.ID, team); role != "owner" {
		t.Fatalf("alice's role after failed transfers = %q, want owner", role)
	}
	if role, _ := s.TenantRole(ctx, carol.ID, team); role != "" {
		t.Fatalf("carol joined a team through a failed transfer: %q", role)
	}

	if err := s.TransferTeamOwnership(ctx, team, alice.ID, bob.ID); err != nil {
		t.Fatalf("transfer: %v", err)
	}
	if role, _ := s.TenantRole(ctx, alice.ID, team); role != "admin" {
		t.Errorf("old owner role = %q, want admin", role)
	}
	if role, _ := s.TenantRole(ctx, bob.ID, team); role != "owner" {
		t.Errorf("new owner role = %q, want owner", role)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM memberships WHERE tenant_id = ? AND role = 'owner'`, team); n != 1 {
		t.Fatalf("owner rows = %d, want exactly 1", n)
	}
	if err := s.TransferTeamOwnership(ctx, 9999, alice.ID, bob.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown team err = %v, want ErrNotFound", err)
	}
}

// With the database gone, every team query fails loudly rather than reporting
// "no such team", which a caller could mistake for "not a member".
func TestTeamQueriesFailWhenTheDatabaseIsClosed(t *testing.T) {
	ctx := context.Background()
	s := migrated(t)
	alice, bob := newUser(t, s, "alice"), newUser(t, s, "bob")
	team := newTeam(t, s, "Squad", alice)
	addMember(t, s, team, bob.ID)
	hash := sha256.Sum256([]byte("token"))
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	now := teamTestTime
	if _, err := s.CreateTeam(ctx, "Nope", alice.ID, now); err == nil {
		t.Error("CreateTeam succeeded")
	}
	if _, err := s.RenameTeam(ctx, team, "Nope"); err == nil {
		t.Error("RenameTeam succeeded")
	}
	if err := s.DeleteTeam(ctx, team); err == nil {
		t.Error("DeleteTeam succeeded")
	}
	if _, err := s.TeamMembers(ctx, team); err == nil {
		t.Error("TeamMembers succeeded")
	}
	if err := s.CreateInvite(ctx, team, alice.ID, hash[:], now, now.Add(time.Hour)); err == nil {
		t.Error("CreateInvite succeeded")
	}
	if _, err := s.AcceptInvite(ctx, hash[:], bob.ID, now); err == nil {
		t.Error("AcceptInvite succeeded")
	}
	if err := s.RemoveTeamMember(ctx, team, bob.ID); err == nil {
		t.Error("RemoveTeamMember succeeded")
	}
	if err := s.SetMemberRole(ctx, team, bob.ID, "admin"); err == nil {
		t.Error("SetMemberRole succeeded")
	}
	if err := s.TransferTeamOwnership(ctx, team, alice.ID, bob.ID); err == nil {
		t.Error("TransferTeamOwnership succeeded")
	}
}

// A roster shows every role below the owner: exactly one owner, one admin and
// one member.
func TestTeamRosterShowsEveryRole(t *testing.T) {
	ctx := context.Background()
	s := migrated(t)
	alice, bob, carol := newUser(t, s, "alice"), newUser(t, s, "bob"), newUser(t, s, "carol")
	team := newTeam(t, s, "Squad", alice)
	addMember(t, s, team, bob.ID)
	addMember(t, s, team, carol.ID)
	if err := s.SetMemberRole(ctx, team, bob.ID, "admin"); err != nil {
		t.Fatal(err)
	}
	members, err := s.TeamMembers(ctx, team)
	if err != nil || len(members) != 3 {
		t.Fatalf("members = %+v, %v", members, err)
	}
	byID := map[int64]string{}
	for _, m := range members {
		byID[m.UserID] = m.Role
	}
	if byID[alice.ID] != "owner" || byID[bob.ID] != "admin" || byID[carol.ID] != "member" {
		t.Fatalf("roles = %v", byID)
	}
}

// Joining a team as an unknown user fails as a foreign-key error, not a silent
// success, and the failed join leaves the invite unused.
func TestAcceptInviteRefusesAnUnknownUser(t *testing.T) {
	ctx := context.Background()
	s := migrated(t)
	alice := newUser(t, s, "alice")
	team := newTeam(t, s, "Squad", alice)
	hash := sha256.Sum256([]byte("ghost-invite"))
	if err := s.CreateInvite(ctx, team, alice.ID, hash[:], teamTestTime, teamTestTime.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AcceptInvite(ctx, hash[:], 9999, teamTestTime); err == nil {
		t.Fatal("an unknown user joined a team")
	}
	if n := count(t, s, `SELECT COUNT(*) FROM team_invites WHERE used_at IS NULL`); n != 1 {
		t.Fatalf("unused invites = %d, want 1", n)
	}
}

// The owner insert is inside the transaction: an unknown owner leaves no team
// row behind.
func TestCreateTeamRefusesAnUnknownOwner(t *testing.T) {
	ctx := context.Background()
	s := migrated(t)
	if _, err := s.CreateTeam(ctx, "Ghosts", 9999, teamTestTime); err == nil {
		t.Fatal("a team owned by an unknown user was created")
	}
	if n := count(t, s, `SELECT COUNT(*) FROM tenants`); n != 0 {
		t.Fatalf("tenants left behind = %d, want 0", n)
	}
	if n := count(t, s, `SELECT COUNT(*) FROM memberships`); n != 0 {
		t.Fatalf("memberships left behind = %d, want 0", n)
	}
}

// The schema itself keeps one owner per team, and only the owner role is
// unique: several admins and members coexist.
func TestMembershipSchemaAllowsOneOwner(t *testing.T) {
	ctx := context.Background()
	s := migrated(t)
	alice, bob := newUser(t, s, "alice"), newUser(t, s, "bob")
	team := newTeam(t, s, "Squad", alice)
	addMember(t, s, team, bob.ID)
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO memberships (tenant_id, user_id, role) VALUES (?, ?, 'owner')`, team, bob.ID); err == nil {
		t.Fatal("a second owner was accepted")
	}
	if _, err := s.db.ExecContext(ctx,
		`UPDATE memberships SET role = 'owner' WHERE tenant_id = ? AND user_id = ?`, team, bob.ID); err == nil {
		t.Fatal("promoting a second owner was accepted")
	}
}
