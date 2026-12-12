package authclient

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"unicode"

	"golang.org/x/oauth2"
)

func TestPromptPrefersTheCompleteURI(t *testing.T) {
	both := prompt(&oauth2.DeviceAuthResponse{VerificationURI: "https://i/activate", VerificationURIComplete: "https://i/activate?c=1", UserCode: "AB-CD"})
	if !strings.Contains(both, "https://i/activate?c=1") || !strings.Contains(both, "AB-CD") {
		t.Errorf("prompt = %q", both)
	}
	plain := prompt(&oauth2.DeviceAuthResponse{VerificationURI: "https://i/activate", UserCode: "AB-CD"})
	if !strings.Contains(plain, "https://i/activate") || !strings.Contains(plain, "AB-CD") {
		t.Errorf("prompt = %q", plain)
	}
}

func TestLoginRefusesAProviderWithoutTheDeviceFlow(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"issuer":"` + srv.URL + `","authorization_endpoint":"` + srv.URL + `/a","token_endpoint":"` + srv.URL + `/t","jwks_uri":"` + srv.URL + `/j"}`))
	}))
	defer srv.Close()
	_, err := Login(t.Context(), Config{Issuer: srv.URL, ClientID: "c", AppdURL: srv.URL}, &strings.Builder{})
	if err == nil || !strings.Contains(err.Error(), "device flow") {
		t.Fatalf("err = %v", err)
	}
}

func TestMeReportsUnreachableAndMalformedAnswers(t *testing.T) {
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("not json")) }))
	defer bad.Close()
	if _, err := Me(t.Context(), Config{AppdURL: bad.URL}, "tok"); err == nil {
		t.Error("malformed answer accepted")
	}
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	if _, err := Me(t.Context(), Config{AppdURL: gone.URL}, "tok"); err == nil {
		t.Error("unreachable appd accepted")
	}
	if _, err := Me(t.Context(), Config{AppdURL: "http://bad host"}, "tok"); err == nil {
		t.Error("invalid URL accepted")
	}
}

func TestSaveTokenFailsWhereItCannotWrite(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "afile")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SaveToken(filepath.Join(file, "token.json"), "x"); err == nil {
		t.Error("directory under a file accepted")
	}
	// The destination is a directory, so the final rename must fail and clean up.
	target := filepath.Join(dir, "target")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := SaveToken(target, "x"); err == nil {
		t.Error("renaming over a directory succeeded")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 2 {
		t.Errorf("temporary file left behind: %v", entries)
	}
}

func TestPromptStripsControlCharactersFromProviderText(t *testing.T) {
	got := prompt(&oauth2.DeviceAuthResponse{
		VerificationURI: "https://i/activate\x1b[2J\r\n", VerificationURIComplete: "https://i/a\x1b]0;pwn\x07?c=1\u202e", UserCode: "AB\x00-CD\x1b[31m",
	})
	for _, r := range strings.TrimSuffix(got, "\n") {
		if r != '\n' && !unicode.IsPrint(r) {
			t.Fatalf("prompt carries a control character %q: %q", r, got)
		}
	}
	if !strings.Contains(got, "AB-CD") {
		t.Errorf("user code mangled: %q", got)
	}
}

func TestTransientDecidesWhichPollingErrorsAreRetried(t *testing.T) {
	denied := &oauth2.RetrieveError{Response: &http.Response{StatusCode: 400}, ErrorCode: "access_denied"}
	outage := &oauth2.RetrieveError{Response: &http.Response{StatusCode: 503}}
	for err, want := range map[error]bool{
		denied:                            false,
		outage:                            true,
		errors.New("connection reset"):    true,
		context.Canceled:                  false,
		context.DeadlineExceeded:          false,
		fmt.Errorf("wrapped: %w", outage): true,
	} {
		if got := transient(err); got != want {
			t.Errorf("transient(%v) = %v, want %v", err, got, want)
		}
	}
}

func TestMeDoesNotFollowRedirectsWithTheToken(t *testing.T) {
	var leaked atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			leaked.Store(true)
		}
	}))
	defer other.Close()
	appd := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusFound)
	}))
	defer appd.Close()
	if _, err := Me(t.Context(), Config{AppdURL: appd.URL}, "tok"); err == nil {
		t.Error("a redirect was treated as success")
	}
	if leaked.Load() {
		t.Fatal("the bearer token was forwarded to the redirect target")
	}
}
