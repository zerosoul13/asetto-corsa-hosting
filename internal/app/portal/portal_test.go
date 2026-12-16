package portal_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/auth"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/auth/authtest"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/portal"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
)

const publicURL = "https://appd.example"

// asMember downgrades every stored role to member, as a user invited to a
// tenant without admin rights would be.
type asMember struct{ *store.Store }

func (m asMember) TenantRole(ctx context.Context, userID, tenantID int64) (string, error) {
	if _, err := m.Store.TenantRole(ctx, userID, tenantID); err != nil {
		return "", err
	}
	return "member", nil
}

func (m asMember) ListTenants(ctx context.Context, userID int64) ([]store.TenantMembership, error) {
	items, err := m.Store.ListTenants(ctx, userID)
	for i := range items {
		items[i].Role = "member"
	}
	return items, err
}

func (m asMember) TenantForUser(ctx context.Context, userID, tenantID int64) (store.TenantMembership, error) {
	item, err := m.Store.TenantForUser(ctx, userID, tenantID)
	item.Role = "member"
	return item, err
}

type env struct {
	t       *testing.T
	idp     *authtest.Provider
	db      *store.Store
	handler http.Handler
	cookie  *http.Cookie
}

// fakeEvents records the approval events the portal's decision path emits.
type fakeEvents struct {
	requests []store.HostingRequest
	err      error
}

func (f *fakeEvents) HostingApproved(_ context.Context, request store.HostingRequest) error {
	f.requests = append(f.requests, request)
	return f.err
}

// configure edits the auth config before the service is built, so a test can
// make the signed-in user a platform admin or attach a fake consumer.
type configure func(*auth.Config, *authtest.Provider)

// asPlatformAdmin makes the signed-in identity a platform admin and attaches
// events as the approval consumer.
func asPlatformAdmin(events *fakeEvents) configure {
	return func(c *auth.Config, p *authtest.Provider) {
		c.PlatformAdmins = map[string]struct{}{p.Issuer + "|" + p.Subject: {}}
		if events != nil {
			c.Events = events
		}
	}
}

// hostingOff runs appd as it does by default: without -hosting-requests.
func hostingOff(c *auth.Config, _ *authtest.Provider) { c.HostingRequests = false }

// newEnv serves the portal behind real sign-in. member makes the signed-in
// user a plain member of their tenant instead of its owner.
func newEnv(t *testing.T, member bool, edits ...configure) *env {
	t.Helper()
	return newEnvFull(t, member, "", nil, nil, edits...)
}

// newEnvWith is newEnv with an explicit public URL for absolute links, such as
// team invitations, and a logger so a test can read what the portal logs.
func newEnvWith(t *testing.T, member bool, base string, log *slog.Logger, edits ...configure) *env {
	t.Helper()
	return newEnvFull(t, member, base, log, nil, edits...)
}

// newEnvServers is newEnv plus portal options, such as a fake agent channel.
func newEnvServers(t *testing.T, member bool, opts ...portal.Option) *env {
	t.Helper()
	return newEnvFull(t, member, "", nil, opts)
}

// newEnvFull builds every variant above.
func newEnvFull(t *testing.T, member bool, base string, log *slog.Logger, opts []portal.Option, edits ...configure) *env {
	t.Helper()
	return newEnvWrapped(t, member, base, log, opts, nil, edits...)
}

// newEnvWrapped is newEnvFull with the portal's store wrapped by wrap, when
// set, so a test can watch the portal's reads.
func newEnvWrapped(t *testing.T, member bool, base string, log *slog.Logger, opts []portal.Option, wrap func(*store.Store) portal.Store, edits ...configure) *env {
	t.Helper()
	idp := authtest.New()
	t.Cleanup(idp.Close)
	idp.RedirectURI = publicURL + "/auth/callback"
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "appd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err = db.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	cfg := auth.Config{
		Issuer: idp.Issuer, ClientID: authtest.WebClientID, ClientSecret: idp.ClientSecret,
		Audience: authtest.AccessAudience, PublicURL: publicURL, HostingRequests: true,
	}
	for _, edit := range edits {
		edit(&cfg, idp)
	}
	svc, err := auth.New(cfg, db, log)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HostingRequests {
		opts = append(opts, portal.WithHostingRequests())
	}
	var st portal.Store = db
	if wrap != nil {
		st = wrap(db)
	}
	if member {
		st = asMember{db}
	}
	mux := http.NewServeMux()
	svc.Register(mux)
	portal.NewWithPublicURL(svc, st, log, base, opts...).Register(mux)
	e := &env{t: t, idp: idp, db: db, handler: mux}
	e.signIn()
	return e
}

func (e *env) signIn() {
	e.t.Helper()
	rec := e.serve(http.MethodGet, "/login", nil, "")
	back, err := e.idp.Authorize(rec.Header().Get("Location"))
	if err != nil {
		e.t.Fatal(err)
	}
	u, _ := url.Parse(back)
	req := httptest.NewRequestWithContext(e.t.Context(), http.MethodGet, u.RequestURI(), nil)
	for _, c := range rec.Result().Cookies() {
		req.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
	}
	out := httptest.NewRecorder()
	e.handler.ServeHTTP(out, req)
	for _, c := range out.Result().Cookies() {
		if c.Name == "__Host-session" {
			e.cookie = c
		}
	}
	if e.cookie == nil {
		e.t.Fatalf("no session after sign-in: %d", out.Code)
	}
}

func (e *env) serve(method, target string, hdr map[string]string, body string) *httptest.ResponseRecorder {
	e.t.Helper()
	req := httptest.NewRequestWithContext(e.t.Context(), method, target, strings.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	return rec
}

// get is a signed-in GET and returns the status and body.
func (e *env) get(target string, hdr map[string]string) (int, string) {
	e.t.Helper()
	rec := e.getRec(target, hdr)
	return rec.Code, rec.Body.String()
}

func (e *env) getRec(target string, hdr map[string]string) *httptest.ResponseRecorder {
	e.t.Helper()
	req := httptest.NewRequestWithContext(e.t.Context(), http.MethodGet, target, nil)
	req.AddCookie(&http.Cookie{Name: e.cookie.Name, Value: e.cookie.Value})
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	return rec
}

func (e *env) post(target string, form url.Values, hdr map[string]string) *httptest.ResponseRecorder {
	e.t.Helper()
	req := httptest.NewRequestWithContext(e.t.Context(), http.MethodPost, target, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", publicURL)
	req.AddCookie(&http.Cookie{Name: e.cookie.Name, Value: e.cookie.Value})
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	return rec
}

var pages = []string{"/portal/", "/portal/servers", "/portal/team", "/portal/settings"}

func TestAnonymousVisitorsAreSentToLogin(t *testing.T) {
	e := newEnv(t, false)
	for _, p := range append(pages, "/portal/fragments/hosting-access") {
		rec := e.serve(http.MethodGet, p, nil, "")
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
			t.Errorf("anonymous %s = %d to %q, want 303 to /login", p, rec.Code, rec.Header().Get("Location"))
		}
	}
	rec := e.serve(http.MethodPost, "/portal/hosting-requests", map[string]string{"Origin": publicURL}, "purpose=x&region=us-east")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Errorf("anonymous POST = %d to %q, want 303 to /login", rec.Code, rec.Header().Get("Location"))
	}
}

func TestRootRedirectsToThePortal(t *testing.T) {
	e := newEnv(t, false)
	rec := e.getRec("/", nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/portal/" {
		t.Fatalf("/ = %d to %q, want 303 to /portal/", rec.Code, rec.Header().Get("Location"))
	}
}

func TestEveryPortalResponseCarriesSecurityHeaders(t *testing.T) {
	e := newEnv(t, true)
	cases := map[string]*httptest.ResponseRecorder{}
	for _, p := range append(pages, "/portal/fragments/hosting-access", "/portal/servers/status", "/portal/nope", "/portal/?tenant=999", "/portal/static/portal.css", "/portal/static/htmx.min.js") {
		cases[p] = e.getRec(p, nil)
	}
	cases["anonymous"] = e.serve(http.MethodGet, "/portal/", nil, "")
	cases["POST refused"] = e.post("/portal/hosting-requests", url.Values{"purpose": {"x"}, "region": {"us-east"}}, nil)
	for name, rec := range cases {
		h := rec.Header()
		csp := h.Get("Content-Security-Policy")
		for _, want := range []string{"default-src 'none'", "script-src 'self'", "frame-ancestors 'none'", "base-uri 'none'", "form-action 'self'", "style-src 'self'"} {
			if !strings.Contains(csp, want) {
				t.Errorf("%s: CSP %q lacks %q", name, csp, want)
			}
		}
		for _, bad := range []string{"unsafe-inline", "unsafe-eval", "*", "http:", "https:"} {
			if strings.Contains(csp, bad) {
				t.Errorf("%s: CSP %q contains %q", name, csp, bad)
			}
		}
		if h.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: X-Content-Type-Options = %q", name, h.Get("X-Content-Type-Options"))
		}
		if h.Get("Referrer-Policy") != "same-origin" {
			t.Errorf("%s: Referrer-Policy = %q", name, h.Get("Referrer-Policy"))
		}
		if !strings.HasPrefix(name, "/portal/static/") && h.Get("Cache-Control") != "no-store" {
			t.Errorf("%s: Cache-Control = %q, want no-store", name, h.Get("Cache-Control"))
		}
	}
}

func TestNavigationMarksTheCurrentPage(t *testing.T) {
	e := newEnv(t, false)
	for _, p := range pages {
		code, body := e.get(p, nil)
		if code != http.StatusOK {
			t.Fatalf("%s = %d", p, code)
		}
		current := regexp.MustCompile(`<a [^>]*aria-current="page"[^>]*>([^<]*)</a>`).FindAllStringSubmatch(body, -1)
		if len(current) != 1 {
			t.Fatalf("%s: %d aria-current items, want exactly 1", p, len(current))
		}
		if !strings.Contains(current[0][0], `href="`+strings.SplitN(p, "?", 2)[0]) {
			t.Errorf("%s: aria-current marks %q", p, current[0][0])
		}
	}
}

func TestPagesHaveLandmarksSkipLinkAndHeading(t *testing.T) {
	e := newEnv(t, false)
	for _, p := range pages {
		_, body := e.get(p, nil)
		checks := map[string]string{
			"html lang":        `<html lang="en"`,
			"viewport":         `name="viewport"`,
			"banner":           `<header`,
			"primary nav":      `<nav aria-label="Primary"`,
			"main landmark":    `<main id="main"`,
			"skip link":        `<a class="skip" href="#main">Skip to content</a>`,
			"sign out control": `action="/logout"`,
		}
		for name, want := range checks {
			if !strings.Contains(body, want) {
				t.Errorf("%s: missing %s (%q)", p, name, want)
			}
		}
		if n := strings.Count(body, "<h1"); n != 1 {
			t.Errorf("%s: %d h1 elements, want 1", p, n)
		}
		if strings.Index(body, `class="skip"`) > strings.Index(body, "<nav") {
			t.Errorf("%s: the skip link must come before the navigation", p)
		}
		if !regexp.MustCompile(`<title>[^<]+</title>`).MatchString(body) {
			t.Errorf("%s: no title", p)
		}
	}
}

func TestFormControlsAreLabelled(t *testing.T) {
	e := newEnv(t, false)
	_, body := e.get("/portal/", nil)
	controls := regexp.MustCompile(`<(?:input|select|textarea)\b[^>]*\bid="([^"]+)"`).FindAllStringSubmatch(body, -1)
	if len(controls) < 2 {
		t.Fatalf("owner overview has %d controls, want the request form's", len(controls))
	}
	for _, c := range controls {
		if !strings.Contains(body, `<label for="`+c[1]+`"`) {
			t.Errorf("control #%s has no label", c[1])
		}
	}
	for _, c := range regexp.MustCompile(`<(?:input|select|textarea)\b[^>]*>`).FindAllString(body, -1) {
		if !strings.Contains(c, ` id="`) && !strings.Contains(c, `type="hidden"`) {
			t.Errorf("control without id: %s", c)
		}
	}
}

func TestPagesLoadNothingFromOutsideAndRunNoInlineCode(t *testing.T) {
	e := newEnv(t, false)
	for _, p := range pages {
		_, body := e.get(p, nil)
		for _, m := range regexp.MustCompile(`<script\b([^>]*)>([^<]*)</script>`).FindAllStringSubmatch(body, -1) {
			if !strings.Contains(m[1], `src="/portal/static/`) || strings.TrimSpace(m[2]) != "" {
				t.Errorf("%s: script that is not an embedded file: %s", p, m[0])
			}
		}
		for _, sheet := range []string{"tokens.css", "base.css", "portal.css"} {
			if !strings.Contains(body, `<link rel="stylesheet" href="/portal/static/`+sheet+`">`) {
				t.Errorf("%s does not link %s", p, sheet)
			}
		}
		if regexp.MustCompile(`(?i)\son[a-z]+\s*=`).MatchString(body) || strings.Contains(body, " style=") || strings.Contains(body, "<style") {
			t.Errorf("%s: inline handler or style", p)
		}
		for _, m := range regexp.MustCompile(`(?:src|href)="(https?:)?//[^"]*"`).FindAllString(body, -1) {
			t.Errorf("%s: external reference %s", p, m)
		}
		if !strings.Contains(body, `<meta name="htmx-config" content='{`) ||
			!strings.Contains(body, `"allowEval":false`) || !strings.Contains(body, `"selfRequestsOnly":true`) ||
			!strings.Contains(body, `"allowScriptTags":false`) || !strings.Contains(body, `"includeIndicatorStyles":false`) {
			t.Errorf("%s: htmx is not configured to avoid eval, scripts and inline styles", p)
		}
	}
}

func TestOwnerGetsActionsAndMemberDoesNot(t *testing.T) {
	owner := newEnv(t, false)
	member := newEnv(t, true)

	_, ownerOverview := owner.get("/portal/", nil)
	_, memberOverview := member.get("/portal/", nil)
	for _, want := range []string{`action="/portal/hosting-requests`, `name="purpose"`, `name="region"`, "Request hosting access"} {
		if !strings.Contains(ownerOverview, want) {
			t.Errorf("owner overview lacks %q", want)
		}
		if strings.Contains(memberOverview, want) {
			t.Errorf("member overview contains %q", want)
		}
	}
	if !strings.Contains(ownerOverview, "Owner") || !strings.Contains(memberOverview, "Member") {
		t.Error("the page does not state the role")
	}
	if strings.Contains(memberOverview, "<form action=\"/portal/hosting") || strings.Contains(memberOverview, `hx-post`) {
		t.Error("member overview has a write form")
	}

	_, ownerNav := owner.get("/portal/team", nil)
	_, memberNav := member.get("/portal/team", nil)
	if !strings.Contains(ownerNav, `href="/portal/settings`) {
		t.Error("owner navigation lacks Settings")
	}
	if strings.Contains(memberNav, `/portal/settings`) {
		t.Error("member navigation links to Settings")
	}
}

func TestMemberIsRefusedWhatTheyCannotDo(t *testing.T) {
	e := newEnv(t, true)
	if code, _ := e.get("/portal/settings", nil); code != http.StatusForbidden {
		t.Errorf("member Settings = %d, want 403", code)
	}
	form := url.Values{"purpose": {"A club server"}, "region": {"us-east"}}
	for name, hdr := range map[string]map[string]string{"page": nil, "htmx": {"HX-Request": "true"}} {
		rec := e.post("/portal/hosting-requests", form, hdr)
		if rec.Code != http.StatusForbidden {
			t.Errorf("member POST (%s) = %d, want 403", name, rec.Code)
		}
	}
	rec := e.getRec("/portal/fragments/hosting-access", map[string]string{"HX-Request": "true"})
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "name=\"purpose\"") {
		t.Errorf("member fragment = %d, with form: %v", rec.Code, strings.Contains(rec.Body.String(), "purpose"))
	}
	requests, err := e.db.ListTenantHostingRequests(t.Context(), 1)
	if err != nil || len(requests) != 0 {
		t.Fatalf("a refused member left %d requests (%v)", len(requests), err)
	}
}

func TestOwnerRequestsHostingAccessWithAndWithoutHtmx(t *testing.T) {
	e := newEnv(t, false)
	form := url.Values{"purpose": {"A club server"}, "region": {"eu-west"}}

	rec := e.post("/portal/hosting-requests", form, nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/portal/?tenant=1#hosting-access" {
		t.Fatalf("page POST = %d to %q", rec.Code, rec.Header().Get("Location"))
	}
	_, body := e.get("/portal/?tenant=1", nil)
	if !strings.Contains(body, "Pending") || !strings.Contains(body, "A club server") {
		t.Errorf("overview does not show the pending request: %s", body)
	}
	if strings.Contains(body, `name="purpose"`) {
		t.Error("the form is offered again while a request is pending")
	}

	again := e.post("/portal/hosting-requests", form, map[string]string{"HX-Request": "true"})
	if again.Code != http.StatusUnprocessableEntity || !strings.Contains(again.Body.String(), `role="alert"`) {
		t.Fatalf("duplicate = %d %q, want 422 with an alert", again.Code, again.Body.String())
	}
}

func TestHtmxRequestGetsAFragmentAndPageRequestGetsAPage(t *testing.T) {
	e := newEnv(t, false)
	rec := e.post("/portal/hosting-requests?tenant=1", url.Values{"purpose": {"Weekly races"}, "region": {"us-west"}}, map[string]string{"HX-Request": "true"})
	body := rec.Body.String()
	if rec.Code != http.StatusOK || strings.Contains(body, "<html") || !strings.Contains(body, `id="hosting-access"`) || !strings.Contains(body, "Pending") {
		t.Fatalf("htmx POST = %d %q, want a fragment showing Pending", rec.Code, body)
	}
	code, frag := e.get("/portal/fragments/hosting-access?tenant=1", map[string]string{"HX-Request": "true"})
	if code != http.StatusOK || strings.Contains(frag, "<html") || !strings.Contains(frag, "Weekly races") {
		t.Fatalf("fragment = %d %q", code, frag)
	}
}

func TestInvalidHostingRequestShowsAnAccessibleError(t *testing.T) {
	e := newEnv(t, false)
	rec := e.post("/portal/hosting-requests", url.Values{"purpose": {""}, "region": {"mars"}}, map[string]string{"HX-Request": "true"})
	body := rec.Body.String()
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(body, `role="alert"`) || !strings.Contains(body, `aria-describedby=`) {
		t.Fatalf("invalid = %d %q", rec.Code, body)
	}
	plain := e.post("/portal/hosting-requests", url.Values{"purpose": {""}, "region": {"mars"}}, nil)
	if plain.Code != http.StatusUnprocessableEntity || !strings.Contains(plain.Body.String(), "<html") {
		t.Fatalf("invalid page POST = %d, want 422 with the full page", plain.Code)
	}
}

func TestCrossOriginWritesAreRefused(t *testing.T) {
	e := newEnv(t, false)
	rec := e.post("/portal/hosting-requests", url.Values{"purpose": {"x"}, "region": {"us-east"}}, map[string]string{"Origin": "https://evil.example"})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin POST = %d, want 403", rec.Code)
	}
	// The servers page's command POST is cookie-authenticated too, so it gets
	// the same Origin check rather than a second implementation of it.
	servers := newServersEnv(t, false)
	servers.addServer("srv-1", "vm-1", 1)
	bad := servers.post("/portal/servers/srv-1/start?tenant=1", url.Values{}, map[string]string{"Origin": "https://evil.example"})
	if bad.Code != http.StatusForbidden {
		t.Fatalf("cross-origin command = %d, want 403", bad.Code)
	}
	if calls := servers.channel.calls(); len(calls) != 0 {
		t.Fatalf("a cross-origin command reached the agent: %v", calls)
	}
}

func TestTenantSelectionIsScopedToMemberships(t *testing.T) {
	e := newEnv(t, false)
	for _, target := range []string{"/portal/?tenant=999", "/portal/?tenant=abc", "/portal/?tenant=0", "/portal/fragments/hosting-access?tenant=999"} {
		if code, _ := e.get(target, nil); code != http.StatusNotFound {
			t.Errorf("%s = %d, want 404", target, code)
		}
	}
	if rec := e.post("/portal/hosting-requests?tenant=999", url.Values{"purpose": {"x"}, "region": {"us-east"}}, nil); rec.Code != http.StatusNotFound {
		t.Errorf("POST to a tenant the user is not in = %d, want 404", rec.Code)
	}
}

func TestUnknownPortalPathIs404(t *testing.T) {
	e := newEnv(t, false)
	if code, _ := e.get("/portal/nope", nil); code != http.StatusNotFound {
		t.Fatalf("/portal/nope = %d, want 404", code)
	}
}

func TestPlaceholderPagesSayWhatIsMissing(t *testing.T) {
	e := newEnv(t, false)
	_, servers := e.get("/portal/servers", nil)
	if !strings.Contains(servers, "No server yet. A platform admin enrolls one (issue #61).") {
		t.Errorf("Servers page does not state its empty state: %s", servers)
	}
	if strings.Contains(servers, "Coming with issue #50") {
		t.Error("the Servers page still shows the old placeholder")
	}
	_, team := e.get("/portal/team", nil)
	if strings.Contains(team, "Coming with issue #40") || strings.Contains(team, "placeholder") {
		t.Errorf("Team page is still a placeholder: %s", team)
	}
}

func TestSignedInNameIsEscaped(t *testing.T) {
	e := newEnv(t, false)
	_, body := e.get("/portal/", nil)
	if !strings.Contains(body, "Test Driver") {
		t.Fatalf("the account name is not shown")
	}
	if strings.Contains(body, "<script>alert") {
		t.Fatal("unescaped markup")
	}
}

func TestStaticAssetsAreServedWithoutSignIn(t *testing.T) {
	e := newEnv(t, false)
	for path, ctype := range map[string]string{"/portal/static/portal.css": "text/css", "/portal/static/tokens.css": "text/css", "/portal/static/base.css": "text/css", "/portal/static/htmx.min.js": "text/javascript"} {
		rec := e.serve(http.MethodGet, path, nil, "")
		if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), ctype) {
			t.Errorf("%s = %d %q", path, rec.Code, rec.Header().Get("Content-Type"))
		}
	}
	if rec := e.serve(http.MethodGet, "/portal/static/", nil, ""); rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), "htmx") {
		t.Error("static directory is listed")
	}
	if rec := e.serve(http.MethodGet, "/portal/static/missing.js", nil, ""); rec.Code != http.StatusNotFound {
		t.Errorf("missing asset = %d", rec.Code)
	}
}

// htmxSHA256 pins the vendored htmx 2.0.11 dist/htmx.min.js. Changing the file
// without changing this constant, and the recorded checksum, fails the build.
const (
	htmxVersion = "2.0.11"
	htmxSHA256  = "d6fdc75f204e6bdefa99b69bf1e6d4ac69b8a364f77929f45c13476b4000f717"
)

func TestVendoredHtmxMatchesItsPinnedHash(t *testing.T) {
	e := newEnv(t, false)
	rec := e.serve(http.MethodGet, "/portal/static/htmx.min.js", nil, "")
	res := rec.Result()
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	if got := hex.EncodeToString(sum[:]); got != htmxSHA256 {
		t.Fatalf("served htmx sha256 = %s, want %s (htmx %s)", got, htmxSHA256, htmxVersion)
	}
	rec = e.serve(http.MethodGet, "/portal/static/htmx.min.js.sha256", nil, "")
	if !strings.Contains(rec.Body.String(), htmxSHA256+"  htmx.min.js") || !strings.Contains(rec.Body.String(), "htmx "+htmxVersion) {
		t.Fatalf("recorded checksum file disagrees with the pin: %q", rec.Body.String())
	}
	if !strings.HasPrefix(string(b), "var htmx=function(){") {
		t.Error("not the htmx 2 distribution file")
	}
}

func TestTenantLinksCarryTheTenant(t *testing.T) {
	e := newEnv(t, false)
	_, body := e.get("/portal/", nil)
	for _, p := range pages {
		if !strings.Contains(body, `href="`+p+`?tenant=`+strconv.Itoa(1)+`"`) {
			t.Errorf("navigation lacks a link to %s for tenant 1", p)
		}
	}
}

// requestHosting posts the overview form and returns the id of the pending
// request it created.
func (e *env) requestHosting(purpose string) int64 {
	e.t.Helper()
	rec := e.post("/portal/hosting-requests", url.Values{"purpose": {purpose}, "region": {"us-east"}}, nil)
	if rec.Code != http.StatusSeeOther {
		e.t.Fatalf("request hosting = %d %q", rec.Code, rec.Body.String())
	}
	requests, err := e.db.ListTenantHostingRequests(e.t.Context(), 1)
	if err != nil || len(requests) == 0 || requests[0].State != store.StatePending {
		e.t.Fatalf("tenant requests = %+v, %v", requests, err)
	}
	return requests[0].ID
}

func (e *env) decide(id int64, action string, hdr map[string]string) *httptest.ResponseRecorder {
	e.t.Helper()
	return e.post("/portal/admin/requests/"+strconv.FormatInt(id, 10)+"/"+action, url.Values{}, hdr)
}

func TestPlatformAdminSeesRequestsNavAndPage(t *testing.T) {
	e := newEnv(t, false, asPlatformAdmin(nil))
	code, overview := e.get("/portal/", nil)
	if code != http.StatusOK || !strings.Contains(overview, `href="/portal/admin/requests"`) {
		t.Fatalf("admin overview = %d, no Requests link: %q", code, overview)
	}

	e.requestHosting("Friday club racing")
	rec := e.getRec("/portal/admin/requests", nil)
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("admin requests = %d %q", rec.Code, body)
	}
	for _, want := range []string{
		"<title>Requests", `aria-current="page">Requests</a>`,
		"Hosting requests", "Friday club racing", "Personal", "Test Driver", "us-east",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("requests page lacks %q", want)
		}
	}
}

func TestNonAdminHasNoRequestsNavAndIsRefused(t *testing.T) {
	for name, member := range map[string]bool{"member": true, "owner": false} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, member)
			_, body := e.get("/portal/", nil)
			if strings.Contains(body, "/portal/admin/requests") {
				t.Errorf("non-admin overview links to Requests")
			}
			rec := e.getRec("/portal/admin/requests", nil)
			if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "Forbidden") {
				t.Fatalf("non-admin page = %d, want the 403 page", rec.Code)
			}
			if !strings.Contains(rec.Body.String(), `<html lang="en"`) {
				t.Errorf("403 is not the portal page: %q", rec.Body.String())
			}
		})
	}

	e := newEnv(t, false)
	id := e.requestHosting("A club server")
	for _, action := range []string{"approve", "deny"} {
		if rec := e.decide(id, action, nil); rec.Code != http.StatusForbidden {
			t.Errorf("non-admin %s = %d, want 403", action, rec.Code)
		}
		if rec := e.decide(id, action, map[string]string{"HX-Request": "true"}); rec.Code != http.StatusForbidden {
			t.Errorf("non-admin htmx %s = %d, want 403", action, rec.Code)
		}
	}
	requests, err := e.db.ListTenantHostingRequests(t.Context(), 1)
	if err != nil || len(requests) != 1 || requests[0].State != store.StatePending {
		t.Fatalf("a refused non-admin changed the request: %+v, %v", requests, err)
	}
}

func TestApproveEmitsOneEventAndShowsApproved(t *testing.T) {
	events := &fakeEvents{}
	e := newEnv(t, false, asPlatformAdmin(events))
	id := e.requestHosting("Friday club racing")

	rec := e.decide(id, "approve", map[string]string{"HX-Request": "true"})
	body := rec.Body.String()
	if rec.Code != http.StatusOK || strings.Contains(body, "<html") {
		t.Fatalf("htmx approve = %d %q", rec.Code, body)
	}
	if !strings.Contains(body, "state-label\">Approved") || !strings.Contains(body, `id="request-`+strconv.FormatInt(id, 10)+`"`) {
		t.Fatalf("row does not show the approval: %q", body)
	}
	if len(events.requests) != 1 || events.requests[0].ID != id || events.requests[0].State != store.StateApproved {
		t.Fatalf("approval events = %+v, want exactly one for request %d", events.requests, id)
	}

	// A second decision is refused, names the state, and emits nothing more.
	again := e.decide(id, "deny", map[string]string{"HX-Request": "true"})
	if again.Code != http.StatusOK || !strings.Contains(again.Body.String(), "Already decided: approved") {
		t.Fatalf("second decision row = %d %q", again.Code, again.Body.String())
	}
	plain := e.decide(id, "approve", nil)
	if plain.Code != http.StatusConflict || !strings.Contains(plain.Body.String(), "Already decided: approved") {
		t.Fatalf("second decision page = %d %q", plain.Code, plain.Body.String())
	}
	if !strings.Contains(plain.Body.String(), `<html lang="en"`) {
		t.Errorf("the 409 is not the portal page")
	}
	if len(events.requests) != 1 {
		t.Fatalf("events after repeated decisions = %d, want 1", len(events.requests))
	}

	code, overview := e.get("/portal/", nil)
	if code != http.StatusOK || !strings.Contains(overview, "Approved") || !strings.Contains(overview, "Decided") {
		t.Fatalf("overview after approval = %d: %q", code, overview)
	}
}

func TestDenyEmitsNoEvent(t *testing.T) {
	events := &fakeEvents{}
	e := newEnv(t, false, asPlatformAdmin(events))
	id := e.requestHosting("A club server")

	rec := e.decide(id, "deny", map[string]string{"HX-Request": "true"})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "state-label\">Denied") {
		t.Fatalf("deny = %d %q", rec.Code, rec.Body.String())
	}
	if len(events.requests) != 0 {
		t.Fatalf("deny emitted %+v", events.requests)
	}
	code, body := e.get("/portal/?tenant=1", nil)
	if code != http.StatusOK || !strings.Contains(body, "Denied") || !strings.Contains(body, "You can submit a new one") {
		t.Fatalf("overview after denial = %d: %q", code, body)
	}
	if !strings.Contains(body, `name="purpose"`) {
		t.Error("a denied tenant is not offered the form again")
	}
}

func TestRequestsFilterShowsOneState(t *testing.T) {
	e := newEnv(t, false, asPlatformAdmin(nil))
	id := e.requestHosting("Friday club racing")
	if rec := e.decide(id, "approve", nil); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/portal/admin/requests" {
		t.Fatalf("page approve = %d to %q", rec.Code, rec.Header().Get("Location"))
	}

	code, approved := e.get("/portal/admin/requests?state=approved", nil)
	if code != http.StatusOK || !strings.Contains(approved, "Friday club racing") || !strings.Contains(approved, "Hosting requests: Approved") {
		t.Fatalf("approved filter = %d: %q", code, approved)
	}
	if !strings.Contains(approved, `href="/portal/admin/requests?state=approved" aria-current="true"`) {
		t.Errorf("the approved filter is not marked current")
	}
	code, pending := e.get("/portal/admin/requests", nil)
	if code != http.StatusOK || strings.Contains(pending, "Friday club racing") || !strings.Contains(pending, "No Pending requests") {
		t.Fatalf("default pending list = %d: %q", code, pending)
	}
	if code, body := e.get("/portal/admin/requests?state=denied", nil); code != http.StatusOK || !strings.Contains(body, "No Denied requests") {
		t.Errorf("denied filter = %d: %q", code, body)
	}
	if code, _ := e.get("/portal/admin/requests?state=bogus", nil); code != http.StatusNotFound {
		t.Errorf("bogus state = %d, want 404", code)
	}
}

func TestRequestDecisionOnUnknownOrInvalidTargets(t *testing.T) {
	e := newEnv(t, false, asPlatformAdmin(nil))
	for _, target := range []string{
		"/portal/admin/requests/99999/approve",
		"/portal/admin/requests/0/deny",
		"/portal/admin/requests/abc/approve",
		"/portal/admin/requests/1/publish",
	} {
		rec := e.post(target, url.Values{}, nil)
		if rec.Code != http.StatusNotFound {
			t.Errorf("POST %s = %d, want 404", target, rec.Code)
		}
	}
}

func TestRequestsFragmentsCarrySecurityHeadersAndAreAccessible(t *testing.T) {
	e := newEnv(t, false, asPlatformAdmin(nil))
	id := e.requestHosting("Friday club racing")

	page := e.getRec("/portal/admin/requests", nil)
	row := e.decide(id, "approve", map[string]string{"HX-Request": "true"})
	for name, rec := range map[string]*httptest.ResponseRecorder{"page": page, "row": row} {
		h := rec.Header()
		if csp := h.Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") {
			t.Errorf("%s: CSP %q lacks script-src 'self'", name, csp)
		}
		if h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Cache-Control") != "no-store" {
			t.Errorf("%s: headers = %v", name, h)
		}
		if regexp.MustCompile(`(?i)\son[a-z]+\s*=`).MatchString(rec.Body.String()) || strings.Contains(rec.Body.String(), " style=") {
			t.Errorf("%s: inline handler or style", name)
		}
		for _, m := range regexp.MustCompile(`<script\b([^>]*)>([^<]*)</script>`).FindAllStringSubmatch(rec.Body.String(), -1) {
			if !strings.Contains(m[1], `src="/portal/static/`) || strings.TrimSpace(m[2]) != "" {
				t.Errorf("%s: script that is not an embedded file: %s", name, m[0])
			}
		}
	}

	body := page.Body.String()
	if !strings.Contains(body, "<caption>Hosting requests: Pending</caption>") {
		t.Errorf("the table has no caption: %q", body)
	}
	if n := strings.Count(body, `<th scope="col">`); n != 7 {
		t.Errorf("%d scoped column headers, want 7", n)
	}
	for _, want := range []string{
		`aria-label="Approve request from Personal"`,
		`aria-label="Deny request from Personal"`,
		`action="/portal/admin/requests/` + strconv.FormatInt(id, 10) + `/approve"`,
		`method="post"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("requests page lacks %q", want)
		}
	}
	if strings.Contains(body, `hx-get`) {
		t.Error("decision controls must not be htmx GETs")
	}
}

func TestCrossOriginDecisionIsRefused(t *testing.T) {
	events := &fakeEvents{}
	e := newEnv(t, false, asPlatformAdmin(events))
	id := e.requestHosting("A club server")
	rec := e.decide(id, "approve", map[string]string{"Origin": "https://evil.example"})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin approve = %d, want 403", rec.Code)
	}
	if len(events.requests) != 0 {
		t.Fatalf("a cross-origin write emitted %+v", events.requests)
	}
}

func TestAnonymousRequestsPageSendsToLogin(t *testing.T) {
	e := newEnv(t, false, asPlatformAdmin(nil))
	rec := e.serve(http.MethodGet, "/portal/admin/requests", nil, "")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("anonymous = %d to %q", rec.Code, rec.Header().Get("Location"))
	}
}

// Without -hosting-requests the request step is paused until provisioning
// exists (issue #47, issue #49): the portal serves none of its routes and shows
// none of its UI, for every role.
func TestHostingRequestStepIsOffByDefault(t *testing.T) {
	for _, role := range []string{"owner", "member", "platform admin"} {
		var e *env
		switch role {
		case "owner":
			e = newEnv(t, false, hostingOff)
		case "member":
			e = newEnv(t, true, hostingOff)
		default:
			e = newEnv(t, false, hostingOff, asPlatformAdmin(nil))
		}
		hdr := map[string]string{"Origin": publicURL}
		for _, target := range []string{"/portal/admin/requests", "/portal/admin/requests?state=approved", "/portal/fragments/hosting-access"} {
			if code, _ := e.get(target, nil); code != http.StatusNotFound {
				t.Errorf("%s: GET %s = %d, want 404", role, target, code)
			}
		}
		for _, target := range []string{"/portal/hosting-requests", "/portal/admin/requests/1/approve", "/portal/admin/requests/1/deny"} {
			if rec := e.post(target, url.Values{"purpose": {"x"}, "region": {"us-east"}}, hdr); rec.Code != http.StatusNotFound {
				t.Errorf("%s: POST %s = %d, want 404", role, target, rec.Code)
			}
		}
		for _, page := range pages {
			code, body := e.get(page, nil)
			if code != http.StatusOK {
				continue
			}
			for _, gone := range []string{"Hosting access", "Request hosting access", "hosting-requests", `name="purpose"`, "/portal/admin/requests", ">Requests<"} {
				if strings.Contains(body, gone) {
					t.Errorf("%s: %s still shows %q", role, page, gone)
				}
			}
		}
	}
}

// With the flag on, the same admin sees the UI that is hidden above.
func TestHostingRequestStepIsOnWithTheFlag(t *testing.T) {
	e := newEnv(t, false, asPlatformAdmin(nil))
	_, body := e.get("/portal/", nil)
	for _, want := range []string{"Hosting access", `name="purpose"`, `href="/portal/admin/requests"`} {
		if !strings.Contains(body, want) {
			t.Errorf("overview with the flag on lacks %q", want)
		}
	}
}
