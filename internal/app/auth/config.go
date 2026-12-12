package auth

import (
	"errors"
	"net/url"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/secureurl"
)

// Config is appd's OIDC client configuration. Any standards-compliant
// provider works; nothing here is specific to one.
type Config struct {
	// Issuer is the provider's issuer URL; discovery is fetched from it.
	Issuer string
	// ClientID and ClientSecret identify appd to the provider for the
	// browser sign-in. The ID token's audience must be ClientID.
	ClientID     string
	ClientSecret string
	// Audience is the aud that API access tokens must carry. It defaults to
	// ClientID.
	Audience string
	// PublicURL is appd's external base URL. The redirect URI is
	// PublicURL + "/auth/callback", and it is the only Origin a browser
	// write is allowed from.
	PublicURL string
}

// Validate checks the configuration without touching the network. URLs must
// be https; plain http is accepted only for a loopback host, for tests and
// local development.
func (c Config) Validate() error {
	if err := secureurl.Check("issuer", c.Issuer, false); err != nil {
		return err
	}
	if err := secureurl.Check("public URL", c.PublicURL, true); err != nil {
		return err
	}
	if c.ClientID == "" {
		return errors.New("client ID is required")
	}
	if c.ClientSecret == "" {
		return errors.New("client secret is required")
	}
	return nil
}

// origin returns scheme://host[:port] of u, which Validate already accepted.
func origin(raw string) string {
	u, _ := url.Parse(raw)
	return u.Scheme + "://" + u.Host
}
