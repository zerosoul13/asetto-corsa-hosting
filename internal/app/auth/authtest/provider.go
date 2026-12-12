// Package authtest is a fake OpenID Connect provider for tests: discovery, a
// JWKS, the authorization and token endpoints with PKCE, and the RFC 8628
// device authorization grant. All key material is generated at run time.
package authtest

import (
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// WebClientID is the confidential client appd signs users in with.
	WebClientID = "appd-web"
	// DeviceClientID is the public client of the hostd device flow.
	DeviceClientID = "hostd-device"
	// AccessAudience is the aud of every access token the provider issues.
	AccessAudience = "appd-api"
)

// TokenSpec describes a JWT to sign. Zero fields take working defaults, so a
// test sets only what it wants to break.
type TokenSpec struct {
	Issuer, Audience, Subject, Nonce, Email, Name string
	Expires                                       time.Time
	Key                                           *rsa.PrivateKey
	Alg                                           string         // RS256 (default), "none" or "HS256"
	Extra                                         map[string]any // more claims, such as at_hash or auth_time
}

type grant struct {
	nonce, challenge, redirect string
}

// Provider is a running fake provider.
type Provider struct {
	Server       *httptest.Server
	Issuer       string
	ClientSecret string
	RedirectURI  string
	// Subject, Email and Name are the identity every sign-in authenticates.
	Subject, Email, Name string
	// ModifyID, when set, edits the ID token spec before signing.
	ModifyID func(*TokenSpec)
	// DiscoveryDelay slows the discovery document, to test slow providers.
	DiscoveryDelay time.Duration
	// FailDevicePolls makes the next n device-code polls drop the connection.
	FailDevicePolls int
	// OmitIDToken leaves the id_token out of code-exchange responses.
	OmitIDToken bool

	key           *rsa.PrivateKey
	down          atomic.Bool
	jwksFetches   atomic.Int32
	discoveryHits atomic.Int32

	mu      sync.Mutex
	codes   map[string]grant
	devices map[string]bool // device code -> already polled once
}

// New starts a provider. Close it with Close.
func New() *Provider {
	p := &Provider{
		ClientSecret: randomString(24),
		Subject:      "user-" + randomString(6),
		Email:        "driver@example.com",
		Name:         "Test Driver",
		key:          sharedKey(),
		codes:        map[string]grant{},
		devices:      map[string]bool{},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", p.discovery)
	mux.HandleFunc("GET /jwks", p.jwks)
	mux.HandleFunc("GET /authorize", p.authorize)
	mux.HandleFunc("POST /token", p.token)
	mux.HandleFunc("POST /device", p.device)
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p.down.Load() {
			http.Error(w, "provider down", http.StatusServiceUnavailable)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	p.Issuer = p.Server.URL
	return p
}

// Close stops the provider.
func (p *Provider) Close() { p.Server.Close() }

// JWKSFetches counts requests for the key set.
func (p *Provider) JWKSFetches() int { return int(p.jwksFetches.Load()) }

// DiscoveryHits counts requests for the discovery document.
func (p *Provider) DiscoveryHits() int { return int(p.discoveryHits.Load()) }

// SetDown makes every endpoint answer 503 (true) or work again (false).
func (p *Provider) SetDown(down bool) { p.down.Store(down) }

var (
	sharedOnce sync.Once
	shared     *rsa.PrivateKey
)

// sharedKey is one signing key per test process: generating RSA keys is the
// slowest part of starting a provider.
func sharedKey() *rsa.PrivateKey {
	sharedOnce.Do(func() { shared = NewKey() })
	return shared
}

// NewKey generates a throwaway RSA key.
func NewKey() *rsa.PrivateKey {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return k
}

// Key returns the provider's signing key.
func (p *Provider) Key() *rsa.PrivateKey { return p.key }

// Sign returns a JWT for spec.
func (p *Provider) Sign(spec TokenSpec) string {
	if spec.Issuer == "" {
		spec.Issuer = p.Issuer
	}
	if spec.Audience == "" {
		spec.Audience = WebClientID
	}
	if spec.Subject == "" {
		spec.Subject = p.Subject
	}
	if spec.Expires.IsZero() {
		spec.Expires = time.Now().Add(time.Hour)
	}
	if spec.Key == nil {
		spec.Key = p.key
	}
	if spec.Alg == "" {
		spec.Alg = "RS256"
	}
	claims := map[string]any{
		"iss": spec.Issuer, "aud": spec.Audience, "sub": spec.Subject,
		"iat": time.Now().Add(-time.Minute).Unix(), "exp": spec.Expires.Unix(),
	}
	for k, v := range spec.Extra {
		claims[k] = v
	}
	for k, v := range map[string]string{"nonce": spec.Nonce, "email": spec.Email, "name": spec.Name} {
		if v != "" {
			claims[k] = v
		}
	}
	return signJWT(spec, claims)
}

func signJWT(spec TokenSpec, claims map[string]any) string {
	header, _ := json.Marshal(map[string]string{"alg": spec.Alg, "typ": "JWT", "kid": "k1"})
	body, _ := json.Marshal(claims)
	signingInput := b64(header) + "." + b64(body)
	var sig []byte
	switch spec.Alg {
	case "none":
	case "HS256":
		m := hmac.New(sha256.New, []byte("not-the-rsa-key"))
		m.Write([]byte(signingInput))
		sig = m.Sum(nil)
	default:
		sum := sha256.Sum256([]byte(signingInput))
		var err error
		if sig, err = rsa.SignPKCS1v15(rand.Reader, spec.Key, crypto.SHA256, sum[:]); err != nil {
			panic(err)
		}
	}
	return signingInput + "." + b64(sig)
}

// AccessToken returns a valid access token for the provider's subject.
func (p *Provider) AccessToken() string {
	return p.Sign(TokenSpec{Audience: AccessAudience, Email: p.Email, Name: p.Name})
}

// Authorize plays the browser: it requests authURL (the redirect appd sent)
// and returns the callback URL the provider redirects to.
func (p *Provider) Authorize(authURL string) (string, error) {
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Get(authURL) //nolint:gosec,noctx // G107: the test's own provider
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	return resp.Header.Get("Location"), nil
}

func (p *Provider) discovery(w http.ResponseWriter, _ *http.Request) {
	p.discoveryHits.Add(1)
	time.Sleep(p.DiscoveryDelay)
	writeJSON(w, map[string]any{
		"issuer":                                p.Issuer,
		"authorization_endpoint":                p.Issuer + "/authorize",
		"token_endpoint":                        p.Issuer + "/token",
		"jwks_uri":                              p.Issuer + "/jwks",
		"device_authorization_endpoint":         p.Issuer + "/device",
		"response_types_supported":              []string{"code"},
		"subject_types_supported":               []string{"public"},
		"id_token_signing_alg_values_supported": []string{"RS256"},
		"code_challenge_methods_supported":      []string{"S256"},
	})
}

func (p *Provider) jwks(w http.ResponseWriter, _ *http.Request) {
	p.jwksFetches.Add(1)
	pub := p.key.PublicKey
	writeJSON(w, map[string]any{"keys": []map[string]string{{
		"kty": "RSA", "alg": "RS256", "use": "sig", "kid": "k1",
		"n": b64(pub.N.Bytes()), "e": b64(big.NewInt(int64(pub.E)).Bytes()),
	}}})
}

func (p *Provider) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("client_id") != WebClientID || q.Get("redirect_uri") != p.RedirectURI ||
		q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" ||
		q.Get("code_challenge") == "" || q.Get("state") == "" || q.Get("nonce") == "" {
		http.Error(w, "bad authorization request", http.StatusBadRequest)
		return
	}
	code := randomString(16)
	p.mu.Lock()
	p.codes[code] = grant{nonce: q.Get("nonce"), challenge: q.Get("code_challenge"), redirect: p.RedirectURI}
	p.mu.Unlock()
	back, _ := url.Parse(p.RedirectURI)
	v := back.Query()
	v.Set("code", code)
	v.Set("state", q.Get("state"))
	back.RawQuery = v.Encode()
	http.Redirect(w, r, back.String(), http.StatusFound)
}

func (p *Provider) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		oauthError(w, "invalid_request")
		return
	}
	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		p.exchangeCode(w, r)
	case "urn:ietf:params:oauth:grant-type:device_code":
		p.pollDevice(w, r)
	default:
		oauthError(w, "unsupported_grant_type")
	}
}

func (p *Provider) exchangeCode(w http.ResponseWriter, r *http.Request) {
	id, secret, basic := r.BasicAuth()
	if !basic {
		id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	}
	if id != WebClientID || secret != p.ClientSecret {
		oauthError(w, "invalid_client")
		return
	}
	p.mu.Lock()
	g, ok := p.codes[r.PostForm.Get("code")]
	delete(p.codes, r.PostForm.Get("code")) // single use
	p.mu.Unlock()
	sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
	if !ok || r.PostForm.Get("redirect_uri") != g.redirect || b64(sum[:]) != g.challenge {
		oauthError(w, "invalid_grant")
		return
	}
	spec := TokenSpec{Nonce: g.nonce, Email: p.Email, Name: p.Name}
	if p.ModifyID != nil {
		p.ModifyID(&spec)
	}
	resp := map[string]any{"access_token": p.AccessToken(), "token_type": "Bearer", "expires_in": 3600}
	if !p.OmitIDToken {
		resp["id_token"] = p.Sign(spec)
	}
	writeJSON(w, resp)
}

func (p *Provider) device(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil || r.PostForm.Get("client_id") != DeviceClientID {
		oauthError(w, "invalid_client")
		return
	}
	code := randomString(20)
	p.mu.Lock()
	p.devices[code] = false
	p.mu.Unlock()
	writeJSON(w, map[string]any{
		"device_code": code, "user_code": "WDJB-MJHT",
		"verification_uri":          p.Issuer + "/activate",
		"verification_uri_complete": p.Issuer + "/activate?user_code=WDJB-MJHT",
		"expires_in":                600, "interval": 1,
	})
}

// pollDevice answers authorization_pending once, then approves, so a client
// has to keep polling.
func (p *Provider) pollDevice(w http.ResponseWriter, r *http.Request) {
	code := r.PostForm.Get("device_code")
	p.mu.Lock()
	if p.FailDevicePolls > 0 {
		p.FailDevicePolls--
		p.mu.Unlock()
		if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
			_ = conn.Close() // a dropped connection, not an OAuth answer
		}
		return
	}
	polled, ok := p.devices[code]
	if ok {
		p.devices[code] = true
	}
	p.mu.Unlock()
	switch {
	case !ok:
		oauthError(w, "invalid_grant")
	case !polled:
		oauthError(w, "authorization_pending")
	default:
		writeJSON(w, map[string]any{"access_token": p.AccessToken(), "token_type": "Bearer", "expires_in": 3600})
	}
}

func oauthError(w http.ResponseWriter, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func randomString(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return strings.TrimRight(b64(b), "=")
}
