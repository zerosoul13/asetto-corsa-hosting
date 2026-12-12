package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"runtime"
	"strings"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/auth"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
)

const maxSecretFileSize = 4096

// oidcSettings is the sign-in configuration. Sign-in is off unless issuer is
// set. The client secret is read from a file, never from a flag or the
// environment, where it would show in process listings.
type oidcSettings struct {
	issuer, clientID, secretFile, publicURL, audience string
	secret                                            string // read from secretFile
	fs                                                *flag.FlagSet
}

func (o *oidcSettings) register(fs *flag.FlagSet) {
	o.fs = fs
	fs.StringVar(&o.issuer, "oidc-issuer", "", "OIDC provider issuer URL (https); setting it turns sign-in on")
	fs.StringVar(&o.clientID, "oidc-client-id", "", "OIDC client ID registered for appd")
	fs.StringVar(&o.secretFile, "oidc-client-secret-file", "", "file holding the OIDC client secret; must be mode 0600")
	fs.StringVar(&o.publicURL, "public-url", "", "appd's external https base URL; the redirect URI is <public-url>/auth/callback")
	fs.StringVar(&o.audience, "oidc-audience", "", "audience API access tokens must carry; required with -oidc-issuer and different from -oidc-client-id")
}

func (o oidcSettings) enabled() bool { return o.issuer != "" }

func (o oidcSettings) authConfig() auth.Config {
	return auth.Config{
		Issuer: o.issuer, ClientID: o.clientID, ClientSecret: o.secret,
		Audience: o.audience, PublicURL: o.publicURL,
	}
}

// validate checks the flags and loads the secret. Either nothing is set
// (sign-in off) or everything required is.
func (o *oidcSettings) validate() error {
	if !o.enabled() {
		return o.requireNothing()
	}
	if err := requireFlags(o.fs, "oidc-client-id", "oidc-client-secret-file", "public-url", "oidc-audience"); err != nil {
		return err
	}
	secret, err := readSecretFile(o.secretFile)
	if err != nil {
		return fmt.Errorf("-oidc-client-secret-file: %w", err)
	}
	o.secret = secret
	if err = o.authConfig().Validate(); err != nil {
		return fmt.Errorf("-oidc-*: %w", err)
	}
	return nil
}

// requireNothing refuses stray sign-in flags when sign-in is off, so a typo in
// -oidc-issuer cannot silently leave appd without sign-in.
func (o oidcSettings) requireNothing() error {
	if o.clientID != "" || o.secretFile != "" || o.publicURL != "" || o.audience != "" {
		return errors.New("-oidc-client-id, -oidc-client-secret-file, -public-url and -oidc-audience require -oidc-issuer")
	}
	return nil
}

// readSecretFile returns the trimmed contents of path. On Unix the file must
// not be accessible by group or others, as ssh requires of private keys.
func readSecretFile(path string) (string, error) {
	f, err := os.Open(path) //nolint:gosec // G304: the operator names this file
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("%s has permissions %04o; it must not be accessible by group or others (chmod 600)", path, info.Mode().Perm())
	}
	b, err := io.ReadAll(io.LimitReader(f, maxSecretFileSize))
	if err != nil {
		return "", err
	}
	secret := strings.TrimSpace(string(b))
	if secret == "" {
		return "", fmt.Errorf("%s is empty", path)
	}
	return secret, nil
}

// registrar adds routes to appd's mux.
type registrar interface {
	Register(mux *http.ServeMux)
}

// authRoutes returns the sign-in routes, or none when sign-in is off.
func authRoutes(cfg config, db *store.Store, log *slog.Logger) ([]registrar, error) {
	if !cfg.oidc.enabled() {
		return nil, nil
	}
	svc, err := auth.New(cfg.oidc.authConfig(), db, log)
	if err != nil {
		return nil, err
	}
	return []registrar{svc}, nil
}
