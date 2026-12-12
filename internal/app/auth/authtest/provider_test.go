package authtest

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"testing"

	"github.com/coreos/go-oidc/v3/oidc"
)

func TestProviderIsADiscoverableOIDCIssuerThatVerifiesItsOwnTokens(t *testing.T) {
	p := New()
	defer p.Close()
	ctx := context.Background()
	prov, err := oidc.NewProvider(ctx, p.Issuer)
	if err != nil {
		t.Fatal(err)
	}
	v := prov.Verifier(&oidc.Config{ClientID: WebClientID})
	if _, err := v.Verify(ctx, p.Sign(TokenSpec{})); err != nil {
		t.Fatalf("own token refused: %v", err)
	}
	if p.Key() == nil {
		t.Fatal("no key")
	}
	if _, err := v.Verify(ctx, p.Sign(TokenSpec{Key: NewKey()})); err == nil {
		t.Fatal("token signed by another key accepted")
	}
}

func TestProviderDownAnswersUnavailable(t *testing.T) {
	p := New()
	defer p.Close()
	p.SetDown(true)
	resp, err := http.Get(p.Issuer + "/jwks") //nolint:noctx // test
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}

func TestProviderCodeAndDeviceGrants(t *testing.T) {
	p := New()
	defer p.Close()
	p.RedirectURI = "https://appd.example/cb"
	verifier := "a-verifier-of-sufficient-length-for-the-test-0123456789"
	sum := sha256.Sum256([]byte(verifier))
	authURL := p.Issuer + "/authorize?" + url.Values{
		"client_id": {WebClientID}, "redirect_uri": {p.RedirectURI}, "response_type": {"code"},
		"state": {"st"}, "nonce": {"no"}, "code_challenge_method": {"S256"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])},
	}.Encode()
	back, err := p.Authorize(authURL)
	if err != nil {
		t.Fatal(err)
	}
	cb, _ := url.Parse(back)
	if cb.Query().Get("state") != "st" || cb.Query().Get("code") == "" {
		t.Fatalf("callback = %q", back)
	}
	post := func(path string, form url.Values) (int, map[string]any) {
		resp, err := http.PostForm(p.Issuer+path, form) //nolint:noctx // test
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	code := cb.Query().Get("code")
	tokenForm := func(c, ver string) url.Values {
		return url.Values{
			"grant_type": {"authorization_code"}, "code": {c}, "redirect_uri": {p.RedirectURI},
			"client_id": {WebClientID}, "client_secret": {p.ClientSecret}, "code_verifier": {ver},
		}
	}
	if status, out := post("/token", tokenForm(code, "wrong-verifier")); status != 400 || out["error"] != "invalid_grant" {
		t.Fatalf("wrong PKCE verifier = %d %v", status, out)
	}
	if status, _ := post("/token", tokenForm(code, verifier)); status != 400 {
		t.Fatalf("code reused after a failed attempt = %d, want it burnt", status)
	}
	if status, out := post("/token", url.Values{"grant_type": {"password"}}); status != 400 || out["error"] != "unsupported_grant_type" {
		t.Fatalf("unsupported grant = %d %v", status, out)
	}
	if status, out := post("/token", url.Values{"grant_type": {"authorization_code"}, "client_id": {WebClientID}, "client_secret": {"nope"}}); status != 400 || out["error"] != "invalid_client" {
		t.Fatalf("bad secret = %d %v", status, out)
	}

	if status, out := post("/device", url.Values{"client_id": {"stranger"}}); status != 400 || out["error"] != "invalid_client" {
		t.Fatalf("device with unknown client = %d %v", status, out)
	}
	_, dev := post("/device", url.Values{"client_id": {DeviceClientID}})
	poll := url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:device_code"}, "device_code": {dev["device_code"].(string)}}
	if _, out := post("/token", poll); out["error"] != "authorization_pending" {
		t.Fatalf("first poll = %v", out)
	}
	if status, out := post("/token", poll); status != 200 || out["access_token"] == "" {
		t.Fatalf("second poll = %d %v", status, out)
	}
	if _, out := post("/token", url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:device_code"}, "device_code": {"unknown"}}); out["error"] != "invalid_grant" {
		t.Fatalf("unknown device code = %v", out)
	}

	bad, _ := p.Authorize(p.Issuer + "/authorize?client_id=stranger")
	if bad != "" {
		t.Fatalf("bad authorization request redirected to %q", bad)
	}
}
