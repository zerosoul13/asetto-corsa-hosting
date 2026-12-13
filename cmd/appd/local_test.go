package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/auth"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/auth/authtest"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
)

// localArgs is a valid local-account command line.
func localArgs(t *testing.T, extra ...string) []string {
	t.Helper()
	args := []string{
		"-db", filepath.Join(t.TempDir(), "appd.db"),
		"-local-accounts", "-public-url", "https://appd.example",
	}
	return append(args, extra...)
}

func TestParseConfigLocalAccounts(t *testing.T) {
	c, err := parseConfig(localArgs(t), io.Discard)
	if err != nil {
		t.Fatalf("parseConfig: %v", err)
	}
	if !c.localAccounts || c.oidc.enabled() {
		t.Fatalf("local = %v, oidc = %v; want local mode only", c.localAccounts, c.oidc.enabled())
	}
	if ac := c.localAuthConfig(); !ac.Local || ac.PublicURL != "https://appd.example" {
		t.Fatalf("local auth config = %+v", ac)
	}
}

func TestParseConfigLocalAccountsValidation(t *testing.T) {
	db := filepath.Join(t.TempDir(), "appd.db")
	tests := map[string][]string{
		"no public url":         {"-db", db, "-local-accounts"},
		"http public url":       {"-db", db, "-local-accounts", "-public-url", "http://appd.example"},
		"public url has a path": {"-db", db, "-local-accounts", "-public-url", "https://appd.example/app"},
		"with an oidc issuer": {"-db", db, "-local-accounts", "-public-url", "https://appd.example",
			"-oidc-issuer", "https://idp.example", "-oidc-client-id", "c",
			"-oidc-client-secret-file", secretFile(t, "x"), "-oidc-audience", "a"},
		"with a stray client id": {"-db", db, "-local-accounts", "-public-url", "https://appd.example", "-oidc-client-id", "c"},
		"with a platform admins file": {"-db", db, "-local-accounts", "-public-url", "https://appd.example",
			"-platform-admins-file", secretFile(t, "https://idp.example|alice\n")},
	}
	for name, args := range tests {
		if _, err := parseConfig(args, io.Discard); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// OIDC mode must be exactly as it was: -local-accounts off still means the
// -oidc-* flags are required together, and a stray -local-accounts does not
// quietly disable the provider.
func TestParseConfigOIDCModeIsUntouchedByLocalAccounts(t *testing.T) {
	if c, err := parseConfig(oidcArgs(t), io.Discard); err != nil || c.localAccounts || !c.oidc.enabled() {
		t.Fatalf("OIDC config = %v local=%v err=%v", c, c.localAccounts, err)
	}
	if _, err := parseConfig(oidcArgs(t, "-local-accounts"), io.Discard); err == nil {
		t.Fatal("-local-accounts alongside -oidc-issuer was accepted; the modes must be exclusive")
	}
}

func TestLocalRoutesServeTheFormAndTheBootstrapPage(t *testing.T) {
	db := openMigrated(t)
	cfg, err := parseConfig(localArgs(t), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	log, _ := newTestLogger(io.Discard)
	routes, err := authRoutes(cfg, db, nil, log)
	if err != nil {
		t.Fatalf("authRoutes: %v", err)
	}
	if len(routes) == 0 {
		t.Fatal("local mode registered no routes")
	}
	h := newHandler(db, nil, routes...)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/login", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `name="password"`) {
		t.Fatalf("/login = %d, want the username and password form", rec.Code)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/portal/bootstrap", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `name="username"`) {
		t.Fatalf("/portal/bootstrap = %d, want the anonymous first-account form: %q", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/portal/", nil))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("anonymous /portal/ = %d to %q, want 303 to /login", rec.Code, rec.Header().Get("Location"))
	}
}

func TestOIDCRoutesStillUseTheProviderLogin(t *testing.T) {
	idp := authtest.New()
	defer idp.Close()
	cfg := config{oidc: oidcSettings{
		issuer: idp.Issuer, clientID: authtest.WebClientID, secret: idp.ClientSecret,
		publicURL: "https://appd.example", audience: authtest.AccessAudience,
	}}
	log, _ := newTestLogger(io.Discard)
	routes, err := authRoutes(cfg, openMigrated(t), nil, log)
	if err != nil {
		t.Fatal(err)
	}
	h := newHandler(openMigrated(t), nil, routes...)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/login", nil))
	if rec.Code != http.StatusFound || !strings.HasPrefix(rec.Header().Get("Location"), idp.Issuer) {
		t.Fatalf("/login = %d -> %q, want the provider redirect", rec.Code, rec.Header().Get("Location"))
	}
}

func TestLocalModePrintsABootstrapToken(t *testing.T) {
	db := openMigrated(t)
	cfg := config{localAccounts: true, oidc: oidcSettings{publicURL: "https://appd.example"}}
	out := printBootstrapToken(t, db, cfg)
	token := tokenBetween(out, "valid for 24h0m0s): ")
	if token == "" {
		t.Fatalf("no token printed in local mode:\n%s", out)
	}
	if !strings.Contains(out, "Redeem it at: https://appd.example/portal/bootstrap") {
		t.Fatalf("output does not name the redemption URL:\n%s", out)
	}
}

func TestLocalModeNoticeNamesTheAccountRoutes(t *testing.T) {
	var out bytes.Buffer
	err := localModeNotice(&out, config{localAccounts: true, oidc: oidcSettings{publicURL: "https://appd.example/"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"https://appd.example/login", "https://appd.example/portal/bootstrap", "OIDC provider"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("notice lacks %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(strings.ReplaceAll(out.String(), "https://", ""), "//") {
		t.Errorf("the notice doubled a slash:\n%s", out.String())
	}
}

// With -local-accounts the Add server screen must reach the pairing channel:
// an unknown code is "invalid or expired" (422), never the 404 of a server
// built without pairing.
func TestLocalModeWiresPairingIntoTheAddServerScreen(t *testing.T) {
	ctx := t.Context()
	db := openMigrated(t)
	cfg, err := parseConfig(localArgs(t), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	servers := agents.New(db, agents.Options{})
	t.Cleanup(servers.Close)
	log, _ := newTestLogger(io.Discard)
	routes, err := authRoutes(cfg, db, servers, log)
	if err != nil {
		t.Fatal(err)
	}
	h := newHandler(db, nil, routes...)

	hash, err := auth.HashPassword("correct-horse-battery")
	if err != nil {
		t.Fatal(err)
	}
	u, err := db.CreateLocalUser(ctx, "alice", hash, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := db.GrantPlatformAdmin(ctx, u.ID, store.GrantedByCLI, time.Now()); err != nil {
		t.Fatal(err)
	}

	post := func(target string, form url.Values, cookies []*http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", "https://appd.example")
		for _, c := range cookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	login := post("/login", url.Values{"username": {"alice"}, "password": {"correct-horse-battery"}}, nil)
	cookies := login.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatalf("sign-in = %d with no session cookie", login.Code)
	}

	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/portal/servers", nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	m := regexp.MustCompile(`href="(/portal/servers/add\?tenant=\d+)"`).FindStringSubmatch(rec.Body.String())
	if m == nil {
		t.Fatalf("Servers page = %d without an Add server link", rec.Code)
	}

	rec = post(m[1], url.Values{"code": {"ABCD-EFGH"}}, cookies)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "invalid or expired") {
		t.Fatalf("lookup of an unknown code = %d %q, want 422 invalid or expired", rec.Code, rec.Body.String())
	}
}
