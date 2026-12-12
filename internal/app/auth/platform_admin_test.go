package auth

import (
	"context"
	"testing"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
)

// signedInUser resolves the fake provider's identity to a stored user.
func (e *env) signedInUser() store.User {
	e.t.Helper()
	u, err := e.db.ResolveUser(context.Background(), e.idp.Issuer, e.idp.Subject, e.idp.Email, e.idp.Name, e.clock.Now())
	if err != nil {
		e.t.Fatal(err)
	}
	return u
}

func TestIsPlatformAdminReadsTheTable(t *testing.T) {
	e := newEnv(t)
	u := e.signedInUser()
	ctx := context.Background()

	if e.svc.IsPlatformAdmin(ctx, u) {
		t.Fatal("a user with no grant is a platform admin")
	}
	if err := e.db.GrantPlatformAdmin(ctx, u.ID, store.GrantedByCLI, e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	if !e.svc.IsPlatformAdmin(ctx, u) {
		t.Fatal("a granted user is not a platform admin")
	}
	if err := e.db.RevokePlatformAdmin(ctx, u.ID); err != nil {
		t.Fatal(err)
	}
	if e.svc.IsPlatformAdmin(ctx, u) {
		t.Fatal("a revoked user is still a platform admin")
	}
}

func TestIsPlatformAdminStillReadsTheLegacyFile(t *testing.T) {
	e := newEnv(t)
	u := e.signedInUser()
	e.svc.cfg.PlatformAdmins = map[string]struct{}{e.idp.Issuer + "|" + e.idp.Subject: {}}
	if !e.svc.IsPlatformAdmin(context.Background(), u) {
		t.Fatal("an identity in the platform-admins file is not a platform admin")
	}
	// Another subject under the same issuer is a different identity.
	other := u
	other.Subject = "someone-else"
	if e.svc.IsPlatformAdmin(context.Background(), other) {
		t.Fatal("a different subject is a platform admin")
	}
}

func TestAnyPlatformAdminSeesBothSources(t *testing.T) {
	e := newEnv(t)
	u := e.signedInUser()
	ctx := context.Background()

	if any, err := e.svc.AnyPlatformAdmin(ctx); err != nil || any {
		t.Fatalf("fresh instance = %v, %v, want no admins", any, err)
	}
	if err := e.db.GrantPlatformAdmin(ctx, u.ID, store.GrantedByBootstrap, e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	if any, err := e.svc.AnyPlatformAdmin(ctx); err != nil || !any {
		t.Fatalf("after a grant = %v, %v, want an admin", any, err)
	}

	// The file alone also counts, even with no grants.
	fileOnly := newEnv(t)
	fileOnly.svc.cfg.PlatformAdmins = map[string]struct{}{fileOnly.idp.Issuer + "|" + fileOnly.idp.Subject: {}}
	if any, err := fileOnly.svc.AnyPlatformAdmin(context.Background()); err != nil || !any {
		t.Fatalf("file only = %v, %v, want an admin", any, err)
	}
}

// IsPlatformAdmin must fail closed when the database cannot answer.
func TestIsPlatformAdminStoreFailureIsNotAnAdmin(t *testing.T) {
	e := newEnv(t)
	u := e.signedInUser()
	_ = e.db.Close()
	if e.svc.IsPlatformAdmin(context.Background(), u) {
		t.Fatal("a failing store made the user an admin")
	}
}
