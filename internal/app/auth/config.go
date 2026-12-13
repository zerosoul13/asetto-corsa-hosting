package auth

import (
	"errors"
	"net"
	"net/url"
	"strings"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/approval"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/secureurl"
)

// AgentChannel is the live state of enrolled servers that the servers API
// reads. It is deliberately narrow so a test can fake it; *agents.Service
// implements it.
type AgentChannel interface {
	// View reports a server's last state, or agents.Unknown when it is not
	// reporting.
	View(id string) agents.View
	// Connected reports whether the server holds a live channel right now.
	Connected(id string) bool
}

// Config is appd's sign-in configuration. Any standards-compliant OIDC
// provider works; nothing here is specific to one. With Local set, appd uses
// its own username and password accounts instead and the OIDC fields are
// empty: the two modes are exclusive and are never mixed.
type Config struct {
	// Local turns on built-in username and password accounts. It requires
	// only PublicURL; every OIDC field must be empty.
	Local bool
	// Issuer is the provider's issuer URL; discovery is fetched from it.
	Issuer string
	// ClientID and ClientSecret identify appd to the provider for the
	// browser sign-in. The ID token's audience must be ClientID.
	ClientID     string
	ClientSecret string
	// Audience is the aud that API access tokens must carry. It is required
	// and must differ from ClientID: otherwise an ID token, which the
	// provider issues with aud = ClientID, would pass as an access token.
	Audience string
	// PublicURL is appd's external base URL. The redirect URI is
	// PublicURL + "/auth/callback", and it is the only Origin a browser
	// write is allowed from.
	PublicURL string
	// PlatformAdmins maps verified "issuer|subject" identities to platform
	// administrator status. It is populated only from appd configuration.
	PlatformAdmins map[string]struct{}
	// Events receives committed approval decisions.
	Events approval.Events
	// Servers is the live state of enrolled servers, read by the tenant
	// servers API. Nil means no channel is wired (every server reads as
	// Unknown and disconnected).
	Servers AgentChannel
	// HostingRequests mounts the hosting-request API. Off by default: the
	// request step is paused until provisioning exists.
	HostingRequests bool
	// Pairing is the servers waiting to be claimed by code. Nil turns the
	// claim API off (it answers 404).
	Pairing PairingChannel
}

// Validate checks the configuration without touching the network. URLs must
// be https; plain http is accepted only for a loopback host, for tests and
// local development.
func (c Config) Validate() error {
	// The public URL is the only Origin a cookie-authenticated write may come
	// from, so both modes need it.
	if err := secureurl.Check("public URL", c.PublicURL, true); err != nil {
		return err
	}
	if c.Local {
		return c.validateLocal()
	}
	return c.validateOIDC()
}

// validateLocal refuses OIDC settings on a local-account service, so a
// half-configured provider cannot silently mean nothing.
func (c Config) validateLocal() error {
	if c.Issuer != "" || c.ClientID != "" || c.ClientSecret != "" || c.Audience != "" {
		return errors.New("local accounts cannot be combined with OIDC settings")
	}
	if len(c.PlatformAdmins) > 0 {
		return errors.New("local accounts do not take platform admins from configuration")
	}
	return nil
}

func (c Config) validateOIDC() error {
	if err := secureurl.Check("issuer", c.Issuer, false); err != nil {
		return err
	}
	if c.ClientID == "" {
		return errors.New("client ID is required")
	}
	if c.ClientSecret == "" {
		return errors.New("client secret is required")
	}
	if c.Audience == "" {
		return errors.New("audience is required")
	}
	if c.Audience == c.ClientID {
		return errors.New("audience must differ from the client ID, or an ID token would be accepted as an access token")
	}
	return nil
}

// canonicalOrigin returns scheme://host[:port] with the scheme and host in
// lower case and a default port dropped, so equal origins compare equal as
// strings. It fails unless raw is only an origin (an optional "/" path is
// tolerated), which rules out "null" and anything with a path.
func canonicalOrigin(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return "", false
	}
	scheme, host, port := strings.ToLower(u.Scheme), strings.ToLower(u.Hostname()), u.Port()
	if port == "" || (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		if strings.Contains(host, ":") {
			host = "[" + host + "]"
		}
		return scheme + "://" + host, true
	}
	return scheme + "://" + net.JoinHostPort(host, port), true
}
