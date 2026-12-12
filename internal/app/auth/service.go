// Package auth signs users in to appd with OpenID Connect and authenticates
// API requests. appd keeps no passwords or credentials: identity is the
// provider's verified (issuer, subject), a browser holds a server-side session
// and a client such as hostd presents a provider-issued access token.
package auth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
)

const (
	sessionTTL        = 24 * time.Hour
	httpTimeout       = 10 * time.Second
	discoveryCooldown = 5 * time.Second
)

// Store is the persistence Service needs; *store.Store implements it.
type Store interface {
	ResolveUser(ctx context.Context, issuer, subject, email, name string, now time.Time) (store.User, error)
	CreateSession(ctx context.Context, tokenHash []byte, userID int64, now, expires time.Time) error
	SessionUser(ctx context.Context, tokenHash []byte, now time.Time) (store.User, error)
	DeleteSession(ctx context.Context, tokenHash []byte) error
}

// Service is appd's sign-in and API authentication.
type Service struct {
	cfg    Config
	origin string
	store  Store
	log    *slog.Logger
	now    func() time.Time

	client *http.Client
	logins *loginStates
	api    *http.ServeMux

	mu       sync.Mutex
	disc     *discovered
	discErr  error
	discFail time.Time
}

// discovered is what one successful discovery yields.
type discovered struct {
	oauth  oauth2.Config
	id     *oidc.IDTokenVerifier // ID tokens: audience is the client ID
	access *oidc.IDTokenVerifier // API access tokens: audience is Config.Audience
}

// New validates cfg and returns a Service. It does not contact the provider:
// discovery happens on first use and is retried, so appd can start while the
// provider is still coming up.
func New(cfg Config, st Store, log *slog.Logger) (*Service, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if cfg.Audience == "" {
		cfg.Audience = cfg.ClientID
	}
	return &Service{
		cfg: cfg, origin: origin(cfg.PublicURL), store: st, log: log, now: time.Now,
		client: &http.Client{Timeout: httpTimeout},
		logins: newLoginStates(), api: http.NewServeMux(),
	}, nil
}

// API is the mux of authenticated routes, served under /api/. Register more
// routes on it; every one runs behind Require.
func (s *Service) API() *http.ServeMux { return s.api }

// Register mounts sign-in, sign-out and the authenticated /api/ on mux.
func (s *Service) Register(mux *http.ServeMux) {
	s.api.Handle("GET /api/me", http.HandlerFunc(s.handleMe))
	mux.HandleFunc("GET /login", s.handleLogin)
	mux.HandleFunc("GET /auth/callback", s.handleCallback)
	mux.HandleFunc("POST /logout", s.handleLogout)
	mux.Handle("/api/", s.Require(s.api))
}

var errProviderUnavailable = errors.New("identity provider unavailable")

// provider returns the discovered provider, retrying discovery on demand. A
// failure is remembered briefly so a slow or dead provider is not hit by every
// request in turn.
func (s *Service) provider(ctx context.Context) (*discovered, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.disc != nil {
		return s.disc, nil
	}
	if s.discErr != nil && s.now().Sub(s.discFail) < discoveryCooldown {
		return nil, s.discErr
	}
	// The provider keeps this context for later key refreshes, so it must
	// outlive the request that happened to trigger discovery.
	p, err := oidc.NewProvider(oidc.ClientContext(context.WithoutCancel(ctx), s.client), s.cfg.Issuer)
	if err != nil {
		s.discErr, s.discFail = fmt.Errorf("%w: %w", errProviderUnavailable, err), s.now()
		return nil, s.discErr
	}
	s.discErr = nil
	// Asymmetric algorithms only: no "none" and no HMAC keyed by a public key.
	algs := []string{oidc.RS256, oidc.ES256, oidc.PS256}
	s.disc = &discovered{
		oauth: oauth2.Config{
			ClientID: s.cfg.ClientID, ClientSecret: s.cfg.ClientSecret, Endpoint: p.Endpoint(),
			RedirectURL: s.cfg.PublicURL + "/auth/callback", Scopes: []string{oidc.ScopeOpenID, "profile", "email"},
		},
		id:     p.Verifier(&oidc.Config{ClientID: s.cfg.ClientID, SupportedSigningAlgs: algs, Now: s.now}),
		access: p.Verifier(&oidc.Config{ClientID: s.cfg.Audience, SupportedSigningAlgs: algs, Now: s.now}),
	}
	return s.disc, nil
}

// httpCtx makes ctx carry the bounded HTTP client for oauth2 and go-oidc.
func (s *Service) httpCtx(ctx context.Context) context.Context {
	return oidc.ClientContext(ctx, s.client)
}
