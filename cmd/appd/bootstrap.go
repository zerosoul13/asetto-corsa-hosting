package main

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
)

// bootstrapTokenTTL is how long the one-time setup token stays redeemable.
const bootstrapTokenTTL = 24 * time.Hour

// bootstrapEncoding renders the 32 random bytes as base32 without padding: upper
// case letters and digits, which survive being copied out of a log by hand.
var bootstrapEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// maybePrintBootstrapToken mints and prints a one-time setup token when nobody
// is a platform admin yet, from the database table or the legacy file. It is the
// replacement for hand-editing -platform-admins-file and restarting appd.
//
// The token is printed to stdout exactly once and stored only as its SHA-256;
// the log line names the redemption URL but never the token. Minting again
// replaces any earlier unused token. Sign-in must be on in one of its two
// forms: with OIDC the token is redeemed from the signed-in portal, and with
// local accounts it creates the first account at the same page.
func maybePrintBootstrapToken(ctx context.Context, log *slog.Logger, db *store.Store, cfg config, stdout io.Writer) error {
	if !signInEnabled(cfg) {
		return nil // no portal, so nobody could redeem a token
	}
	admins, err := db.CountPlatformAdmins(ctx)
	if err != nil {
		return err
	}
	if admins > 0 || len(cfg.adminIdentities) > 0 {
		return nil
	}
	token, err := newBootstrapToken()
	if err != nil {
		return fmt.Errorf("mint bootstrap token: %w", err)
	}
	now := time.Now()
	if err := db.CreateBootstrapToken(ctx, store.BootstrapTokenHash(token), now, now.Add(bootstrapTokenTTL)); err != nil {
		return fmt.Errorf("mint bootstrap token: %w", err)
	}
	url := strings.TrimRight(cfg.oidc.publicURL, "/") + "/portal/bootstrap"
	// Log the URL and expiry only; the token itself must never reach the log.
	log.Warn("no platform admin exists; a one-time bootstrap token was printed to stdout", "url", url, "expires", now.Add(bootstrapTokenTTL).UTC().Format(time.RFC3339))
	if _, err := fmt.Fprintf(stdout, "Bootstrap token (shown once, valid for %s): %s\nRedeem it at: %s\n", bootstrapTokenTTL, token, url); err != nil {
		return err
	}
	return nil
}

// newBootstrapToken returns 32 random bytes, base32 encoded, which is about 256
// bits of entropy.
func newBootstrapToken() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return bootstrapEncoding.EncodeToString(raw), nil
}

// signInEnabled reports whether the portal has any way to sign in.
func signInEnabled(cfg config) bool { return cfg.oidc.enabled() || cfg.localAccounts }
