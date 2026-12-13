package auth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
)

func TestPasswordHashRoundTrip(t *testing.T) {
	const password = "correct horse battery"
	phc, err := HashPassword(password)
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	if !strings.HasPrefix(phc, "$argon2id$v=19$m=65536,t=3,p=2$") {
		t.Fatalf("PHC string %q does not record the parameters", phc)
	}
	if strings.Contains(phc, password) {
		t.Fatal("the PHC string contains the password")
	}
	ok, err := VerifyPassword(password, phc)
	if err != nil || !ok {
		t.Fatalf("VerifyPassword(correct) = %v, %v", ok, err)
	}
	ok, err = VerifyPassword("wrong password here", phc)
	if err != nil || ok {
		t.Fatalf("VerifyPassword(wrong) = %v, %v", ok, err)
	}
}

func TestHashPasswordUsesAFreshSalt(t *testing.T) {
	a, err := HashPassword("the same password")
	if err != nil {
		t.Fatal(err)
	}
	b, err := HashPassword("the same password")
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Fatal("two hashes of one password are identical: the salt is not random")
	}
}

func TestParsePHCReadsTheStoredParameters(t *testing.T) {
	// A hash written with weaker parameters must still verify with its own
	// parameters, so raising the defaults does not lock anyone out.
	params := passwordParams{memory: 8192, time: 1, threads: 1, salt: []byte("0123456789abcdef"), hash: []byte("0123456789abcdef0123456789abcdef")}
	encoded := encodePHC(params)
	got, err := parsePHC(encoded)
	if err != nil {
		t.Fatalf("parsePHC(%q): %v", encoded, err)
	}
	if got.memory != 8192 || got.time != 1 || got.threads != 1 {
		t.Fatalf("parameters = %+v, want the stored ones", got)
	}
	for _, bad := range []string{
		"", "not-a-hash", "$argon2i$v=19$m=1,t=1,p=1$c2FsdA$aGFzaA",
		"$argon2id$v=19$m=1,t=1$c2FsdA$aGFzaA", "$argon2id$v=19$m=1,t=1,p=1$!!!$!!!",
		"$argon2id$v=19$m=0,t=1,p=1$c2FsdA$aGFzaA",
	} {
		if _, err := parsePHC(bad); err == nil {
			t.Errorf("parsePHC(%q) accepted a malformed hash", bad)
		}
	}
}

func TestVerifyPasswordRejectsAMalformedHash(t *testing.T) {
	if _, err := VerifyPassword("x", "$argon2id$bogus"); err == nil {
		t.Fatal("a malformed hash verified")
	}
}

func TestNormalizeUsername(t *testing.T) {
	for in, want := range map[string]string{
		"alice": "alice", "ALICE": "alice", "  Bob_1  ": "bob_1", "a.b-c": "a.b-c",
	} {
		got, err := NormalizeUsername(in)
		if err != nil || got != want {
			t.Errorf("NormalizeUsername(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "ab", "a b", "ali ce", "alice!", "héllo", strings.Repeat("a", 33)} {
		if _, err := NormalizeUsername(bad); !errors.Is(err, ErrBadUsername) {
			t.Errorf("NormalizeUsername(%q) = %v, want ErrBadUsername", bad, err)
		}
	}
}

func TestValidatePassword(t *testing.T) {
	if err := ValidatePassword("twelve chars"); err != nil {
		t.Errorf("12 characters refused: %v", err)
	}
	for _, short := range []string{"", "short", "elevenchars"} {
		if err := ValidatePassword(short); !errors.Is(err, ErrWeakPassword) {
			t.Errorf("ValidatePassword(%q) = %v, want ErrWeakPassword", short, err)
		}
	}
}

func TestGeneratePasswordIsTwentyCharacters(t *testing.T) {
	seen := map[string]bool{}
	for range 20 {
		p, err := GeneratePassword()
		if err != nil {
			t.Fatal(err)
		}
		if len(p) != 20 {
			t.Fatalf("password %q is %d characters, want 20", p, len(p))
		}
		if seen[p] {
			t.Fatal("GeneratePassword repeated itself")
		}
		seen[p] = true
	}
}

// localEnv is a Service in local-account mode with its own database and clock.
type localEnv struct {
	t     *testing.T
	db    *store.Store
	svc   *Service
	h     http.Handler
	clock *clock
}

var nextLocalIP atomic.Int32

func newLocalEnv(t *testing.T) *localEnv {
	t.Helper()
	db, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "appd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err = db.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	svc, err := New(Config{Local: true, PublicURL: publicURL}, db, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	clk := &clock{t: time.Now()}
	svc.now = clk.Now
	mux := http.NewServeMux()
	svc.Register(mux)
	return &localEnv{t: t, db: db, svc: svc, h: mux, clock: clk}
}

// addUser creates a local account the way the CLI would.
func (e *localEnv) addUser(username, password string) store.User {
	e.t.Helper()
	hash, err := HashPassword(password)
	if err != nil {
		e.t.Fatal(err)
	}
	name, err := NormalizeUsername(username)
	if err != nil {
		e.t.Fatal(err)
	}
	u, err := e.db.CreateLocalUser(context.Background(), name, hash, time.Now())
	if err != nil {
		e.t.Fatal(err)
	}
	return u
}

// postLogin posts the sign-in form from an address of its own.
func (e *localEnv) postLogin(ip, username, password string) *httptest.ResponseRecorder {
	e.t.Helper()
	if ip == "" {
		ip = fmt.Sprintf("10.9.%d.%d", nextLocalIP.Add(1)&255, nextLocalIP.Add(1)&255)
	}
	form := url.Values{"username": {username}, "password": {password}}
	req := httptest.NewRequestWithContext(e.t.Context(), http.MethodPost, "/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", publicURL)
	req.RemoteAddr = ip + ":4000"
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

func sessionCookieOf(rec *httptest.ResponseRecorder) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookie && c.MaxAge >= 0 && c.Value != "" {
			return c
		}
	}
	return nil
}

func TestLocalLoginFormIsShown(t *testing.T) {
	e := newLocalEnv(t)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/login", nil)
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /login = %d", rec.Code)
	}
	for _, want := range []string{`action="/login"`, `name="username"`, `name="password"`, `type="password"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the form lacks %q", want)
		}
	}
}

func TestLocalLoginSuccessSetsASessionCookie(t *testing.T) {
	e := newLocalEnv(t)
	u := e.addUser("alice", "a-long-enough-password")

	rec := e.postLogin("", "alice", "a-long-enough-password")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/portal/" {
		t.Fatalf("login = %d to %q", rec.Code, rec.Header().Get("Location"))
	}
	ck := sessionCookieOf(rec)
	if ck == nil {
		t.Fatal("no session cookie after a successful sign-in")
	}
	got, err := e.db.SessionUser(t.Context(), sessionHash(ck.Value), e.clock.Now())
	if err != nil || got.ID != u.ID {
		t.Fatalf("session user = %d, %v; want %d", got.ID, err, u.ID)
	}
}

func TestLocalLoginAcceptsTheUsernameInAnyCase(t *testing.T) {
	e := newLocalEnv(t)
	e.addUser("alice", "a-long-enough-password")
	if rec := e.postLogin("", "ALICE", "a-long-enough-password"); rec.Code != http.StatusSeeOther {
		t.Fatalf("uppercase username = %d, want 303", rec.Code)
	}
}

func TestLocalLoginWrongUsernameAndPasswordGiveOneGenericError(t *testing.T) {
	e := newLocalEnv(t)
	e.addUser("alice", "a-long-enough-password")

	wrongPass := e.postLogin("", "alice", "the-wrong-password")
	wrongUser := e.postLogin("", "nobody", "a-long-enough-password")
	for name, rec := range map[string]*httptest.ResponseRecorder{"wrong password": wrongPass, "wrong username": wrongUser} {
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s = %d, want 401", name, rec.Code)
		}
		if sessionCookieOf(rec) != nil {
			t.Errorf("%s set a session cookie", name)
		}
		if !strings.Contains(rec.Body.String(), "The username or password is not correct.") {
			t.Errorf("%s page = %q", name, rec.Body.String())
		}
	}
	if wrongPass.Body.String() != wrongUser.Body.String() {
		t.Error("a wrong username and a wrong password render different pages")
	}
}

// TestLocalLoginUnknownUserPaysForAHash checks the timing path exists: the
// unknown-username branch still runs a real password hash, so it cannot be told
// apart from a wrong password by how long it takes.
func TestLocalLoginUnknownUserPaysForAHash(t *testing.T) {
	e := newLocalEnv(t)
	e.addUser("alice", "a-long-enough-password")

	measure := func(username string) time.Duration {
		start := time.Now()
		e.postLogin("", username, "the-wrong-password")
		return time.Since(start)
	}
	measure("alice") // warm the dummy hash
	known := measure("alice")
	unknown := measure("nobody-at-all")
	if unknown < known/2 {
		t.Fatalf("unknown user took %v against %v for a known one: the dummy hash is not being spent", unknown, known)
	}
}

func TestLocalLoginIsRateLimitedPerAddress(t *testing.T) {
	e := newLocalEnv(t)
	e.addUser("alice", "a-long-enough-password")
	for i := range localLoginAttempts {
		if rec := e.postLogin("10.7.7.7", "alice", "wrong-password"); rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d = %d, want 401", i+1, rec.Code)
		}
	}
	rec := e.postLogin("10.7.7.7", "alice", "a-long-enough-password")
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("after %d failures = %d, want 429", localLoginAttempts, rec.Code)
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Error("429 without Retry-After")
	}
	if sessionCookieOf(rec) != nil {
		t.Fatal("a rate-limited attempt still signed in")
	}
}

func TestLocalLoginIsRateLimitedPerUsername(t *testing.T) {
	e := newLocalEnv(t)
	e.addUser("alice", "a-long-enough-password")
	// Each attempt comes from a different address, so only the username limit
	// can stop them.
	for i := range localLoginAttempts {
		if rec := e.postLogin("", "alice", "wrong-password"); rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d = %d, want 401", i+1, rec.Code)
		}
	}
	if rec := e.postLogin("", "alice", "a-long-enough-password"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("after %d failures on one username = %d, want 429", localLoginAttempts, rec.Code)
	}
	// Another account is unaffected.
	e.addUser("bob", "another-long-password")
	if rec := e.postLogin("", "bob", "another-long-password"); rec.Code != http.StatusSeeOther {
		t.Fatalf("a different account = %d, want 303", rec.Code)
	}
}

func TestLocalLoginNeedsSameOrigin(t *testing.T) {
	e := newLocalEnv(t)
	e.addUser("alice", "a-long-enough-password")
	form := url.Values{"username": {"alice"}, "password": {"a-long-enough-password"}}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://evil.example")
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin login = %d, want 403", rec.Code)
	}
}

func TestLocalModeHasNoCallbackAndNoBearerTokens(t *testing.T) {
	e := newLocalEnv(t)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/auth/callback?code=x&state=y", nil)
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "no OIDC provider") {
		t.Fatalf("/auth/callback = %d %q, want a 404 that explains it", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/me", nil)
	req.Header.Set("Authorization", "Bearer some-token")
	rec = httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "do not issue API access tokens") {
		t.Fatalf("/api/me with a bearer token = %d %q", rec.Code, rec.Body.String())
	}
}

func TestLocalLogoutEndsTheSession(t *testing.T) {
	e := newLocalEnv(t)
	e.addUser("alice", "a-long-enough-password")
	ck := sessionCookieOf(e.postLogin("", "alice", "a-long-enough-password"))
	if ck == nil {
		t.Fatal("no session to log out")
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/logout", nil)
	req.Header.Set("Origin", publicURL)
	req.AddCookie(&http.Cookie{Name: ck.Name, Value: ck.Value})
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("logout = %d", rec.Code)
	}
	if _, err := e.db.SessionUser(t.Context(), sessionHash(ck.Value), e.clock.Now()); err == nil {
		t.Fatal("the session survived logout")
	}
}

func TestCreateFirstLocalAccount(t *testing.T) {
	e := newLocalEnv(t)
	token := "AAAA-BBBB-CCCC"
	if err := e.db.CreateBootstrapToken(t.Context(), store.BootstrapTokenHash(token), time.Now(), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	u, err := e.svc.CreateFirstLocalAccount(t.Context(), rec, token, "Alice", "a-long-enough-password")
	if err != nil {
		t.Fatalf("CreateFirstLocalAccount: %v", err)
	}
	if u.Subject != "alice" || u.Issuer != store.LocalIssuer {
		t.Fatalf("identity = (%q, %q)", u.Issuer, u.Subject)
	}
	if ok, aerr := e.db.PlatformAdminExists(t.Context(), u.ID); aerr != nil || !ok {
		t.Fatalf("not a platform admin: %v", aerr)
	}
	if sessionCookieOf(rec) == nil {
		t.Fatal("the first account was not signed in")
	}
	// A second attempt with the same token is refused.
	rec = httptest.NewRecorder()
	if _, err = e.svc.CreateFirstLocalAccount(t.Context(), rec, token, "bob", "a-long-enough-password"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("reused token = %v, want ErrNotFound", err)
	}
}

func TestCreateFirstLocalAccountValidatesInput(t *testing.T) {
	e := newLocalEnv(t)
	if err := e.db.CreateBootstrapToken(t.Context(), store.BootstrapTokenHash("tok"), time.Now(), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	if _, err := e.svc.CreateFirstLocalAccount(t.Context(), rec, "tok", "ab", "a-long-enough-password"); !errors.Is(err, ErrBadUsername) {
		t.Errorf("short username = %v, want ErrBadUsername", err)
	}
	if _, err := e.svc.CreateFirstLocalAccount(t.Context(), rec, "tok", "alice", "short"); !errors.Is(err, ErrWeakPassword) {
		t.Errorf("short password = %v, want ErrWeakPassword", err)
	}
	// A refused input costs no token: the real one still works.
	if _, err := e.svc.CreateFirstLocalAccount(t.Context(), rec, "tok", "alice", "a-long-enough-password"); err != nil {
		t.Fatalf("the token was spent by invalid input: %v", err)
	}
}

func TestLocalConfigValidation(t *testing.T) {
	ok := Config{Local: true, PublicURL: publicURL}
	if err := ok.Validate(); err != nil {
		t.Fatalf("a valid local config was refused: %v", err)
	}
	for name, cfg := range map[string]Config{
		"no public url":    {Local: true},
		"http public url":  {Local: true, PublicURL: "http://appd.example"},
		"oidc issuer":      {Local: true, PublicURL: publicURL, Issuer: "https://idp.example"},
		"a client id":      {Local: true, PublicURL: publicURL, ClientID: "c"},
		"a platform admin": {Local: true, PublicURL: publicURL, PlatformAdmins: map[string]struct{}{"a|b": {}}},
	} {
		if err := cfg.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
