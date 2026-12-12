package auth

import (
	"net/http"
	"strings"
	"testing"
)

func TestDisplayNamePrefersNameThenUsernameThenEmail(t *testing.T) {
	tests := []struct {
		c    idClaims
		want string
	}{
		{idClaims{Name: "N", PreferredUsername: "u", Email: "e@x"}, "N"},
		{idClaims{PreferredUsername: "u", Email: "e@x"}, "u"},
		{idClaims{Email: "e@x"}, "e@x"},
		{idClaims{}, ""},
	}
	for _, tc := range tests {
		if got := tc.c.displayName(); got != tc.want {
			t.Errorf("displayName(%+v) = %q, want %q", tc.c, got, tc.want)
		}
	}
}

func TestProviderErrorCodeIsTruncatedInTheLog(t *testing.T) {
	e := newEnv(t)
	b := e.browser()
	b.startLogin()
	long := strings.Repeat("x", 500)
	rec := b.do(http.MethodGet, "/auth/callback?error="+long, nil)
	assertRetryPage(t, rec, http.StatusBadRequest)
	if strings.Contains(e.logs.String(), long) {
		t.Fatal("an attacker-sized error value reached the log in full")
	}
}

func TestSignedInPageEscapesTheDisplayName(t *testing.T) {
	pg := signedInPage(`<script>alert(1)</script>`)
	if strings.Contains(string(pg.Body), "<script>") {
		t.Fatalf("name not escaped: %s", pg.Body)
	}
	if !strings.Contains(string(signedInPage("").Body), "Signed in.") {
		t.Error("nameless greeting missing")
	}
}

func TestLogoutReportsStoreFailure(t *testing.T) {
	e := newEnv(t)
	b := e.browser()
	b.signIn()
	_ = e.db.Close()
	if rec := b.do(http.MethodPost, "/logout", map[string]string{"Origin": publicURL}); rec.Code != http.StatusInternalServerError {
		t.Fatalf("logout with a failing store = %d, want 500", rec.Code)
	}
}

func TestBearerWithFailingStoreIsRefused(t *testing.T) {
	e := newEnv(t)
	_ = e.db.Close()
	if code, _ := e.getMe(map[string]string{"Authorization": "Bearer " + e.idp.AccessToken()}, nil); code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", code)
	}
}

func TestEmptyBearerIsRefused(t *testing.T) {
	e := newEnv(t)
	if code, _ := e.getMe(map[string]string{"Authorization": "Bearer "}, nil); code != http.StatusUnauthorized {
		t.Fatalf("status = %d", code)
	}
}

func TestTokenResponseWithoutIDTokenIsRefused(t *testing.T) {
	e := newEnv(t)
	e.idp.OmitIDToken = true
	assertRetryPage(t, e.browser().signIn(), http.StatusBadGateway)
}
