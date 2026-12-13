package auth

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/auth/authtest"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
)

const publicURL = "https://appd.example"

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type env struct {
	t     *testing.T
	idp   *authtest.Provider
	db    *store.Store
	path  string
	svc   *Service
	h     http.Handler
	clock *clock
	logs  *strings.Builder
}

func newEnv(t *testing.T) *env { return newEnvHosting(t, true) }

// newEnvHosting builds an env with the hosting-request API on or off.
func newEnvHosting(t *testing.T, hostingRequests bool) *env {
	t.Helper()
	idp := authtest.New()
	t.Cleanup(idp.Close)
	idp.RedirectURI = publicURL + "/auth/callback"
	path := filepath.Join(t.TempDir(), "appd.db")
	db, err := store.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err = db.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	logs := &strings.Builder{}
	svc, err := New(Config{
		Issuer: idp.Issuer, ClientID: authtest.WebClientID, ClientSecret: idp.ClientSecret,
		Audience: authtest.AccessAudience, PublicURL: publicURL, HostingRequests: hostingRequests,
	}, db, slog.New(slog.NewTextHandler(logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	clk := &clock{t: time.Now()}
	svc.now = clk.Now
	mux := http.NewServeMux()
	svc.Register(mux)
	return &env{t: t, idp: idp, db: db, path: path, svc: svc, h: mux, clock: clk, logs: logs}
}

// browser keeps cookies between requests, as a real one would.
type browser struct {
	ip      string
	e       *env
	cookies map[string]*http.Cookie
	last    []*http.Cookie
}

var nextIP atomic.Int32

// browser returns a client with its own address and cookie jar.
func (e *env) browser() *browser {
	n := nextIP.Add(1)
	return &browser{e: e, ip: fmt.Sprintf("10.%d.%d.%d", n>>16&255, n>>8&255, n&255), cookies: map[string]*http.Cookie{}}
}

func (b *browser) do(method, target string, hdr map[string]string) *httptest.ResponseRecorder {
	b.e.t.Helper()
	req := httptest.NewRequestWithContext(b.e.t.Context(), method, target, nil)
	req.RemoteAddr = b.ip + ":4000"
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	for _, c := range b.cookies {
		req.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
	}
	rec := httptest.NewRecorder()
	b.e.h.ServeHTTP(rec, req)
	b.last = rec.Result().Cookies()
	for _, c := range b.last {
		if c.MaxAge < 0 || c.Value == "" {
			delete(b.cookies, c.Name)
		} else {
			b.cookies[c.Name] = c
		}
	}
	return rec
}

// startLogin runs GET /login and the provider's authorize step, and returns
// the callback target (path and query) the browser would be sent back to.
func (b *browser) startLogin() string {
	b.e.t.Helper()
	rec := b.do(http.MethodGet, "/login", nil)
	if rec.Code != http.StatusFound {
		b.e.t.Fatalf("/login = %d, body %q", rec.Code, rec.Body.String())
	}
	back, err := b.e.idp.Authorize(rec.Header().Get("Location"))
	if err != nil || back == "" {
		b.e.t.Fatalf("authorize: %q, %v", back, err)
	}
	u, _ := url.Parse(back)
	return u.RequestURI()
}

func (b *browser) signIn() *httptest.ResponseRecorder {
	b.e.t.Helper()
	return b.do(http.MethodGet, b.startLogin(), nil)
}

func (b *browser) session() *http.Cookie { return b.cookies[sessionCookie] }

type me struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

func (e *env) getMe(hdr map[string]string, cookie *http.Cookie) (int, me) {
	e.t.Helper()
	req := httptest.NewRequestWithContext(e.t.Context(), http.MethodGet, "/api/me", nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	var m me
	_ = json.Unmarshal(rec.Body.Bytes(), &m)
	return rec.Code, m
}

func (e *env) userCount() int {
	e.t.Helper()
	n, err := e.db.CountUsers(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	return n
}

func TestSignInCreatesUserAndSessionThenResumesSameUser(t *testing.T) {
	e := newEnv(t)
	b := e.browser()

	rec := b.signIn()
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("callback = %d %q", rec.Code, rec.Body.String())
	}
	if b.session() == nil {
		t.Fatal("no session cookie after sign-in")
	}
	code, first := e.getMe(nil, b.session())
	if code != http.StatusOK || first.ID == 0 || first.Name != "Test Driver" {
		t.Fatalf("/api/me = %d %+v", code, first)
	}

	again := e.browser()
	again.signIn()
	_, second := e.getMe(nil, again.session())
	if second.ID != first.ID {
		t.Fatalf("second sign-in user %d, want %d", second.ID, first.ID)
	}
	if n := e.userCount(); n != 1 {
		t.Fatalf("users = %d, want 1", n)
	}
}

func TestLoginRedirectCarriesStateNonceAndS256PKCE(t *testing.T) {
	e := newEnv(t)
	rec := e.browser().do(http.MethodGet, "/login", nil)
	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	q := loc.Query()
	for k, want := range map[string]string{
		"client_id": authtest.WebClientID, "response_type": "code",
		"redirect_uri": publicURL + "/auth/callback", "code_challenge_method": "S256",
	} {
		if q.Get(k) != want {
			t.Errorf("%s = %q, want %q", k, q.Get(k), want)
		}
	}
	for _, k := range []string{"state", "nonce", "code_challenge"} {
		if len(q.Get(k)) < 20 {
			t.Errorf("%s = %q, want a long random value", k, q.Get(k))
		}
	}
	if !strings.Contains(q.Get("scope"), "openid") {
		t.Errorf("scope = %q", q.Get("scope"))
	}
}

func TestCookieFlags(t *testing.T) {
	e := newEnv(t)
	b := e.browser()
	rec := b.do(http.MethodGet, "/login", nil)
	assertCookie(t, rec.Result().Cookies(), loginCookie, "/auth/callback")

	back, _ := e.idp.Authorize(rec.Header().Get("Location"))
	u, _ := url.Parse(back)
	b.do(http.MethodGet, u.RequestURI(), nil)
	assertCookie(t, b.last, sessionCookie, "/")
	if b.cookies[loginCookie] != nil {
		t.Error("login cookie not cleared after callback")
	}
	if v := b.session().Value; len(v) < 43 {
		t.Errorf("session id %q is under 256 bits", v)
	}
}

func assertCookie(t *testing.T, cookies []*http.Cookie, name, path string) {
	t.Helper()
	for _, c := range cookies {
		if c.Name != name || c.MaxAge < 0 {
			continue
		}
		if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || c.Path != path || c.Domain != "" {
			t.Errorf("cookie %s = %+v, want HttpOnly Secure SameSite=Lax Path=%s and no Domain", name, c, path)
		}
		return
	}
	t.Errorf("cookie %s not set", name)
}

func TestSessionStoresOnlyTheHash(t *testing.T) {
	e := newEnv(t)
	b := e.browser()
	b.signIn()
	sum := sha256.Sum256([]byte(b.session().Value))
	if _, err := e.db.SessionUser(context.Background(), sum[:], e.clock.Now()); err != nil {
		t.Fatalf("session not stored under the SHA-256 of the cookie: %v", err)
	}
	if _, err := e.db.SessionUser(context.Background(), []byte(b.session().Value), e.clock.Now()); err == nil {
		t.Fatal("session found under the raw cookie value")
	}
}

func TestCallbackRefusals(t *testing.T) {
	tests := []struct {
		name   string
		setup  func(e *env)
		mutate func(e *env, b *browser, target string) string
		status int
	}{
		{name: "forged signature (other key)", setup: func(e *env) {
			e.idp.ModifyID = func(s *authtest.TokenSpec) { s.Key = authtest.NewKey() }
		}, status: http.StatusBadGateway},
		{name: "expired ID token", setup: func(e *env) {
			e.idp.ModifyID = func(s *authtest.TokenSpec) { s.Expires = time.Now().Add(-time.Hour) }
		}, status: http.StatusBadGateway},
		{name: "wrong issuer", setup: func(e *env) {
			e.idp.ModifyID = func(s *authtest.TokenSpec) { s.Issuer = "https://evil.example" }
		}, status: http.StatusBadGateway},
		{name: "wrong audience", setup: func(e *env) {
			e.idp.ModifyID = func(s *authtest.TokenSpec) { s.Audience = "someone-else" }
		}, status: http.StatusBadGateway},
		{name: "nonce mismatch", setup: func(e *env) {
			e.idp.ModifyID = func(s *authtest.TokenSpec) { s.Nonce = "not-the-nonce" }
		}, status: http.StatusBadGateway},
		{name: "alg none", setup: func(e *env) {
			e.idp.ModifyID = func(s *authtest.TokenSpec) { s.Alg = "none" }
		}, status: http.StatusBadGateway},
		{name: "alg HS256", setup: func(e *env) {
			e.idp.ModifyID = func(s *authtest.TokenSpec) { s.Alg = "HS256" }
		}, status: http.StatusBadGateway},
		{name: "state mismatch", mutate: func(_ *env, _ *browser, target string) string {
			return strings.Replace(target, "state=", "state=x", 1)
		}, status: http.StatusBadRequest},
		{name: "provider error", mutate: func(_ *env, _ *browser, _ string) string {
			return "/auth/callback?error=access_denied&error_description=nope"
		}, status: http.StatusBadRequest},
		{name: "missing code", mutate: func(_ *env, _ *browser, target string) string {
			u, _ := url.Parse(target)
			q := u.Query()
			q.Del("code")
			return "/auth/callback?" + q.Encode()
		}, status: http.StatusBadRequest},
		{name: "missing login cookie", mutate: func(_ *env, b *browser, target string) string {
			delete(b.cookies, loginCookie)
			return target
		}, status: http.StatusBadRequest},
		{name: "unknown login cookie", mutate: func(_ *env, b *browser, target string) string {
			b.cookies[loginCookie] = &http.Cookie{Name: loginCookie, Value: "forged"}
			return target
		}, status: http.StatusBadRequest},
		{name: "expired login state", mutate: func(e *env, _ *browser, target string) string {
			e.clock.advance(loginTTL + time.Second)
			return target
		}, status: http.StatusBadRequest},
		{name: "token endpoint down", mutate: func(e *env, _ *browser, target string) string {
			e.idp.SetDown(true)
			return target
		}, status: http.StatusBadGateway},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			if tc.setup != nil {
				tc.setup(e)
			}
			b := e.browser()
			target := b.startLogin()
			if tc.mutate != nil {
				target = tc.mutate(e, b, target)
			}
			rec := b.do(http.MethodGet, target, nil)
			assertRetryPage(t, rec, tc.status)
			if b.session() != nil || e.userCount() != 0 {
				t.Fatal("a refused sign-in left a session or user behind")
			}
		})
	}
}

func assertRetryPage(t *testing.T, rec *httptest.ResponseRecorder, status int) {
	t.Helper()
	if rec.Code != status {
		t.Errorf("status = %d, want %d", rec.Code, status)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `href="/login"`) || !strings.Contains(body, "Try again") {
		t.Errorf("not a retry page: %q", body)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("Content-Type = %q", ct)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q", rec.Header().Get("Cache-Control"))
	}
}

func TestCallbackStateIsSingleUse(t *testing.T) {
	e := newEnv(t)
	b := e.browser()
	target := b.startLogin()
	loginCk := *b.cookies[loginCookie]
	if rec := b.do(http.MethodGet, target, nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("first callback = %d", rec.Code)
	}
	b.cookies[loginCookie] = &loginCk // an attacker replaying the same cookie and URL
	assertRetryPage(t, b.do(http.MethodGet, target, nil), http.StatusBadRequest)
}

func TestRetryPageNeverLeaksTokensOrReasons(t *testing.T) {
	e := newEnv(t)
	e.idp.ModifyID = func(s *authtest.TokenSpec) { s.Audience = "someone-else" }
	b := e.browser()
	rec := b.signIn()
	if strings.Contains(rec.Body.String(), "someone-else") || strings.Contains(e.logs.String(), "eyJ") {
		t.Fatalf("leak: body %q logs %q", rec.Body.String(), e.logs.String())
	}
	if !strings.Contains(e.logs.String(), "sign-in failed") {
		t.Errorf("the reason was not logged: %q", e.logs.String())
	}
}

func TestLoginWhenProviderIsDownShowsRetryPageAndRecovers(t *testing.T) {
	e := newEnv(t)
	e.idp.SetDown(true)
	b := e.browser()
	assertRetryPage(t, b.do(http.MethodGet, "/login", nil), http.StatusServiceUnavailable)
	if code, _ := e.getMe(map[string]string{"Authorization": "Bearer " + e.idp.AccessToken()}, nil); code != http.StatusServiceUnavailable {
		t.Errorf("bearer while provider down = %d, want 503", code)
	}
	e.clock.advance(discoveryCooldown)
	e.idp.SetDown(false)
	if rec := b.signIn(); rec.Code != http.StatusSeeOther {
		t.Fatalf("sign-in after recovery = %d", rec.Code)
	}
}

func TestAPIRequiresAuthentication(t *testing.T) {
	e := newEnv(t)
	code, _ := e.getMe(nil, nil)
	if code != http.StatusUnauthorized {
		t.Errorf("anonymous /api/me = %d", code)
	}
	if code, _ = e.getMe(nil, &http.Cookie{Name: sessionCookie, Value: "forged"}); code != http.StatusUnauthorized {
		t.Errorf("forged session = %d", code)
	}
}

func TestBearerTokens(t *testing.T) {
	tests := []struct {
		name  string
		token func(p *authtest.Provider) string
		want  int
	}{
		{"valid", func(p *authtest.Provider) string { return p.AccessToken() }, http.StatusOK},
		{"forged (other key)", func(p *authtest.Provider) string {
			return p.Sign(authtest.TokenSpec{Audience: authtest.AccessAudience, Key: authtest.NewKey()})
		}, http.StatusUnauthorized},
		{"expired", func(p *authtest.Provider) string {
			return p.Sign(authtest.TokenSpec{Audience: authtest.AccessAudience, Expires: time.Now().Add(-time.Hour)})
		}, http.StatusUnauthorized},
		{"wrong issuer", func(p *authtest.Provider) string {
			return p.Sign(authtest.TokenSpec{Audience: authtest.AccessAudience, Issuer: "https://evil.example"})
		}, http.StatusUnauthorized},
		{"wrong audience (an ID token)", func(p *authtest.Provider) string {
			return p.Sign(authtest.TokenSpec{Audience: authtest.WebClientID})
		}, http.StatusUnauthorized},
		{"alg none", func(p *authtest.Provider) string {
			return p.Sign(authtest.TokenSpec{Audience: authtest.AccessAudience, Alg: "none"})
		}, http.StatusUnauthorized},
		{"alg HS256", func(p *authtest.Provider) string {
			return p.Sign(authtest.TokenSpec{Audience: authtest.AccessAudience, Alg: "HS256"})
		}, http.StatusUnauthorized},
		{"not a JWT", func(*authtest.Provider) string { return "opaque-token" }, http.StatusUnauthorized},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			code, m := e.getMe(map[string]string{"Authorization": "Bearer " + tc.token(e.idp)}, nil)
			if code != tc.want {
				t.Fatalf("status = %d, want %d", code, tc.want)
			}
			if tc.want == http.StatusOK && (m.ID == 0 || m.Name != "Test Driver") {
				t.Errorf("me = %+v", m)
			}
			if tc.want != http.StatusOK && e.userCount() != 0 {
				t.Error("a refused token created a user")
			}
		})
	}
}

func TestBearerAndBrowserResolveTheSameUser(t *testing.T) {
	e := newEnv(t)
	b := e.browser()
	b.signIn()
	_, viaCookie := e.getMe(nil, b.session())
	_, viaToken := e.getMe(map[string]string{"Authorization": "Bearer " + e.idp.AccessToken()}, nil)
	if viaCookie.ID != viaToken.ID {
		t.Fatalf("cookie user %d, bearer user %d", viaCookie.ID, viaToken.ID)
	}
}

func TestPersonalTenantsAreCreatedAndScopedToTheAuthenticatedUser(t *testing.T) {
	e := newEnv(t)
	a := e.browser()
	if rec := a.signIn(); rec.Code != http.StatusSeeOther {
		t.Fatalf("sign-in = %d", rec.Code)
	}

	request := func(token string, cookie *http.Cookie, path string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequestWithContext(e.t.Context(), http.MethodGet, path, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		e.h.ServeHTTP(rec, req)
		return rec
	}
	var tenants []struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
		Kind string `json:"kind"`
		Role string `json:"role"`
	}
	rec := request("", a.session(), "/api/tenants")
	if rec.Code != http.StatusOK {
		t.Fatalf("A's tenant list = %d: %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &tenants); err != nil {
		t.Fatal(err)
	}
	if len(tenants) != 1 || tenants[0].ID == 0 || tenants[0].Name == "" ||
		tenants[0].Kind != "personal" || tenants[0].Role != "owner" {
		t.Fatalf("A's tenants = %+v, want one personal tenant with owner role", tenants)
	}
	tenantID := tenants[0].ID

	e.idp.Subject = "another-user"
	token := e.idp.AccessToken()
	rec = request(token, nil, "/api/tenants")
	if rec.Code != http.StatusOK {
		t.Fatalf("B's tenant list = %d: %s", rec.Code, rec.Body.String())
	}
	tenants = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &tenants); err != nil {
		t.Fatal(err)
	}
	if len(tenants) != 1 || tenants[0].ID == tenantID {
		t.Fatalf("B's tenants = %+v, want only B's own tenant", tenants)
	}

	rec = request(token, nil, fmt.Sprintf("/api/tenants/%d", tenantID))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("B reading A's tenant = %d, want 404: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), tenants[0].Name) || strings.Contains(rec.Body.String(), "personal") {
		t.Fatalf("A's tenant details leaked to B: %s", rec.Body.String())
	}
}

func TestBearerWithOtherSchemeIsRefused(t *testing.T) {
	e := newEnv(t)
	code, _ := e.getMe(map[string]string{"Authorization": "Basic " + e.idp.AccessToken()}, nil)
	if code != http.StatusUnauthorized {
		t.Errorf("status = %d", code)
	}
}

func TestSessionExpires(t *testing.T) {
	e := newEnv(t)
	b := e.browser()
	b.signIn()
	e.clock.advance(sessionTTL - time.Minute)
	if code, _ := e.getMe(nil, b.session()); code != http.StatusOK {
		t.Fatalf("session before expiry = %d", code)
	}
	e.clock.advance(2 * time.Minute)
	if code, _ := e.getMe(nil, b.session()); code != http.StatusUnauthorized {
		t.Fatalf("session after expiry = %d", code)
	}
}

func TestLogoutInvalidatesTheSession(t *testing.T) {
	e := newEnv(t)
	b := e.browser()
	b.signIn()
	ck := *b.session()
	rec := b.do(http.MethodPost, "/logout", map[string]string{"Origin": publicURL})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Signed out") {
		t.Fatalf("logout = %d", rec.Code)
	}
	if b.session() != nil {
		t.Error("session cookie not cleared")
	}
	if code, _ := e.getMe(nil, &ck); code != http.StatusUnauthorized {
		t.Errorf("session still valid after logout: %d", code)
	}
}

func TestLogoutRequiresSameOrigin(t *testing.T) {
	for name, hdr := range map[string]map[string]string{
		"no origin":    nil,
		"other origin": {"Origin": "https://evil.example"},
		"null origin":  {"Origin": "null"},
		"prefix match": {"Origin": publicURL + ".evil.example"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			b := e.browser()
			b.signIn()
			if rec := b.do(http.MethodPost, "/logout", hdr); rec.Code != http.StatusForbidden {
				t.Fatalf("logout = %d, want 403", rec.Code)
			}
			if code, _ := e.getMe(nil, b.session()); code != http.StatusOK {
				t.Error("a cross-origin logout ended the session")
			}
		})
	}
}

func TestLogoutWithoutSessionIsHarmless(t *testing.T) {
	e := newEnv(t)
	rec := e.browser().do(http.MethodPost, "/logout", map[string]string{"Origin": publicURL})
	if rec.Code != http.StatusOK {
		t.Fatalf("logout = %d", rec.Code)
	}
}

func TestCookieAuthenticatedWritesNeedSameOrigin(t *testing.T) {
	e := newEnv(t)
	e.svc.API().HandleFunc("POST /api/echo", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	b := e.browser()
	b.signIn()
	if rec := b.do(http.MethodPost, "/api/echo", nil); rec.Code != http.StatusForbidden {
		t.Errorf("cookie POST without Origin = %d, want 403", rec.Code)
	}
	if rec := b.do(http.MethodPost, "/api/echo", map[string]string{"Origin": publicURL}); rec.Code != http.StatusNoContent {
		t.Errorf("cookie POST same-origin = %d", rec.Code)
	}
	// A bearer token is not ambient, so it needs no Origin.
	bearer := e.browser()
	rec := bearer.do(http.MethodPost, "/api/echo", map[string]string{"Authorization": "Bearer " + e.idp.AccessToken()})
	if rec.Code != http.StatusNoContent {
		t.Errorf("bearer POST = %d", rec.Code)
	}
}

func TestStoreFailureShowsRetryPage(t *testing.T) {
	e := newEnv(t)
	b := e.browser()
	target := b.startLogin()
	_ = e.db.Close()
	assertRetryPage(t, b.do(http.MethodGet, target, nil), http.StatusInternalServerError)
}

func TestConfigValidate(t *testing.T) {
	ok := Config{Issuer: "https://idp.example", ClientID: "c", ClientSecret: "s", Audience: "appd-api", PublicURL: "https://appd.example"}
	loopback := ok
	loopback.Issuer, loopback.PublicURL = "http://127.0.0.1:9000", "http://localhost:8090"
	mut := func(f func(*Config)) Config { c := ok; f(&c); return c }
	tests := []struct {
		name string
		cfg  Config
		bad  bool
	}{
		{"ok", ok, false},
		{"loopback http allowed", loopback, false},
		{"http issuer", mut(func(c *Config) { c.Issuer = "http://idp.example" }), true},
		{"http public url", mut(func(c *Config) { c.PublicURL = "http://appd.example" }), true},
		{"no audience", mut(func(c *Config) { c.Audience = "" }), true},
		{"audience is the client id", mut(func(c *Config) { c.Audience = "c" }), true},
		{"no client id", mut(func(c *Config) { c.ClientID = "" }), true},
		{"no secret", mut(func(c *Config) { c.ClientSecret = "" }), true},
		{"no public url", mut(func(c *Config) { c.PublicURL = "" }), true},
		{"public url with path", mut(func(c *Config) { c.PublicURL = "https://appd.example/app" }), true},
		{"not a url", mut(func(c *Config) { c.Issuer = "::" }), true},
		{"no host", mut(func(c *Config) { c.Issuer = "https://" }), true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.cfg.Validate()
			if (err != nil) != tc.bad {
				t.Fatalf("Validate = %v, want error=%v", err, tc.bad)
			}
		})
	}
}

func TestNewRefusesAnInvalidConfig(t *testing.T) {
	if _, err := New(Config{}, nil, nil); err == nil {
		t.Fatal("empty config accepted")
	}
}
