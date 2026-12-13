package main

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/auth"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/portal"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
)

// validateLocal checks local-account settings. Browsers still need HTTPS to
// reach appd, because the session cookie is __Host- and Secure, so -public-url
// is required here exactly as it is with OIDC.
func (c *config) validateLocal() error {
	if c.platformAdminsFile != "" {
		return errors.New("-platform-admins-file requires -oidc-issuer; with -local-accounts grant admins from the bootstrap page or \"appd admin grant\"")
	}
	if c.oidc.issuer != "" || c.oidc.clientID != "" || c.oidc.secretFile != "" || c.oidc.audience != "" {
		return errors.New("-oidc-issuer, -oidc-client-id, -oidc-client-secret-file and -oidc-audience cannot be combined with -local-accounts")
	}
	if c.oidc.publicURL == "" {
		return errors.New("-public-url is required with -local-accounts")
	}
	return c.localAuthConfig().Validate()
}

// localAuthConfig is the sign-in configuration for local accounts: only the
// public URL, which is both the Origin a browser write must come from and the
// base of the bootstrap link.
func (c config) localAuthConfig() auth.Config {
	return auth.Config{Local: true, PublicURL: c.oidc.publicURL}
}

// localRoutes builds the local-account sign-in service and portal. The portal
// gets the anonymous bootstrap page, because with no provider there is no way
// to sign in before the first account exists.
func localRoutes(cfg config, db *store.Store, servers *agents.Service, log *slog.Logger) ([]registrar, error) {
	ac := cfg.localAuthConfig()
	ac.Events = loggingApprovalEvents{log: log}
	ach, pch := serverChannels(servers)
	ac.Servers = ach
	ac.Pairing = pairingChannel(servers)
	svc, err := auth.New(ac, db, log)
	if err != nil {
		return nil, err
	}
	return []registrar{
		svc,
		portal.NewWithPublicURL(svc, db, log, ac.PublicURL,
			portal.WithServers(pch), portal.WithLocalAccounts(svc)),
	}, nil
}

// localModeNotice explains, once at startup, that this install signs in with
// its own accounts and so serves no API access tokens.
func localModeNotice(stdout io.Writer, cfg config) error {
	base := strings.TrimRight(cfg.oidc.publicURL, "/")
	_, err := fmt.Fprintf(stdout,
		"Local accounts are on: sign in at %s/login, and create the first account at %s/portal/bootstrap.\n"+
			"API access tokens and \"hostd -client login\" need an OIDC provider, so they are unavailable.\n",
		base, base)
	return err
}
