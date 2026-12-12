package portal_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
)

// mintToken stores a bootstrap token and returns the raw token, which is what
// appd would have printed at startup.
func (e *env) mintToken(token string, expires time.Time) {
	e.t.Helper()
	now := time.Now()
	if err := e.db.CreateBootstrapToken(e.t.Context(), store.BootstrapTokenHash(token), now, expires); err != nil {
		e.t.Fatal(err)
	}
}

// isAdmin reports whether the signed-in user now holds a platform-admin grant.
func (e *env) isAdmin() bool {
	e.t.Helper()
	u, err := e.db.ResolveUser(e.t.Context(), e.idp.Issuer, e.idp.Subject, e.idp.Email, e.idp.Name, time.Now())
	if err != nil {
		e.t.Fatal(err)
	}
	ok, err := e.db.PlatformAdminExists(e.t.Context(), u.ID)
	if err != nil {
		e.t.Fatal(err)
	}
	return ok
}

func TestBootstrapPageIsOpenWhileNobodyIsAnAdmin(t *testing.T) {
	e := newEnv(t, false)
	code, body := e.get("/portal/bootstrap", nil)
	if code != http.StatusOK {
		t.Fatalf("bootstrap page = %d, want 200", code)
	}
	for _, want := range []string{`action="/portal/bootstrap"`, `name="token"`, `<label for="token">`} {
		if !strings.Contains(body, want) {
			t.Errorf("bootstrap page lacks %q", want)
		}
	}
}

func TestBootstrapRedemptionMakesTheUserAnAdmin(t *testing.T) {
	e := newEnv(t, false)
	const token = "AAAA-BBBB-CCCC-DDDD"
	e.mintToken(token, time.Now().Add(24*time.Hour))
	if e.isAdmin() {
		t.Fatal("the user is an admin before redeeming")
	}

	rec := e.post("/portal/bootstrap", url.Values{"token": {token}}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("redeem = %d %q", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "You are now a platform admin") {
		t.Errorf("success page does not confirm: %q", rec.Body.String())
	}
	if !e.isAdmin() {
		t.Fatal("redeeming the token did not grant platform admin")
	}

	// The Requests link appears now that the caller is an admin, and the
	// bootstrap page itself is gone.
	if code, body := e.get("/portal/", nil); code != http.StatusOK || !strings.Contains(body, `href="/portal/admin/requests"`) {
		t.Fatalf("overview after bootstrap = %d, admin nav missing", code)
	}
	if code, _ := e.get("/portal/bootstrap", nil); code != http.StatusNotFound {
		t.Fatalf("bootstrap page after an admin exists = %d, want 404", code)
	}
}

func TestBootstrapWrongTokenIsRefusedGenerically(t *testing.T) {
	e := newEnv(t, false)
	e.mintToken("the-real-token", time.Now().Add(time.Hour))

	rec := e.post("/portal/bootstrap", url.Values{"token": {"a-wrong-token"}}, nil)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("wrong token = %d, want 422", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `role="alert"`) {
		t.Errorf("the error is not announced: %q", rec.Body.String())
	}
	if e.isAdmin() {
		t.Fatal("a wrong token granted admin")
	}
}

func TestBootstrapExpiredAndUsedTokensAreRefused(t *testing.T) {
	t.Run("expired", func(t *testing.T) {
		e := newEnv(t, false)
		e.mintToken("expired-token", time.Now().Add(-time.Minute))
		if rec := e.post("/portal/bootstrap", url.Values{"token": {"expired-token"}}, nil); rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("expired token = %d, want 422", rec.Code)
		}
		if e.isAdmin() {
			t.Fatal("an expired token granted admin")
		}
	})

	t.Run("used", func(t *testing.T) {
		e := newEnv(t, false)
		e.mintToken("used-token", time.Now().Add(time.Hour))
		// Another user spends the token, then loses their grant, so the token is
		// used but nobody is an admin and the page is still open.
		other, err := e.db.ResolveUser(t.Context(), e.idp.Issuer, "other-user", "", "Other", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if err = e.db.ConsumeBootstrapToken(t.Context(), store.BootstrapTokenHash("used-token"), other.ID, time.Now()); err != nil {
			t.Fatal(err)
		}
		if err = e.db.RevokePlatformAdmin(t.Context(), other.ID); err != nil {
			t.Fatal(err)
		}
		if rec := e.post("/portal/bootstrap", url.Values{"token": {"used-token"}}, nil); rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("used token = %d, want 422", rec.Code)
		}
		if e.isAdmin() {
			t.Fatal("a used token granted admin")
		}
	})
}

func TestBootstrapAttemptsAreRateLimited(t *testing.T) {
	e := newEnv(t, false)
	e.mintToken("the-real-token", time.Now().Add(time.Hour))

	for i := 0; i < 5; i++ {
		if rec := e.post("/portal/bootstrap", url.Values{"token": {"wrong"}}, nil); rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("attempt %d = %d, want 422", i+1, rec.Code)
		}
	}
	rec := e.post("/portal/bootstrap", url.Values{"token": {"the-real-token"}}, nil)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("sixth attempt = %d, want 429", rec.Code)
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Errorf("429 without Retry-After")
	}
	if e.isAdmin() {
		t.Fatal("a rate-limited attempt still granted admin")
	}
}

func TestBootstrapPageIs404OnceAnAdminExists(t *testing.T) {
	e := newEnv(t, false, asPlatformAdmin(nil)) // an admin from the legacy file
	if code, _ := e.get("/portal/bootstrap", nil); code != http.StatusNotFound {
		t.Fatalf("bootstrap page with a file admin = %d, want 404", code)
	}
	if rec := e.post("/portal/bootstrap", url.Values{"token": {"x"}}, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("redeem with a file admin = %d, want 404", rec.Code)
	}
}

func TestBootstrapRedemptionNeedsSameOrigin(t *testing.T) {
	e := newEnv(t, false)
	e.mintToken("the-real-token", time.Now().Add(time.Hour))
	rec := e.post("/portal/bootstrap", url.Values{"token": {"the-real-token"}}, map[string]string{"Origin": "https://evil.example"})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin redeem = %d, want 403", rec.Code)
	}
	if e.isAdmin() {
		t.Fatal("a cross-origin redemption granted admin")
	}
}

func TestAnonymousBootstrapPageSendsToLogin(t *testing.T) {
	e := newEnv(t, false)
	rec := e.serve(http.MethodGet, "/portal/bootstrap", nil, "")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("anonymous bootstrap = %d to %q, want 303 to /login", rec.Code, rec.Header().Get("Location"))
	}
}
