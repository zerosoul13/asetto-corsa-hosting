package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/auth/authtest"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
)

func bearer(tok string) map[string]string { return map[string]string{"Authorization": "Bearer " + tok} }

func TestIDTokenClaimsDisqualifyABearerToken(t *testing.T) {
	for name, extra := range map[string]map[string]any{
		"nonce":   {"nonce": "n"},
		"at_hash": {"at_hash": "abc"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			tok := e.idp.Sign(authtest.TokenSpec{Audience: authtest.AccessAudience, Extra: extra})
			if code, _ := e.getMe(bearer(tok), nil); code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401", code)
			}
		})
	}
	e := newEnv(t)
	if code, _ := e.getMe(bearer(e.idp.AccessToken()), nil); code != http.StatusOK {
		t.Fatalf("plain access token = %d", code)
	}
}

// The access token a real Autentico 3.6 issues, by shape: it carries auth_time,
// sid, azp, a "typ":"Bearer" claim and an audience list. auth_time is legal in
// an access token (RFC 9068 section 2.2.1), so it must not disqualify one.
func TestAnAutenticoShapedAccessTokenIsAccepted(t *testing.T) {
	e := newEnv(t)
	tok := e.idp.Sign(authtest.TokenSpec{Audience: authtest.AccessAudience, Extra: map[string]any{
		"auth_time": time.Now().Unix(), "sid": "s1", "azp": authtest.AccessAudience,
		"typ": "Bearer", "acr": "1", "jti": "j1", "scope": "openid profile",
	}})
	if code, _ := e.getMe(bearer(tok), nil); code != http.StatusOK {
		t.Fatalf("status = %d, want 200", code)
	}
}

func TestLoginFloodNeverLocksOutAFreshLogin(t *testing.T) {
	e := newEnv(t)
	e.svc.logins.max = 50
	first := e.browser()
	firstTarget := first.startLogin()
	for range 300 { // each from its own address, so the rate limit is not what is under test
		e.browser().do(http.MethodGet, "/login", nil)
	}
	e.svc.logins.mu.Lock()
	n := len(e.svc.logins.entries)
	e.svc.logins.mu.Unlock()
	if n > 50 {
		t.Fatalf("pending logins = %d, cap 50", n)
	}
	fresh := e.browser()
	if rec := fresh.signIn(); rec.Code != http.StatusSeeOther {
		t.Fatalf("fresh sign-in during a flood = %d, want 303", rec.Code)
	}
	assertRetryPage(t, first.do(http.MethodGet, firstTarget, nil), http.StatusBadRequest) // oldest was evicted
}

func TestExpiredLoginsArePruned(t *testing.T) {
	e := newEnv(t)
	for range 5 {
		e.browser().do(http.MethodGet, "/login", nil)
	}
	e.clock.advance(loginTTL + time.Second)
	e.browser().do(http.MethodGet, "/login", nil)
	e.svc.logins.mu.Lock()
	n := len(e.svc.logins.entries)
	e.svc.logins.mu.Unlock()
	if n != 1 {
		t.Fatalf("pending logins = %d, want 1", n)
	}
}

func TestLoginTTLIsFiveMinutes(t *testing.T) {
	if loginTTL != 5*time.Minute {
		t.Fatalf("loginTTL = %v", loginTTL)
	}
}

func TestLoginIsRateLimitedPerClientAddress(t *testing.T) {
	e := newEnv(t)
	flooder := e.browser()
	limited := 0
	for range loginsPerWindow + 10 {
		rec := flooder.do(http.MethodGet, "/login", map[string]string{"X-Forwarded-For": "203.0.113." + "9"})
		if rec.Code == http.StatusTooManyRequests {
			limited++
			assertRetryPage(t, rec, http.StatusTooManyRequests)
			if rec.Header().Get("Retry-After") == "" {
				t.Error("no Retry-After")
			}
		}
	}
	if limited != 10 {
		t.Fatalf("limited = %d, want 10", limited)
	}
	if rec := e.browser().do(http.MethodGet, "/login", nil); rec.Code != http.StatusFound {
		t.Fatalf("another client = %d, want 302", rec.Code)
	}
	e.clock.advance(loginWindow + time.Second)
	if rec := flooder.do(http.MethodGet, "/login", nil); rec.Code != http.StatusFound {
		t.Fatalf("after the window = %d, want 302", rec.Code)
	}
}

func TestRateLimitIgnoresForwardedForHeader(t *testing.T) {
	e := newEnv(t)
	b := e.browser()
	for i := range loginsPerWindow + 1 {
		rec := b.do(http.MethodGet, "/login", map[string]string{"X-Forwarded-For": "198.51.100." + string(rune('1'+i%9))})
		if i == loginsPerWindow && rec.Code != http.StatusTooManyRequests {
			t.Fatalf("spoofed X-Forwarded-For escaped the limit: %d", rec.Code)
		}
	}
}

func TestRateLimiterTableIsBounded(t *testing.T) {
	l := newIPLimiter(100)
	now := time.Now()
	for i := range 1000 {
		l.allow(string(rune('a'+i%26))+strings.Repeat("x", i), now)
	}
	if len(l.windows) > 100 {
		t.Fatalf("limiter tracks %d addresses, cap 100", len(l.windows))
	}
}

func TestBadBearerTokensDoNotHammerTheJWKS(t *testing.T) {
	e := newEnv(t)
	if code, _ := e.getMe(bearer(e.idp.AccessToken()), nil); code != http.StatusOK {
		t.Fatal("valid token refused")
	}
	before := e.idp.JWKSFetches()
	for range 50 {
		forged := e.idp.Sign(authtest.TokenSpec{Audience: authtest.AccessAudience, Key: authtest.NewKey()})
		e.getMe(bearer(forged), nil)
	}
	if extra := e.idp.JWKSFetches() - before; extra > 1 {
		t.Fatalf("%d JWKS refetches for 50 bad tokens, want at most 1", extra)
	}
	// Once the cooldown passes, a legitimate key refresh is possible again.
	e.clock.advance(jwksCooldown + time.Second)
	e.getMe(bearer(e.idp.Sign(authtest.TokenSpec{Audience: authtest.AccessAudience, Key: authtest.NewKey()})), nil)
	if e.idp.JWKSFetches()-before > 2 {
		t.Fatal("refetch after cooldown not allowed once")
	}
}

func TestSlowDiscoveryDoesNotStallOtherRequests(t *testing.T) {
	e := newEnv(t)
	e.idp.DiscoveryDelay = 1500 * time.Millisecond
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := e.svc.provider(ctx); err == nil {
		t.Fatal("expected the cancelled caller to give up")
	}
	if time.Since(start) > time.Second {
		t.Fatalf("caller waited %v past its own deadline", time.Since(start))
	}
	// The discovery it started finishes in the background and serves the next caller.
	d, err := e.svc.provider(t.Context())
	if err != nil || d == nil {
		t.Fatalf("provider after slow discovery: %v", err)
	}
	if hits := e.idp.DiscoveryHits(); hits != 1 {
		t.Fatalf("discovery requests = %d, want 1 shared by both callers", hits)
	}
}

func TestConcurrentCallersShareOneDiscovery(t *testing.T) {
	e := newEnv(t)
	e.idp.DiscoveryDelay = 200 * time.Millisecond
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if _, err := e.svc.provider(t.Context()); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if hits := e.idp.DiscoveryHits(); hits != 1 {
		t.Fatalf("discovery requests = %d, want 1", hits)
	}
}

func TestOriginIsNormalised(t *testing.T) {
	e := newEnv(t)
	svc, err := New(Config{
		Issuer: e.idp.Issuer, ClientID: authtest.WebClientID, ClientSecret: "s",
		Audience: authtest.AccessAudience, PublicURL: "https://Appd.Example:443",
	}, e.db, e.svc.log)
	if err != nil {
		t.Fatal(err)
	}
	for origin, want := range map[string]bool{
		"https://appd.example":          true,
		"https://APPD.EXAMPLE:443":      true,
		"https://Appd.Example":          true,
		"http://appd.example":           false,
		"https://appd.example:8443":     false,
		"https://appd.example.evil.com": false,
		"https://appd.example/path":     false,
		"":                              false,
		"null":                          false,
	} {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/logout", nil)
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		if got := svc.sameOrigin(r); got != want {
			t.Errorf("sameOrigin(%q) = %v, want %v", origin, got, want)
		}
	}
	if svc.cfg.PublicURL != "https://appd.example" {
		t.Errorf("canonical public URL = %q", svc.cfg.PublicURL)
	}
}

func TestSigningInAgainEndsTheSessionTheBrowserHeld(t *testing.T) {
	e := newEnv(t)
	b := e.browser()
	b.signIn()
	old := *b.session()
	b.signIn()
	if b.session().Value == old.Value {
		t.Fatal("session id reused")
	}
	if code, _ := e.getMe(nil, &old); code != http.StatusUnauthorized {
		t.Fatalf("the replaced session still works: %d", code)
	}
	if code, _ := e.getMe(nil, b.session()); code != http.StatusOK {
		t.Fatalf("new session = %d", code)
	}
}

func TestBearerSchemeIsCaseInsensitive(t *testing.T) {
	e := newEnv(t)
	for _, scheme := range []string{"bearer", "BEARER", "Bearer", "bEaReR"} {
		if code, _ := e.getMe(map[string]string{"Authorization": scheme + " " + e.idp.AccessToken()}, nil); code != http.StatusOK {
			t.Errorf("%s = %d", scheme, code)
		}
	}
}

type countingStore struct {
	Store
	mu       sync.Mutex
	resolves int
}

func (c *countingStore) ResolveUser(ctx context.Context, issuer, sub, email, name string, now time.Time) (store.User, error) {
	c.mu.Lock()
	c.resolves++
	c.mu.Unlock()
	return c.Store.ResolveUser(ctx, issuer, sub, email, name, now)
}

func TestBearerRequestsThrottleLastSeenWrites(t *testing.T) {
	e := newEnv(t)
	cs := &countingStore{Store: e.db}
	e.svc.store = cs
	for range 5 {
		if code, _ := e.getMe(bearer(e.idp.AccessToken()), nil); code != http.StatusOK {
			t.Fatal("refused")
		}
	}
	if cs.resolves != 1 {
		t.Fatalf("resolves = %d, want 1 within a minute", cs.resolves)
	}
	e.clock.advance(lastSeenInterval + time.Second)
	e.getMe(bearer(e.idp.AccessToken()), nil)
	if cs.resolves != 2 {
		t.Fatalf("resolves = %d, want 2 after the interval", cs.resolves)
	}
}

func TestExpiryHasASmallLeeway(t *testing.T) {
	e := newEnv(t)
	recent := e.idp.Sign(authtest.TokenSpec{Audience: authtest.AccessAudience, Expires: time.Now().Add(-10 * time.Second)})
	if code, _ := e.getMe(bearer(recent), nil); code != http.StatusOK {
		t.Errorf("token expired 10 s ago = %d, want 200 within the leeway", code)
	}
	old := e.idp.Sign(authtest.TokenSpec{Audience: authtest.AccessAudience, Expires: time.Now().Add(-2 * time.Minute)})
	if code, _ := e.getMe(bearer(old), nil); code != http.StatusUnauthorized {
		t.Errorf("token expired 2 min ago = %d, want 401", code)
	}
}

func TestProviderClientRefusesRedirects(t *testing.T) {
	e := newEnv(t)
	err := e.svc.client.CheckRedirect(httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil), nil)
	if err == nil {
		t.Fatal("redirects are followed")
	}
}
