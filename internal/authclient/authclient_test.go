package authclient_test

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/auth"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/auth/authtest"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/authclient"
)

// startAppd runs the real appd auth service behind an HTTP server next to a
// fake provider, so the device flow is checked against what appd accepts.
func startAppd(t *testing.T) (appdURL string, idp *authtest.Provider) {
	t.Helper()
	idp = authtest.New()
	t.Cleanup(idp.Close)
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "appd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err = db.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	appdURL = "http://" + ln.Addr().String()
	svc, err := auth.New(auth.Config{
		Issuer: idp.Issuer, ClientID: authtest.WebClientID, ClientSecret: idp.ClientSecret,
		Audience: authtest.AccessAudience, PublicURL: appdURL,
	}, db, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	svc.Register(mux)
	srv := httptest.NewUnstartedServer(mux)
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)
	return appdURL, idp
}

func TestDeviceFlowYieldsATokenAppdAccepts(t *testing.T) {
	appd, idp := startAppd(t)
	var out bytes.Buffer
	cfg := authclient.Config{Issuer: idp.Issuer, ClientID: authtest.DeviceClientID, AppdURL: appd}

	tok, err := authclient.Login(t.Context(), cfg, &out)
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	if !strings.Contains(out.String(), idp.Issuer+"/activate") || !strings.Contains(out.String(), "WDJB-MJHT") {
		t.Errorf("verification URL and user code were not printed: %q", out.String())
	}

	who, err := authclient.Me(t.Context(), cfg, tok.AccessToken)
	if err != nil {
		t.Fatalf("appd refused the device-flow token: %v", err)
	}
	if who.ID == 0 || who.Name != idp.Name {
		t.Errorf("me = %+v", who)
	}
}

func TestLoginRidesOutATransientPollingFailure(t *testing.T) {
	appd, idp := startAppd(t)
	idp.FailDevicePolls = 2 // the transport silently retries a dropped reused connection once
	tok, err := authclient.Login(t.Context(), authclient.Config{Issuer: idp.Issuer, ClientID: authtest.DeviceClientID, AppdURL: appd}, io.Discard)
	if err != nil || tok.AccessToken == "" {
		t.Fatalf("Login after one provider hiccup: %v", err)
	}
}

func TestMeRefusesAForgedToken(t *testing.T) {
	appd, idp := startAppd(t)
	forged := idp.Sign(authtest.TokenSpec{Audience: authtest.AccessAudience, Key: authtest.NewKey()})
	_, err := authclient.Me(t.Context(), authclient.Config{AppdURL: appd}, forged)
	if err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("err = %v, want a 401", err)
	}
}

func TestLoginFailsFastWhenTheProviderIsUnreachable(t *testing.T) {
	appd, idp := startAppd(t)
	idp.SetDown(true)
	_, err := authclient.Login(t.Context(), authclient.Config{Issuer: idp.Issuer, ClientID: authtest.DeviceClientID, AppdURL: appd}, io.Discard)
	if err == nil {
		t.Fatal("expected an error")
	}
}

func TestLoginStopsWhenContextIsCancelled(t *testing.T) {
	appd, idp := startAppd(t)
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := authclient.Login(ctx, authclient.Config{Issuer: idp.Issuer, ClientID: authtest.DeviceClientID, AppdURL: appd}, io.Discard); err == nil {
		t.Fatal("expected an error")
	}
}

func TestConfigValidateRequiresSecureURLsAndFields(t *testing.T) {
	ok := authclient.Config{Issuer: "https://idp.example", ClientID: "c", AppdURL: "https://appd.example"}
	if err := ok.Validate(); err != nil {
		t.Fatalf("valid config: %v", err)
	}
	for name, c := range map[string]authclient.Config{
		"http issuer": {Issuer: "http://idp.example", ClientID: "c", AppdURL: "https://appd.example"},
		"http appd":   {Issuer: "https://idp.example", ClientID: "c", AppdURL: "http://appd.example"},
		"no client":   {Issuer: "https://idp.example", AppdURL: "https://appd.example"},
		"no issuer":   {ClientID: "c", AppdURL: "https://appd.example"},
		"no appd":     {Issuer: "https://idp.example", ClientID: "c"},
	} {
		if err := c.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestSaveAndLoadToken(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "token.json")
	if err := authclient.SaveToken(path, "the-access-token"); err != nil {
		t.Fatal(err)
	}
	got, err := authclient.LoadToken(path)
	if err != nil || got != "the-access-token" {
		t.Fatalf("LoadToken = %q, %v", got, err)
	}
	if runtime.GOOS == "windows" {
		return
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("token file mode = %04o, want 0600", info.Mode().Perm())
	}
	dir, _ := os.Stat(filepath.Dir(path))
	if dir.Mode().Perm()&0o077 != 0 {
		t.Errorf("token dir mode = %04o, want no group/other access", dir.Mode().Perm())
	}
	// Overwriting keeps the mode even if someone loosened it.
	if err = os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if err = authclient.SaveToken(path, "again"); err != nil {
		t.Fatal(err)
	}
	if info, _ = os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Errorf("mode after overwrite = %04o", info.Mode().Perm())
	}
}

func TestLoadTokenErrors(t *testing.T) {
	dir := t.TempDir()
	if _, err := authclient.LoadToken(filepath.Join(dir, "missing.json")); err == nil {
		t.Error("missing file accepted")
	}
	bad := filepath.Join(dir, "bad.json")
	_ = os.WriteFile(bad, []byte("{"), 0o600)
	if _, err := authclient.LoadToken(bad); err == nil {
		t.Error("malformed file accepted")
	}
	empty := filepath.Join(dir, "empty.json")
	_ = os.WriteFile(empty, []byte("{}"), 0o600)
	if _, err := authclient.LoadToken(empty); err == nil {
		t.Error("file without a token accepted")
	}
}

func TestDefaultTokenPathIsUnderTheUserConfigDir(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "/cfg")
	t.Setenv("HOME", "/home/x")
	t.Setenv("AppData", `C:\cfg`)
	p, err := authclient.DefaultTokenPath()
	if err != nil {
		t.Skipf("no user config dir: %v", err)
	}
	if !strings.HasSuffix(filepath.ToSlash(p), "asetto-corsa-hosting/token.json") {
		t.Errorf("path = %q", p)
	}
}
