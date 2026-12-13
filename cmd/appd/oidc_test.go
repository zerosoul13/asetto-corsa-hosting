package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/auth/authtest"
)

func secretFile(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "client-secret")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func oidcArgs(t *testing.T, extra ...string) []string {
	t.Helper()
	args := []string{
		"-db", filepath.Join(t.TempDir(), "appd.db"),
		"-oidc-issuer", "https://idp.example", "-oidc-client-id", "appd",
		"-oidc-client-secret-file", secretFile(t, "s3cret-value\n"),
		"-public-url", "https://appd.example", "-oidc-audience", "appd-api",
	}
	return append(args, extra...)
}

func TestParseConfigOIDCOffByDefault(t *testing.T) {
	c, err := parseConfig([]string{"-db", filepath.Join(t.TempDir(), "appd.db")}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if c.oidc.enabled() {
		t.Fatal("sign-in enabled without -oidc-issuer")
	}
}

func TestParseConfigOIDCReadsSecret(t *testing.T) {
	c, err := parseConfig(oidcArgs(t), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if !c.oidc.enabled() || c.oidc.secret != "s3cret-value" {
		t.Fatalf("oidc = %+v", c.oidc)
	}
	ac := c.oidc.authConfig()
	if ac.Issuer != "https://idp.example" || ac.ClientID != "appd" || ac.PublicURL != "https://appd.example" {
		t.Errorf("auth config = %+v", ac)
	}
	if ac.Audience != "appd-api" {
		t.Errorf("audience = %q", ac.Audience)
	}
}

func TestParseConfigOIDCValidation(t *testing.T) {
	db := filepath.Join(t.TempDir(), "appd.db")
	empty := filepath.Join(t.TempDir(), "empty")
	_ = os.WriteFile(empty, nil, 0o600)
	tests := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{"client id without issuer", []string{"-db", db, "-oidc-client-id", "x"}, "require -oidc-issuer"},
		{"public url without issuer", []string{"-db", db, "-public-url", "https://a.example"}, "require -oidc-issuer"},
		{"missing client id", []string{"-db", db, "-oidc-issuer", "https://i.example", "-oidc-client-secret-file", secretFile(t, "x"), "-public-url", "https://a.example"}, "-oidc-client-id"},
		{"missing secret file", []string{"-db", db, "-oidc-issuer", "https://i.example", "-oidc-client-id", "c", "-public-url", "https://a.example"}, "-oidc-client-secret-file"},
		{"missing public url", []string{"-db", db, "-oidc-issuer", "https://i.example", "-oidc-client-id", "c", "-oidc-client-secret-file", secretFile(t, "x")}, "-public-url"},
		{"missing audience", []string{"-db", db, "-oidc-issuer", "https://i.example", "-oidc-client-id", "c", "-oidc-client-secret-file", secretFile(t, "x"), "-public-url", "https://a.example"}, "-oidc-audience"},
		{"audience is the client id", oidcArgs(t, "-oidc-audience", "appd"), "audience must differ"},
		{"http issuer", oidcArgs(t, "-oidc-issuer", "http://idp.example"), "https"},
		{"http public url", oidcArgs(t, "-public-url", "http://appd.example"), "https"},
		{"secret file missing", oidcArgs(t, "-oidc-client-secret-file", filepath.Join(t.TempDir(), "nope")), "-oidc-client-secret-file"},
		{"secret file empty", oidcArgs(t, "-oidc-client-secret-file", empty), "empty"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parseConfig(tt.args, io.Discard)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

func TestAuthRoutesOffWithoutIssuer(t *testing.T) {
	routes, err := authRoutes(config{}, nil, nil, nil)
	if err != nil || routes != nil {
		t.Fatalf("routes = %v, err = %v", routes, err)
	}
	rec := httptest.NewRecorder()
	newHandler(openMigrated(t), nil, routes...).ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/login", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("/login with sign-in off = %d, want 404", rec.Code)
	}
	rec = httptest.NewRecorder()
	newHandler(openMigrated(t), nil, routes...).ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/portal/", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("/portal/ with sign-in off = %d, want 404", rec.Code)
	}
}

func TestServerWithOIDCServesLoginAndGuardsTheAPI(t *testing.T) {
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
		t.Fatalf("/login = %d -> %q", rec.Code, rec.Header().Get("Location"))
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/me", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("/api/me anonymous = %d, want 401", rec.Code)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/portal/", nil))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("/portal/ anonymous = %d -> %q, want 303 to /login", rec.Code, rec.Header().Get("Location"))
	}
	if !strings.Contains(rec.Header().Get("Content-Security-Policy"), "script-src 'self'") {
		t.Fatal("portal response lacks the content security policy")
	}
}

func TestAuthRoutesRejectsBadConfig(t *testing.T) {
	_, err := authRoutes(config{oidc: oidcSettings{issuer: "http://idp.example"}}, nil, nil, nil)
	if err == nil {
		t.Fatal("expected an error")
	}
}

func TestParseConfigHostingRequests(t *testing.T) {
	c, err := parseConfig(oidcArgs(t), io.Discard)
	if err != nil || c.hostingRequests {
		t.Fatalf("default: hostingRequests = %v, err = %v, want off", c.hostingRequests, err)
	}
	c, err = parseConfig(oidcArgs(t, "-hosting-requests"), io.Discard)
	if err != nil || !c.hostingRequests {
		t.Fatalf("-hosting-requests: hostingRequests = %v, err = %v, want on", c.hostingRequests, err)
	}
	args := []string{"-db", filepath.Join(t.TempDir(), "appd.db"), "-hosting-requests"}
	if _, err = parseConfig(args, io.Discard); err == nil {
		t.Fatal("-hosting-requests accepted without -oidc-issuer")
	}
}

// The request step is off unless -hosting-requests is set: its portal route
// does not exist (404), where with the flag a signed-out visitor is sent to
// sign in (303).
func TestHostingRequestsFlagGatesTheRoutes(t *testing.T) {
	for _, on := range []bool{false, true} {
		idp := authtest.New()
		defer idp.Close()
		cfg := config{hostingRequests: on, oidc: oidcSettings{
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
		h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/portal/admin/requests", nil))
		want := http.StatusNotFound
		if on {
			want = http.StatusSeeOther
		}
		if rec.Code != want {
			t.Errorf("hostingRequests=%v: GET /portal/admin/requests = %d, want %d", on, rec.Code, want)
		}
	}
}

func TestPairingChannelIsNilWithoutAnAgentService(t *testing.T) {
	if pairingChannel(nil) != nil {
		t.Fatal("a nil service must stay a nil interface")
	}
	svc := agents.New(openMigrated(t), agents.Options{})
	t.Cleanup(svc.Close)
	if pairingChannel(svc) == nil {
		t.Fatal("a live service must be wired to the claim API")
	}
}
