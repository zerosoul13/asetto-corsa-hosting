package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"runtime"
	"strings"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/auth"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/portal"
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
	body, err := readOwnerOnlyFile(path)
	if err != nil {
		return "", err
	}
	secret := strings.TrimSpace(body)
	if secret == "" {
		return "", fmt.Errorf("%s is empty", path)
	}
	return secret, nil
}

func readOwnerOnlyFile(path string) (string, error) {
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
	return string(b), nil
}

// parsePlatformAdminsFile reads the operator-owned list of platform admins:
// one "issuer|subject" per line, blank lines and "#" comments ignored. Like
// the client secret, the file must be owner-only on Unix.
func parsePlatformAdminsFile(path string) (map[string]struct{}, error) {
	body, err := readOwnerOnlyFile(path)
	if err != nil {
		return nil, fmt.Errorf("-platform-admins-file: %w", err)
	}
	admins := make(map[string]struct{})
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		identity, ok := normalizeIdentity(line)
		if !ok {
			return nil, errors.New("-platform-admins-file: each line must be issuer|subject")
		}
		admins[identity] = struct{}{}
	}
	if len(admins) == 0 {
		return nil, fmt.Errorf("-platform-admins-file: %s lists no identities", path)
	}
	return admins, nil
}

// normalizeIdentity returns "issuer|subject" without stray spaces, or false
// when either half is missing.
func normalizeIdentity(line string) (string, bool) {
	issuer, subject, ok := strings.Cut(line, "|")
	issuer, subject = strings.TrimSpace(issuer), strings.TrimSpace(subject)
	return issuer + "|" + subject, ok && issuer != "" && subject != ""
}

// loggingApprovalEvents is the placeholder provisioner: it records the
// approval. A real consumer replaces it when provisioning exists.
type loggingApprovalEvents struct {
	log *slog.Logger
}

func (e loggingApprovalEvents) HostingApproved(_ context.Context, request store.HostingRequest) error {
	e.log.Info("hosting request approved", "id", request.ID, "tenant_id", request.TenantID)
	return nil
}

// registrar adds routes to appd's mux.
type registrar interface {
	Register(mux *http.ServeMux)
}

// authRoutes returns the sign-in routes, or none when sign-in is off. servers
// is the live agent channel: the servers API reads its state and the portal's
// Servers page reads it and sends Start and Stop through it; nil is allowed.
// Local accounts and OIDC are exclusive: -local-accounts builds the former.
func authRoutes(cfg config, db *store.Store, servers *agents.Service, log *slog.Logger) ([]registrar, error) {
	if cfg.localAccounts {
		return localRoutes(cfg, db, servers, log)
	}
	if !cfg.oidc.enabled() {
		return nil, nil
	}
	ac := cfg.oidc.authConfig()
	ac.PlatformAdmins = cfg.adminIdentities
	ac.Events = loggingApprovalEvents{log: log}
	ac.HostingRequests = cfg.hostingRequests
	ach, pch := serverChannels(servers)
	ac.Servers = ach
	ac.Pairing = pairingChannel(servers)
	svc, err := auth.New(ac, db, log)
	if err != nil {
		return nil, err
	}
	opts := []portal.Option{portal.WithServers(pch)}
	if cfg.hostingRequests {
		opts = append(opts, portal.WithHostingRequests())
	}
	return []registrar{svc, portal.NewWithPublicURL(svc, db, log, ac.PublicURL, opts...)}, nil
}

// serverChannels adapts the agent service to each consumer's interface. A nil
// service becomes a pair of nil interfaces, so a missing channel reads as "no
// channel" instead of a call through a nil pointer.
func serverChannels(servers *agents.Service) (auth.AgentChannel, portal.ServerChannel) {
	if servers == nil {
		return nil, nil
	}
	return servers, servers
}

// pairingChannel exposes the agent service's pairing to the claim API; a nil
// service stays a nil interface so the API answers 404 instead of panicking.
func pairingChannel(servers *agents.Service) auth.PairingChannel {
	if servers == nil {
		return nil
	}
	return servers
}
