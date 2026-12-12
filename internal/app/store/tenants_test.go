package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func newUser(t *testing.T, s *Store, subject string) User {
	t.Helper()
	u, err := s.ResolveUser(context.Background(), "https://idp.test", subject, "", subject, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestEnsurePersonalTenantIsIdempotentAndOwned(t *testing.T) {
	ctx := context.Background()
	s := migrated(t)
	alice := newUser(t, s, "alice")
	if ok, err := s.PersonalTenantExists(ctx, alice.ID); err != nil || ok {
		t.Fatalf("before: exists = %v, %v; want false", ok, err)
	}
	for range 2 {
		if err := s.EnsurePersonalTenant(ctx, alice); err != nil {
			t.Fatal(err)
		}
	}
	if ok, err := s.PersonalTenantExists(ctx, alice.ID); err != nil || !ok {
		t.Fatalf("after: exists = %v, %v; want true", ok, err)
	}
	list, err := s.ListTenants(ctx, alice.ID)
	if err != nil || len(list) != 1 {
		t.Fatalf("ListTenants = %v, %v; want one tenant", list, err)
	}
	if m := list[0]; m.Role != "owner" || m.Tenant.Kind != "personal" || m.Tenant.CreatedAt.IsZero() {
		t.Fatalf("membership = %+v", m)
	}
	got, err := s.TenantForUser(ctx, alice.ID, list[0].Tenant.ID)
	if err != nil || got != list[0] {
		t.Fatalf("TenantForUser = %+v, %v; want %+v", got, err, list[0])
	}
	if role, err := s.TenantRole(ctx, alice.ID, list[0].Tenant.ID); err != nil || role != "owner" {
		t.Fatalf("TenantRole = %q, %v", role, err)
	}
}

// Another user's tenant is indistinguishable from one that does not exist.
func TestTenantReadsAreScopedToMembership(t *testing.T) {
	ctx := context.Background()
	s := migrated(t)
	alice, bob := newUser(t, s, "alice"), newUser(t, s, "bob")
	if err := s.EnsurePersonalTenant(ctx, alice); err != nil {
		t.Fatal(err)
	}
	list, _ := s.ListTenants(ctx, alice.ID)
	aliceTenant := list[0].Tenant.ID
	if bobs, err := s.ListTenants(ctx, bob.ID); err != nil || len(bobs) != 0 || bobs == nil {
		t.Fatalf("bob's list = %#v, %v; want empty, non-nil", bobs, err)
	}
	if _, err := s.TenantForUser(ctx, bob.ID, aliceTenant); !errors.Is(err, ErrNotFound) {
		t.Fatalf("TenantForUser(bob, alice's) err = %v, want ErrNotFound", err)
	}
	if _, err := s.TenantRole(ctx, bob.ID, aliceTenant); !errors.Is(err, ErrNotFound) {
		t.Fatalf("TenantRole(bob, alice's) err = %v, want ErrNotFound", err)
	}
	if _, err := s.TenantForUser(ctx, alice.ID, aliceTenant+1000); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing tenant err = %v, want ErrNotFound", err)
	}
}

// TenantExists answers regardless of membership: it is what admin enrollment
// uses to tell an unknown tenant (404) from a caller who may not see it.
func TestTenantExistsIgnoresMembership(t *testing.T) {
	ctx := context.Background()
	s := migrated(t)
	alice := newUser(t, s, "alice")
	if err := s.EnsurePersonalTenant(ctx, alice); err != nil {
		t.Fatal(err)
	}
	list, _ := s.ListTenants(ctx, alice.ID)
	aliceTenant := list[0].Tenant.ID
	if ok, err := s.TenantExists(ctx, aliceTenant); err != nil || !ok {
		t.Fatalf("existing tenant = %v, %v; want true", ok, err)
	}
	if ok, err := s.TenantExists(ctx, 99999); err != nil || ok {
		t.Fatalf("unknown tenant = %v, %v; want false", ok, err)
	}
}

func TestTenantExistsFailsWhenTheDatabaseIsClosed(t *testing.T) {
	s := migrated(t)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TenantExists(context.Background(), 1); err == nil {
		t.Fatal("TenantExists on a closed database succeeded")
	}
}

func TestEnsurePersonalTenantRefusesAMissingUser(t *testing.T) {
	ctx := context.Background()
	s := migrated(t)
	if err := s.EnsurePersonalTenant(ctx, User{}); err == nil {
		t.Fatal("zero user accepted")
	}
	// A user id with no users row breaks the foreign key: nothing is created.
	if err := s.EnsurePersonalTenant(ctx, User{ID: 9999}); err == nil {
		t.Fatal("unknown user accepted")
	}
	if n := count(t, s, `SELECT COUNT(*) FROM tenants`); n != 0 {
		t.Fatalf("tenants left behind: %d", n)
	}
}

// With the database gone, every tenant query fails loudly rather than
// reporting "no tenant", which a caller could mistake for "not a member".
func TestTenantQueriesFailWhenTheDatabaseIsClosed(t *testing.T) {
	ctx := context.Background()
	s := migrated(t)
	alice := newUser(t, s, "alice")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PersonalTenantExists(ctx, alice.ID); err == nil {
		t.Error("PersonalTenantExists succeeded")
	}
	if err := s.EnsurePersonalTenant(ctx, alice); err == nil {
		t.Error("EnsurePersonalTenant succeeded")
	}
	if _, err := s.ListTenants(ctx, alice.ID); err == nil {
		t.Error("ListTenants succeeded")
	}
	if _, err := s.TenantForUser(ctx, alice.ID, 1); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("TenantForUser err = %v, want a read error", err)
	}
	if _, err := s.TenantRole(ctx, alice.ID, 1); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("TenantRole err = %v, want a read error", err)
	}
}
