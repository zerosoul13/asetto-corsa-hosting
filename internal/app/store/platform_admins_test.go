package store

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"
)

// newAdminTestUser creates a user through the normal resolution path.
func newAdminTestUser(t *testing.T, s *Store, subject string) User {
	t.Helper()
	u, err := s.ResolveUser(context.Background(), "https://idp.example", subject, subject+"@example.com", "Driver "+subject, time.Now())
	if err != nil {
		t.Fatalf("resolve user %q: %v", subject, err)
	}
	return u
}

func migratedAdminStore(t *testing.T) *Store {
	t.Helper()
	s, _ := openTemp(t)
	if err := s.Migrate(context.Background()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return s
}

func TestPlatformAdminGrantRevokeAndList(t *testing.T) {
	ctx := context.Background()
	s := migratedAdminStore(t)
	alice := newAdminTestUser(t, s, "alice")
	bob := newAdminTestUser(t, s, "bob")
	now := time.Unix(1_800_000_000, 0).UTC()

	if err := s.GrantPlatformAdmin(ctx, bob.ID, GrantedByCLI, now); err != nil {
		t.Fatalf("grant bob: %v", err)
	}
	if err := s.GrantPlatformAdmin(ctx, alice.ID, GrantedByBootstrap, now.Add(time.Minute)); err != nil {
		t.Fatalf("grant alice: %v", err)
	}

	// Granting bob again keeps his first grant: one row, original time and source.
	if err := s.GrantPlatformAdmin(ctx, bob.ID, GrantedByCLI, now.Add(time.Hour)); err != nil {
		t.Fatalf("re-grant bob: %v", err)
	}

	admins, err := s.ListPlatformAdmins(ctx)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(admins) != 2 {
		t.Fatalf("admins = %+v, want 2", admins)
	}
	if admins[0].UserID != bob.ID || admins[0].GrantedBy != GrantedByCLI || !admins[0].GrantedAt.Equal(now) {
		t.Errorf("first admin = %+v, want bob's original grant", admins[0])
	}
	if admins[0].Name != "Driver bob" {
		t.Errorf("name = %q, want the display name", admins[0].Name)
	}
	if admins[1].UserID != alice.ID || admins[1].GrantedBy != GrantedByBootstrap {
		t.Errorf("second admin = %+v", admins[1])
	}

	if ok, err := s.PlatformAdminExists(ctx, bob.ID); err != nil || !ok {
		t.Fatalf("bob exists = %v, %v", ok, err)
	}
	if err := s.RevokePlatformAdmin(ctx, bob.ID); err != nil {
		t.Fatalf("revoke bob: %v", err)
	}
	if ok, err := s.PlatformAdminExists(ctx, bob.ID); err != nil || ok {
		t.Fatalf("bob after revoke = %v, %v", ok, err)
	}
	if err := s.RevokePlatformAdmin(ctx, bob.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second revoke = %v, want ErrNotFound", err)
	}
	if n, err := s.CountPlatformAdmins(ctx); err != nil || n != 1 {
		t.Fatalf("count = %d, %v, want 1", n, err)
	}
}

func TestGrantPlatformAdminRefusesUnknownUser(t *testing.T) {
	s := migratedAdminStore(t)
	err := s.GrantPlatformAdmin(context.Background(), 9999, GrantedByCLI, time.Now())
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("grant to an unknown user = %v, want ErrNotFound", err)
	}
	if n, _ := s.CountPlatformAdmins(context.Background()); n != 0 {
		t.Fatalf("a refused grant left %d rows", n)
	}
}

func TestGrantPlatformAdminValidatesInput(t *testing.T) {
	s := migratedAdminStore(t)
	u := newAdminTestUser(t, s, "alice")
	for name, err := range map[string]error{
		"zero id":      s.GrantPlatformAdmin(context.Background(), 0, GrantedByCLI, time.Now()),
		"empty source": s.GrantPlatformAdmin(context.Background(), u.ID, "", time.Now()),
	} {
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
}

// bootstrapHashForTest stands in for the SHA-256 of a minted token.
func bootstrapHashForTest(b byte) []byte { return bytes.Repeat([]byte{b}, 32) }

func TestBootstrapTokenStoresOnlyTheHashAndIsSingleUse(t *testing.T) {
	ctx := context.Background()
	s := migratedAdminStore(t)
	u := newAdminTestUser(t, s, "alice")
	now := time.Unix(1_800_000_000, 0)
	hash := bootstrapHashForTest(1)

	if err := s.CreateBootstrapToken(ctx, hash, now, now.Add(24*time.Hour)); err != nil {
		t.Fatalf("create token: %v", err)
	}

	// Exactly the hash is stored, never the token.
	var stored []byte
	if err := s.db.QueryRowContext(ctx, `SELECT token_hash FROM bootstrap_tokens`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(stored, hash) {
		t.Fatalf("stored %x, want the hash %x", stored, hash)
	}

	if err := s.ConsumeBootstrapToken(ctx, hash, u.ID, now.Add(time.Minute)); err != nil {
		t.Fatalf("consume: %v", err)
	}
	if ok, err := s.PlatformAdminExists(ctx, u.ID); err != nil || !ok {
		t.Fatalf("user after redemption = %v, %v, want an admin", ok, err)
	}
	if err := s.ConsumeBootstrapToken(ctx, hash, u.ID, now.Add(2*time.Minute)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second consume = %v, want ErrNotFound (single use)", err)
	}
	var usedAt *int64
	if err := s.db.QueryRowContext(ctx, `SELECT used_at FROM bootstrap_tokens WHERE token_hash = ?`, hash).Scan(&usedAt); err != nil {
		t.Fatal(err)
	}
	if usedAt == nil {
		t.Fatal("the token was not marked used")
	}
}

func TestBootstrapTokenRefusesWrongAndExpiredTokens(t *testing.T) {
	ctx := context.Background()
	s := migratedAdminStore(t)
	u := newAdminTestUser(t, s, "alice")
	now := time.Unix(1_800_000_000, 0)
	hash := bootstrapHashForTest(2)

	if err := s.CreateBootstrapToken(ctx, hash, now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := s.ConsumeBootstrapToken(ctx, bootstrapHashForTest(9), u.ID, now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("wrong token = %v, want ErrNotFound", err)
	}
	if err := s.ConsumeBootstrapToken(ctx, hash, u.ID, now.Add(2*time.Hour)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired token = %v, want ErrNotFound", err)
	}
	if ok, _ := s.PlatformAdminExists(ctx, u.ID); ok {
		t.Fatal("a refused redemption granted admin")
	}
}

func TestCreateBootstrapTokenReplacesTheUnusedOlderToken(t *testing.T) {
	ctx := context.Background()
	s := migratedAdminStore(t)
	u := newAdminTestUser(t, s, "alice")
	now := time.Unix(1_800_000_000, 0)
	first, second := bootstrapHashForTest(3), bootstrapHashForTest(4)

	if err := s.CreateBootstrapToken(ctx, first, now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateBootstrapToken(ctx, second, now.Add(time.Minute), now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := s.ConsumeBootstrapToken(ctx, first, u.ID, now.Add(2*time.Minute)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("older token = %v, want ErrNotFound after replacement", err)
	}
	if err := s.ConsumeBootstrapToken(ctx, second, u.ID, now.Add(2*time.Minute)); err != nil {
		t.Fatalf("newest token: %v", err)
	}
}

func TestCountPlatformAdminsIgnoresTheLegacyFile(t *testing.T) {
	// The count is the database's, which the bootstrap check combines with the
	// file separately in appd. With no rows it is zero even if a file exists.
	s := migratedAdminStore(t)
	if n, err := s.CountPlatformAdmins(context.Background()); err != nil || n != 0 {
		t.Fatalf("fresh count = %d, %v", n, err)
	}
}

func TestBootstrapTokenLiveMatchesOnlyAnUnusedUnexpiredToken(t *testing.T) {
	st := migrated(t)
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	hash := BootstrapTokenHash("live-token")
	if err := st.CreateBootstrapToken(t.Context(), hash, now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		hash []byte
		at   time.Time
		want bool
	}{
		"live":    {hash, now, true},
		"wrong":   {BootstrapTokenHash("other"), now, false},
		"expired": {hash, now.Add(2 * time.Hour), false},
	} {
		got, err := st.BootstrapTokenLive(t.Context(), tc.hash, tc.at)
		if err != nil || got != tc.want {
			t.Errorf("%s: live = %v, %v; want %v", name, got, err, tc.want)
		}
	}
}
