// Package auth signs users in to appd with OpenID Connect and authenticates
// API requests. appd keeps no passwords or credentials: identity is the
// provider's verified (issuer, subject), a browser holds a server-side session
// and a client such as hostd presents a provider-issued access token.
//
// Bearer access tokens are verified offline against the provider's keys, so
// appd cannot revoke one before it expires; keep provider token lifetimes
// short. Signing out ends only the browser session.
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

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/tenant"
)

const (
	sessionTTL        = 24 * time.Hour
	httpTimeout       = 10 * time.Second
	discoveryCooldown = 5 * time.Second
	// jwksCooldown is the shortest gap between fetches of the provider's key
	// set. A token that no cached key verifies would otherwise make appd
	// refetch on every request, so bad tokens could be used to hammer the
	// provider. The price is that a key rotated at the provider is picked up
	// at most this late.
	jwksCooldown = 30 * time.Second
	// expLeeway forgives small clock differences between appd and the provider
	// when checking token expiry.
	expLeeway = 30 * time.Second
	// lastSeenInterval is how often a bearer token's user is written back to
	// the database.
	lastSeenInterval = time.Minute
	maxSeenUsers     = 10000
)

// Store is the persistence Service needs; *store.Store implements it.
type Store interface {
	tenant.Store
	agents.Store
	ResolveUser(ctx context.Context, issuer, subject, email, name string, now time.Time) (store.User, error)
	CreateSession(ctx context.Context, tokenHash []byte, userID int64, now, expires time.Time) error
	SessionUser(ctx context.Context, tokenHash []byte, now time.Time) (store.User, error)
	DeleteSession(ctx context.Context, tokenHash []byte) error
	CreateHostingRequest(ctx context.Context, tenantID, requestedBy int64, purpose, region string) (store.HostingRequest, error)
	ListTenantHostingRequests(ctx context.Context, tenantID int64) ([]store.HostingRequest, error)
	ListHostingRequests(ctx context.Context, state string) ([]store.HostingRequest, error)
	DecideHostingRequest(ctx context.Context, id, decidedBy int64, state string, now time.Time) (store.HostingRequest, error)
	AgentsForTenant(ctx context.Context, tenantID int64) ([]store.Agent, error)
	TenantExists(ctx context.Context, tenantID int64) (bool, error)
	PlatformAdminExists(ctx context.Context, userID int64) (bool, error)
	CountPlatformAdmins(ctx context.Context) (int, error)
	LocalCredential(ctx context.Context, username string) (store.User, string, error)
	BootstrapTokenLive(ctx context.Context, tokenHash []byte, now time.Time) (bool, error)
	CreateLocalUserFromBootstrap(ctx context.Context, username, passwordHash string, tokenHash []byte, now time.Time) (store.User, error)
}

// Service is appd's sign-in and API authentication.
type Service struct {
	cfg     Config
	origin  string
	store   Store
	tenants *tenant.Service
	log     *slog.Logger
	now     func() time.Time

	client  *http.Client
	logins  *loginStates
	limiter *ipLimiter
	// loginIPs and loginNames count failed local sign-ins by client address
	// and by username, so neither one address nor one account is a free
	// guessing oracle.
	loginIPs   *ipLimiter
	loginNames *ipLimiter
	// pairLimiter bounds pairing-code attempts per user.
	pairLimiter *ipLimiter
	api         *http.ServeMux

	mu      sync.Mutex
	disc    *discovered
	running *discoveryRun
	discErr error
	failAt  time.Time

	seenMu sync.Mutex
	seen   map[string]seenUser
}

type seenUser struct {
	user store.User
	at   time.Time
}

// discovered is what one successful discovery yields.
type discovered struct {
	oauth  oauth2.Config
	id     *oidc.IDTokenVerifier // ID tokens: audience is the client ID
	access *oidc.IDTokenVerifier // API access tokens: audience is Config.Audience
}

// discoveryRun is one discovery in flight; callers wait on done.
type discoveryRun struct {
	done chan struct{}
	d    *discovered
	err  error
}

// noRedirect makes a client hand back a redirect instead of following it: the
// requests it sends carry secrets, and a redirect would forward them.
func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// New validates cfg and returns a Service. It does not contact the provider:
// discovery happens on first use and is retried, so appd can start while the
// provider is still coming up.
func New(cfg Config, st Store, log *slog.Logger) (*Service, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	o, _ := canonicalOrigin(cfg.PublicURL)
	cfg.PublicURL = o
	svc := &Service{
		cfg: cfg, origin: o, store: st, log: log, now: time.Now,
		client: &http.Client{Timeout: httpTimeout, CheckRedirect: noRedirect},
		logins: newLoginStates(), limiter: newIPLimiter(maxTrackedAddrs), pairLimiter: newIPLimiter(maxTrackedAddrs), api: http.NewServeMux(),
		loginIPs:   newWindowLimiter(localLoginAttempts, localLoginWindow, maxTrackedAddrs),
		loginNames: newWindowLimiter(localLoginAttempts, localLoginWindow, maxTrackedAddrs),
		seen:       map[string]seenUser{},
	}
	// The tenant service reads through the same clock, so invitation expiry
	// follows a clock a test injects here.
	svc.tenants = tenant.NewWithClock(st, func() time.Time { return svc.now() })
	return svc, nil
}

// API is the mux of authenticated routes, served under /api/. Register more
// routes on it; every one runs behind Require.
func (s *Service) API() *http.ServeMux { return s.api }

// Register mounts sign-in, sign-out and the authenticated /api/ on mux. In
// local-account mode the sign-in half is the username and password form
// instead of the OIDC redirect and callback.
func (s *Service) Register(mux *http.ServeMux) {
	s.registerAPI()
	if s.cfg.Local {
		s.registerLocalLogin(mux)
		return
	}
	mux.HandleFunc("GET /login", s.handleLogin)
	mux.HandleFunc("GET /auth/callback", s.handleCallback)
	mux.HandleFunc("POST /logout", s.handleLogout)
	mux.Handle("/api/", s.Require(s.api))
}

// registerLocalLogin mounts the local-account sign-in routes in place of OIDC.
// There is no callback: the form posts straight back to /login. The callback
// path still answers, with a plain explanation, so a stale bookmark or a client
// following the OIDC flow learns why it cannot work here.
func (s *Service) registerLocalLogin(mux *http.ServeMux) {
	mux.HandleFunc("GET /login", s.handleLocalLoginForm)
	mux.HandleFunc("POST /login", s.handleLocalLoginSubmit)
	mux.HandleFunc("GET /auth/callback", s.handleLocalNoOIDC)
	mux.HandleFunc("POST /logout", s.handleLogout)
	mux.Handle("/api/", s.Require(s.api))
}

// handleLocalNoOIDC answers the OIDC callback in local mode. appd has no
// provider to exchange a code with, and the device flow hostd -client login
// uses is that same provider's, so both are unavailable by design.
func (s *Service) handleLocalNoOIDC(w http.ResponseWriter, _ *http.Request) {
	renderPage(w, http.StatusNotFound, localNoOIDCPage)
}

// registerAPI mounts the authenticated routes the API mux serves.
func (s *Service) registerAPI() {
	s.api.Handle("GET /api/me", http.HandlerFunc(s.handleMe))
	s.api.Handle("GET /api/tenants", http.HandlerFunc(s.handleTenants))
	s.api.Handle("GET /api/tenants/{id}", http.HandlerFunc(s.handleTenant))
	s.api.Handle("POST /api/admin/tenants/{id}/servers", http.HandlerFunc(s.handleEnrollServer))
	s.api.Handle("DELETE /api/admin/servers/{agentID}", http.HandlerFunc(s.handleRevokeServer))
	s.api.Handle("GET /api/tenants/{id}/servers", http.HandlerFunc(s.handleTenantServers))
	s.api.Handle("POST /api/tenants/{id}/servers/claim/lookup", http.HandlerFunc(s.handleLookupPair))
	s.api.Handle("POST /api/tenants/{id}/servers/claim", http.HandlerFunc(s.handleClaimPair))
	s.api.Handle("POST /api/teams", http.HandlerFunc(s.handleCreateTeam))
	s.api.Handle("PATCH /api/teams/{id}", http.HandlerFunc(s.handleRenameTeam))
	s.api.Handle("DELETE /api/teams/{id}", http.HandlerFunc(s.handleDeleteTeam))
	s.api.Handle("POST /api/teams/{id}/invites", http.HandlerFunc(s.handleCreateInvite))
	s.api.Handle("POST /api/invites/accept", http.HandlerFunc(s.handleAcceptInvite))
	s.api.Handle("GET /api/teams/{id}/members", http.HandlerFunc(s.handleTeamMembers))
	s.api.Handle("DELETE /api/teams/{id}/members/{userID}", http.HandlerFunc(s.handleRemoveMember))
	s.api.Handle("PATCH /api/teams/{id}/members/{userID}", http.HandlerFunc(s.handleSetMemberRole))
	s.api.Handle("POST /api/teams/{id}/transfer", http.HandlerFunc(s.handleTransferOwnership))
	if s.cfg.HostingRequests {
		s.registerHostingRequests()
	}
}

// registerHostingRequests mounts the hosting-request API. It is off unless
// appd runs with -hosting-requests: the step is paused until provisioning
// exists (issue #47, issue #49).
func (s *Service) registerHostingRequests() {
	s.api.Handle("POST /api/tenants/{id}/hosting-requests", http.HandlerFunc(s.handleCreateHostingRequest))
	s.api.Handle("GET /api/tenants/{id}/hosting-requests", http.HandlerFunc(s.handleTenantHostingRequests))
	s.api.Handle("GET /api/admin/hosting-requests", http.HandlerFunc(s.handleAdminHostingRequests))
	s.api.Handle("POST /api/admin/hosting-requests/{id}/approve", http.HandlerFunc(s.handleApproveHostingRequest))
	s.api.Handle("POST /api/admin/hosting-requests/{id}/deny", http.HandlerFunc(s.handleDenyHostingRequest))
}

var errProviderUnavailable = errors.New("identity provider unavailable")

// provider returns the discovered provider, discovering it on demand. One
// discovery runs at a time, outside any lock, and callers wait for it or for
// their own context, so a slow provider cannot stall requests beyond their
// deadline. A failure is remembered briefly so a dead provider is not hit by
// every request in turn.
func (s *Service) provider(ctx context.Context) (*discovered, error) {
	s.mu.Lock()
	if d := s.disc; d != nil {
		s.mu.Unlock()
		return d, nil
	}
	if s.discErr != nil && s.now().Sub(s.failAt) < discoveryCooldown {
		err := s.discErr
		s.mu.Unlock()
		return nil, err
	}
	run := s.running
	if run == nil {
		run = &discoveryRun{done: make(chan struct{})}
		s.running = run
		// The provider keeps this context for later key refreshes, so it must
		// outlive the request that happened to trigger discovery.
		go s.discover(context.WithoutCancel(ctx), run)
	}
	s.mu.Unlock()
	select {
	case <-run.done:
		return run.d, run.err
	case <-ctx.Done():
		return nil, fmt.Errorf("%w: %w", errProviderUnavailable, ctx.Err())
	}
}

func (s *Service) discover(ctx context.Context, run *discoveryRun) {
	d, err := s.discoverNow(ctx)
	s.mu.Lock()
	if err != nil {
		err = fmt.Errorf("%w: %w", errProviderUnavailable, err)
		s.discErr, s.failAt = err, s.now()
	} else {
		s.disc, s.discErr = d, nil
	}
	s.running = nil
	run.d, run.err = d, err
	s.mu.Unlock()
	close(run.done)
}

func (s *Service) discoverNow(ctx context.Context) (*discovered, error) {
	p, err := oidc.NewProvider(oidc.ClientContext(ctx, s.client), s.cfg.Issuer)
	if err != nil {
		return nil, err
	}
	var meta struct {
		JWKSURL string `json:"jwks_uri"`
	}
	if err = p.Claims(&meta); err != nil || meta.JWKSURL == "" {
		return nil, errors.New("discovery document has no jwks_uri")
	}
	keyClient := &http.Client{
		Timeout: httpTimeout, CheckRedirect: noRedirect,
		Transport: &throttledTransport{base: http.DefaultTransport, now: s.now},
	}
	keys := oidc.NewRemoteKeySet(oidc.ClientContext(ctx, keyClient), meta.JWKSURL)
	// Asymmetric algorithms only: no "none" and no HMAC keyed by a public key.
	algs := []string{oidc.RS256, oidc.ES256, oidc.PS256}
	verifyAt := func() time.Time { return s.now().Add(-expLeeway) }
	return &discovered{
		oauth: oauth2.Config{
			ClientID: s.cfg.ClientID, ClientSecret: s.cfg.ClientSecret, Endpoint: p.Endpoint(),
			RedirectURL: s.cfg.PublicURL + "/auth/callback", Scopes: []string{oidc.ScopeOpenID, "profile", "email"},
		},
		id:     oidc.NewVerifier(s.cfg.Issuer, keys, &oidc.Config{ClientID: s.cfg.ClientID, SupportedSigningAlgs: algs, Now: verifyAt}),
		access: oidc.NewVerifier(s.cfg.Issuer, keys, &oidc.Config{ClientID: s.cfg.Audience, SupportedSigningAlgs: algs, Now: verifyAt}),
	}, nil
}

// throttledTransport lets one request through per jwksCooldown and refuses the
// rest. It carries only key-set fetches.
type throttledTransport struct {
	base http.RoundTripper
	now  func() time.Time

	mu   sync.Mutex
	last time.Time
}

var errJWKSThrottled = errors.New("key set refresh throttled")

func (t *throttledTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	t.mu.Lock()
	now := t.now()
	if !t.last.IsZero() && now.Sub(t.last) < jwksCooldown {
		t.mu.Unlock()
		return nil, errJWKSThrottled
	}
	t.last = now
	t.mu.Unlock()
	return t.base.RoundTrip(r)
}

// httpCtx makes ctx carry the bounded HTTP client for oauth2 and go-oidc.
func (s *Service) httpCtx(ctx context.Context) context.Context {
	return oidc.ClientContext(ctx, s.client)
}
