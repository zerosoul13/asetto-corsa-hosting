package main

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
)

// bootstrapConfig is sign-in turned on far enough for the bootstrap check.
func bootstrapConfig(publicURL string) config {
	return config{oidc: oidcSettings{issuer: "https://idp.example", publicURL: publicURL}}
}

// printBootstrapToken runs the startup mint and returns the printed output.
func printBootstrapToken(t *testing.T, db *store.Store, cfg config) string {
	t.Helper()
	log, _ := newTestLogger(io.Discard)
	var out bytes.Buffer
	if err := maybePrintBootstrapToken(context.Background(), log, db, cfg, &out); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

// tokenBetween returns the text after prefix and before the next newline.
func tokenBetween(s, prefix string) string {
	_, rest, ok := strings.Cut(s, prefix)
	if !ok {
		return ""
	}
	token, _, _ := strings.Cut(rest, "\n")
	return token
}

func TestBootstrapTokenIsPrintedOnceAndStoredOnlyAsItsHash(t *testing.T) {
	ctx := context.Background()
	db := openMigrated(t)
	u, err := db.ResolveUser(ctx, "https://idp.example", "alice", "alice@example.com", "Alice", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	logs := &syncBuffer{}
	log, _ := newTestLogger(logs)
	var out bytes.Buffer

	if err = maybePrintBootstrapToken(ctx, log, db, bootstrapConfig("https://appd.example/"), &out); err != nil {
		t.Fatal(err)
	}

	printed := out.String()
	if !strings.Contains(printed, "Redeem it at: https://appd.example/portal/bootstrap") {
		t.Fatalf("output does not name the redemption URL:\n%s", printed)
	}
	token := tokenBetween(printed, "valid for 24h0m0s): ")
	if len(token) < 40 || strings.ContainsAny(token, " ="+"abcdefghijklmnopqrstuvwxyz") {
		t.Fatalf("token %q does not look like unpadded base32", token)
	}

	// The token itself never reaches the log, which names only the URL.
	if strings.Contains(logs.String(), token) {
		t.Fatalf("the token leaked into the log:\n%s", logs.String())
	}
	if !strings.Contains(logs.String(), "bootstrap token") || !strings.Contains(logs.String(), "/portal/bootstrap") {
		t.Errorf("the log does not explain the bootstrap token:\n%s", logs.String())
	}

	// The printed token redeems, so the stored hash is exactly its SHA-256 and
	// the raw token was never what was stored.
	if err = db.ConsumeBootstrapToken(ctx, store.BootstrapTokenHash(token), u.ID, time.Now()); err != nil {
		t.Fatalf("the printed token does not redeem: %v", err)
	}
	// A different token does not, which the already-used token also shows.
	if err = db.ConsumeBootstrapToken(ctx, store.BootstrapTokenHash("not-the-token"), u.ID, time.Now()); err == nil {
		t.Fatal("an unrelated token redeemed")
	}
}

func TestBootstrapTokenIsNotMintedWhenAnAdminExists(t *testing.T) {
	ctx := context.Background()
	db := openMigrated(t)
	u, err := db.ResolveUser(ctx, "https://idp.example", "alice", "", "Alice", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err = db.GrantPlatformAdmin(ctx, u.ID, store.GrantedByCLI, time.Now()); err != nil {
		t.Fatal(err)
	}
	if out := printBootstrapToken(t, db, bootstrapConfig("https://appd.example")); out != "" {
		t.Fatalf("a token was printed with an admin already present: %q", out)
	}
}

func TestBootstrapTokenIsNotMintedWithTheLegacyFile(t *testing.T) {
	db := openMigrated(t)
	cfg := bootstrapConfig("https://appd.example")
	cfg.adminIdentities = map[string]struct{}{"https://idp.example|alice": {}}
	if out := printBootstrapToken(t, db, cfg); out != "" {
		t.Fatalf("a token was printed while the platform-admins file lists an admin: %q", out)
	}
}

func TestBootstrapTokenIsNotMintedWithoutSignIn(t *testing.T) {
	// Without sign-in there is no portal to redeem a token at.
	if out := printBootstrapToken(t, openMigrated(t), config{}); out != "" {
		t.Fatalf("a token was printed with sign-in off: %q", out)
	}
}

func TestPrintingTwiceKeepsOnlyTheNewestToken(t *testing.T) {
	ctx := context.Background()
	db := openMigrated(t)
	u, err := db.ResolveUser(ctx, "https://idp.example", "alice", "", "Alice", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	cfg := bootstrapConfig("https://appd.example")
	first := tokenBetween(printBootstrapToken(t, db, cfg), "valid for 24h0m0s): ")
	second := tokenBetween(printBootstrapToken(t, db, cfg), "valid for 24h0m0s): ")
	if first == "" || second == "" || first == second {
		t.Fatalf("tokens %q and %q", first, second)
	}
	if err = db.ConsumeBootstrapToken(ctx, store.BootstrapTokenHash(first), u.ID, time.Now()); err == nil {
		t.Fatal("the replaced token still redeems")
	}
	if err = db.ConsumeBootstrapToken(ctx, store.BootstrapTokenHash(second), u.ID, time.Now()); err != nil {
		t.Fatalf("the newest token does not redeem: %v", err)
	}
}

func TestAdminCommandIsWiredIntoRun(t *testing.T) {
	// "appd admin list" reaches the admin command rather than "unknown command".
	log, level := newTestLogger(io.Discard)
	err := run(context.Background(), log, level, []string{"admin", "list"}, io.Discard)
	if err == nil {
		t.Fatal("admin list without -db succeeded")
	}
	if strings.Contains(err.Error(), "unknown command") || !strings.Contains(err.Error(), "-db") {
		t.Fatalf("run(admin list) = %v, want the admin command's missing -db error", err)
	}
}
