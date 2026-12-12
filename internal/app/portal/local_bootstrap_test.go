package portal_test

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/auth"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/portal"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
)

// localEnv is appd in local-account mode: a real auth service and portal over
// a fresh database, with no OIDC provider anywhere.
type localEnv struct {
	t       *testing.T
	db      *store.Store
	handler http.Handler
}

func newLocalEnv(t *testing.T) *localEnv {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "appd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err = db.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	svc, err := auth.New(auth.Config{Local: true, PublicURL: publicURL}, db, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	svc.Register(mux)
	portal.NewWithPublicURL(svc, db, slog.New(slog.DiscardHandler), publicURL, portal.WithLocalAccounts(svc)).Register(mux)
	return &localEnv{t: t, db: db, handler: mux}
}

// mint stores a bootstrap token and returns the raw value appd would print.
func (e *localEnv) mint(token string, expires time.Time) {
	e.t.Helper()
	if err := e.db.CreateBootstrapToken(e.t.Context(), store.BootstrapTokenHash(token), time.Now(), expires); err != nil {
		e.t.Fatal(err)
	}
}

// anonymous sends a request with no session cookie, as a first visitor has none.
func (e *localEnv) anonymous(method, target string, form url.Values, origin string) *httptest.ResponseRecorder {
	e.t.Helper()
	var body *strings.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	} else {
		body = strings.NewReader("")
	}
	req := httptest.NewRequestWithContext(e.t.Context(), method, target, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	req.RemoteAddr = "10.4.4.4:4000"
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	return rec
}

func (e *localEnv) adminCount() int {
	e.t.Helper()
	n, err := e.db.CountPlatformAdmins(e.t.Context())
	if err != nil {
		e.t.Fatal(err)
	}
	return n
}

func TestLocalBootstrapPageIsOpenToAnAnonymousVisitor(t *testing.T) {
	e := newLocalEnv(t)
	rec := e.anonymous(http.MethodGet, "/portal/bootstrap", nil, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("anonymous bootstrap = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{`action="/portal/bootstrap"`, `name="token"`, `name="username"`, `name="password"`, `type="password"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the first-account form lacks %q", want)
		}
	}
	if !strings.Contains(rec.Header().Get("Content-Security-Policy"), "script-src 'self'") {
		t.Error("the bootstrap page lacks the content security policy")
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q", rec.Header().Get("Cache-Control"))
	}
}

func TestLocalBootstrapCreatesTheFirstAdminAndSignsIn(t *testing.T) {
	e := newLocalEnv(t)
	const token = "AAAA-BBBB-CCCC-DDDD"
	e.mint(token, time.Now().Add(24*time.Hour))

	rec := e.anonymous(http.MethodPost, "/portal/bootstrap", url.Values{
		"token": {token}, "username": {"Alice"}, "password": {"a-long-enough-password"},
	}, publicURL)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/portal/" {
		t.Fatalf("first account = %d to %q", rec.Code, rec.Header().Get("Location"))
	}
	var session *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == "__Host-session" && c.Value != "" {
			session = c
		}
	}
	if session == nil {
		t.Fatal("the first account was not signed in")
	}
	// Signed in, the portal now opens, and the account is the platform admin.
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/portal/", nil)
	req.AddCookie(&http.Cookie{Name: session.Name, Value: session.Value})
	out := httptest.NewRecorder()
	e.handler.ServeHTTP(out, req)
	if out.Code != http.StatusOK || !strings.Contains(out.Body.String(), "alice") {
		t.Fatalf("/portal/ after bootstrap = %d: %q", out.Code, out.Body.String())
	}
	if e.adminCount() != 1 {
		t.Fatalf("platform admins = %d, want 1", e.adminCount())
	}
	// The page is closed now that an admin exists.
	if rec := e.anonymous(http.MethodGet, "/portal/bootstrap", nil, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("bootstrap page after setup = %d, want 404", rec.Code)
	}
}

func TestLocalBootstrapWrongTokenWritesNothing(t *testing.T) {
	e := newLocalEnv(t)
	e.mint("the-real-token", time.Now().Add(time.Hour))

	rec := e.anonymous(http.MethodPost, "/portal/bootstrap", url.Values{
		"token": {"a-wrong-token"}, "username": {"alice"}, "password": {"a-long-enough-password"},
	}, publicURL)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("wrong token = %d, want 422", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `role="alert"`) {
		t.Errorf("the error is not announced: %q", rec.Body.String())
	}
	if e.adminCount() != 0 {
		t.Fatal("a wrong token created an admin")
	}
	n, err := e.db.CountUsers(t.Context())
	if err != nil || n != 0 {
		t.Fatalf("users = %d, %v; a wrong token created an account", n, err)
	}
}

func TestLocalBootstrapIs404OnceAnAdminExists(t *testing.T) {
	e := newLocalEnv(t)
	// An admin from any source at all closes the page.
	u, err := e.db.CreateLocalUser(t.Context(), "root", "hash", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err = e.db.GrantPlatformAdmin(t.Context(), u.ID, store.GrantedByCLI, time.Now()); err != nil {
		t.Fatal(err)
	}
	if rec := e.anonymous(http.MethodGet, "/portal/bootstrap", nil, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("bootstrap page with an admin = %d, want 404", rec.Code)
	}
	if rec := e.anonymous(http.MethodPost, "/portal/bootstrap", url.Values{
		"token": {"x"}, "username": {"alice"}, "password": {"a-long-enough-password"},
	}, publicURL); rec.Code != http.StatusNotFound {
		t.Fatalf("bootstrap POST with an admin = %d, want 404", rec.Code)
	}
}

func TestLocalBootstrapReportsInputProblemsInPlace(t *testing.T) {
	e := newLocalEnv(t)
	e.mint("the-real-token", time.Now().Add(time.Hour))
	cases := map[string]struct {
		form url.Values
		want string
	}{
		"short password": {url.Values{"token": {"the-real-token"}, "username": {"alice"}, "password": {"short"}}, "at least 12"},
		"bad username":   {url.Values{"token": {"the-real-token"}, "username": {"a b"}, "password": {"a-long-enough-password"}}, "3 to 32 characters"},
	}
	for name, tc := range cases {
		rec := e.anonymous(http.MethodPost, "/portal/bootstrap", tc.form, publicURL)
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), tc.want) {
			t.Errorf("%s = %d, want 422 mentioning %q: %q", name, rec.Code, tc.want, rec.Body.String())
		}
	}
	// Neither refusal spent the token.
	if e.adminCount() != 0 {
		t.Fatal("a refused submission created an admin")
	}
}

func TestLocalBootstrapIsRateLimited(t *testing.T) {
	e := newLocalEnv(t)
	for i := range localBootstrapLimitForTest {
		if rec := e.anonymous(http.MethodPost, "/portal/bootstrap", url.Values{
			"token": {"wrong"}, "username": {"alice"}, "password": {"a-long-enough-password"},
		}, publicURL); rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("attempt %d = %d, want 422", i+1, rec.Code)
		}
	}
	rec := e.anonymous(http.MethodPost, "/portal/bootstrap", url.Values{
		"token": {"wrong"}, "username": {"alice"}, "password": {"a-long-enough-password"},
	}, publicURL)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("beyond the limit = %d, want 429", rec.Code)
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Error("429 without Retry-After")
	}
}

// localBootstrapLimitForTest mirrors the portal's attempt limit for one address.
const localBootstrapLimitForTest = 10

func TestOIDCModeKeepsTheSignedInBootstrapPage(t *testing.T) {
	// Without local accounts the portal is OIDC-only: the anonymous visitor is
	// sent to sign in, and the page has no account-creation form.
	e := newEnv(t, false)
	rec := e.serve(http.MethodGet, "/portal/bootstrap", nil, "")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("anonymous /portal/bootstrap = %d to %q, want 303 to /login", rec.Code, rec.Header().Get("Location"))
	}
	if _, body := e.get("/portal/bootstrap", nil); !strings.Contains(body, `name="token"`) || strings.Contains(body, `name="username"`) {
		t.Fatalf("the signed-in bootstrap page changed: %q", body)
	}
}
