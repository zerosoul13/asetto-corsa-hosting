package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func pageHandler(e *env) http.Handler {
	return e.svc.RequirePage(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, ok := UserFrom(r.Context())
		if !ok {
			http.Error(w, "no user", http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte("hello " + u.Name))
	}))
}

func serve(e *env, h http.Handler, b *browser, method, target string, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(e.t.Context(), method, target, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	for _, c := range b.cookies {
		req.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestRequirePageRedirectsAnonymousVisitorsToLogin(t *testing.T) {
	e := newEnv(t)
	rec := serve(e, pageHandler(e), e.browser(), http.MethodGet, "/portal/", nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("anonymous = %d to %q, want 303 to /login", rec.Code, rec.Header().Get("Location"))
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", rec.Header().Get("Cache-Control"))
	}
}

func TestRequirePageIgnoresBearerTokens(t *testing.T) {
	e := newEnv(t)
	rec := serve(e, pageHandler(e), e.browser(), http.MethodGet, "/portal/", bearer(e.idp.AccessToken()))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("bearer on a page = %d, want 303: pages are cookie sessions only", rec.Code)
	}
}

func TestRequirePageLetsASignedInUserThrough(t *testing.T) {
	e := newEnv(t)
	b := e.browser()
	b.signIn()
	rec := serve(e, pageHandler(e), b, http.MethodGet, "/portal/", nil)
	if rec.Code != http.StatusOK || rec.Body.String() != "hello Test Driver" {
		t.Fatalf("signed in = %d %q", rec.Code, rec.Body.String())
	}
}

func TestRequirePageRefusesCrossOriginWrites(t *testing.T) {
	e := newEnv(t)
	b := e.browser()
	b.signIn()
	h := pageHandler(e)
	if rec := serve(e, h, b, http.MethodPost, "/portal/x", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("POST without Origin = %d, want 403", rec.Code)
	}
	if rec := serve(e, h, b, http.MethodPost, "/portal/x", map[string]string{"Origin": "https://evil.example"}); rec.Code != http.StatusForbidden {
		t.Fatalf("POST from another origin = %d, want 403", rec.Code)
	}
	if rec := serve(e, h, b, http.MethodPost, "/portal/x", map[string]string{"Origin": publicURL}); rec.Code != http.StatusOK {
		t.Fatalf("same-origin POST = %d, want 200", rec.Code)
	}
}

func TestSignInLandsOnThePortal(t *testing.T) {
	e := newEnv(t)
	rec := e.browser().signIn()
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/portal/" {
		t.Fatalf("callback = %d to %q, want 303 to /portal/", rec.Code, rec.Header().Get("Location"))
	}
}
