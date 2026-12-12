package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/auth/authtest"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/authclient"
)

// fakeAppd answers /api/me for any bearer token and records the one it saw.
func fakeAppd(t *testing.T) (srv *httptest.Server, seen *atomic.Value) {
	t.Helper()
	seen = &atomic.Value{}
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if r.URL.Path != "/api/me" || !ok || token == "" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		seen.Store(token)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 7, "name": "Test Driver"})
	}))
	t.Cleanup(srv.Close)
	return srv, seen
}

func clientArgs(idp *authtest.Provider, appd, tokenFile string, extra ...string) []string {
	args := []string{"-client", "login", "-appd", appd, "-oidc-issuer", idp.Issuer, "-oidc-client-id", authtest.DeviceClientID, "-token-file", tokenFile}
	return append(args, extra...)
}

func TestClientLoginStoresTokenAndConfirmsWithAppd(t *testing.T) {
	idp := authtest.New()
	defer idp.Close()
	appd, seen := fakeAppd(t)
	tokenFile := filepath.Join(t.TempDir(), "cfg", "token.json")
	var out bytes.Buffer

	if err := dispatch(context.Background(), slog.Default(), clientArgs(idp, appd.URL, tokenFile), &out); err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	for _, want := range []string{"WDJB-MJHT", idp.Issuer + "/activate", "Signed in as Test Driver"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
	if tok, err := authclient.LoadToken(tokenFile); err != nil || tok == "" || tok != seen.Load() {
		t.Fatalf("stored token %q is not the one appd was shown (%v): %v", tok, seen.Load(), err)
	}
	if runtime.GOOS != "windows" {
		if info, _ := os.Stat(tokenFile); info.Mode().Perm() != 0o600 {
			t.Errorf("token file mode = %04o", info.Mode().Perm())
		}
	}
}

func TestClientLoginKeepsTokenButFailsWhenAppdRefuses(t *testing.T) {
	idp := authtest.New()
	defer idp.Close()
	refusing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "no", http.StatusUnauthorized)
	}))
	defer refusing.Close()
	tokenFile := filepath.Join(t.TempDir(), "token.json")
	err := dispatch(context.Background(), slog.Default(), clientArgs(idp, refusing.URL, tokenFile), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("err = %v, want appd's refusal", err)
	}
}

func TestClientArgumentErrors(t *testing.T) {
	tests := map[string][]string{
		"no command":      {"-client"},
		"unknown command": {"-client", "logout"},
		"missing flags":   {"-client", "login"},
		"insecure appd":   {"-client", "login", "-appd", "http://appd.example", "-oidc-issuer", "https://idp.example", "-oidc-client-id", "c"},
		"stray argument":  {"-client", "login", "-appd", "https://a.example", "-oidc-issuer", "https://i.example", "-oidc-client-id", "c", "extra"},
		"bad flag":        {"-client", "login", "-nope"},
	}
	for name, args := range tests {
		t.Run(name, func(t *testing.T) {
			if err := dispatch(context.Background(), slog.Default(), args, io.Discard); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestDispatchLeavesServerModeAlone(t *testing.T) {
	var out strings.Builder
	if err := dispatch(context.Background(), slog.Default(), []string{"-version"}, &out); err != nil || out.String() != "dev\n" {
		t.Fatalf("out = %q, err = %v", out.String(), err)
	}
}
