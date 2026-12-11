package web_test

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/web"
)

const authTailnetHost = "100.101.102.103"

// testPassword is built at runtime so no secret-looking literal is committed.
func testPassword() string { return strings.Repeat("pw", 8) }

func authEnv(t *testing.T) *env {
	t.Helper()
	return newEnvWith(t, web.Options{TailnetHost: authTailnetHost, AdminPassword: testPassword()})
}

// arrivedOn sets the local address the connection was accepted on, as
// net/http does for a real listener. It is the only signal a client can't forge.
func arrivedOn(req *http.Request, ip string) *http.Request {
	addr := &net.TCPAddr{IP: net.ParseIP(ip), Port: 8080}
	return req.WithContext(context.WithValue(req.Context(), http.LocalAddrContextKey, addr))
}

func (e *env) tailnetGet(path, user, pass string, withAuth bool) response {
	e.t.Helper()
	req := arrivedOn(httptest.NewRequestWithContext(e.t.Context(), http.MethodGet, path, nil), authTailnetHost)
	req.Host = authTailnetHost + ":8080"
	req.RemoteAddr = "100.64.0.9:5555"
	if withAuth {
		req.SetBasicAuth(user, pass)
	}
	return e.do(req)
}

func TestTailnetRequestWithoutCredentialIsRefused(t *testing.T) {
	e := authEnv(t)
	for _, path := range []string{"/", "/api/status", "/api/content", "/metrics", "/config", "/static/app.css"} {
		res := e.tailnetGet(path, "", "", false)
		if res.code != http.StatusUnauthorized {
			t.Errorf("GET %s: code %d, want 401", path, res.code)
		}
		if got, want := res.header.Get("WWW-Authenticate"), `Basic realm="hostd", charset="UTF-8"`; got != want {
			t.Errorf("GET %s: WWW-Authenticate %q, want %q", path, got, want)
		}
	}
}

func TestTailnetWrongPasswordIsRefused(t *testing.T) {
	e := authEnv(t)
	for _, pass := range []string{"", "x", testPassword() + "x", strings.ToUpper(testPassword())} {
		if res := e.tailnetGet("/", "admin", pass, true); res.code != http.StatusUnauthorized {
			t.Errorf("password %q: code %d, want 401", pass, res.code)
		}
	}
}

func TestTailnetRightPasswordIsServed(t *testing.T) {
	e := authEnv(t)
	for _, user := range []string{"admin", "", "anyone"} {
		for _, path := range []string{"/", "/api/status", "/metrics"} {
			if res := e.tailnetGet(path, user, testPassword(), true); res.code != http.StatusOK {
				t.Errorf("user %q GET %s: code %d, want 200", user, path, res.code)
			}
		}
	}
}

func TestLoopbackNeedsNoCredentialEvenWithPassword(t *testing.T) {
	e := authEnv(t)
	for _, path := range []string{"/", "/api/status", "/metrics"} {
		req := arrivedOn(httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil), "127.0.0.1")
		req.Host = "127.0.0.1:8080"
		if res := e.do(req); res.code != http.StatusOK {
			t.Errorf("loopback GET %s: code %d, want 200", path, res.code)
		}
	}
}

func TestRefusalDoesNotEchoCredential(t *testing.T) {
	e := authEnv(t)
	res := e.tailnetGet("/", "admin", "wrong-"+testPassword(), true)
	if res.code != http.StatusUnauthorized || strings.Contains(res.body, "wrong-") || len(res.body) > 64 {
		t.Fatalf("code %d body %q: want 401 with no detail", res.code, res.body)
	}
}

func TestTailnetPostWithCredentialStillNeedsOwnPage(t *testing.T) {
	e := authEnv(t)
	post := func(origin, token string) response {
		req := e.postReq("start", token)
		req.Host = authTailnetHost + ":8080"
		req.Header.Del("Sec-Fetch-Site")
		req.Header.Set("Origin", origin)
		req.SetBasicAuth("admin", testPassword())
		return e.do(req)
	}
	tok := strings.TrimSpace(func() string {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
		req.Host = authTailnetHost + ":8080"
		req.SetBasicAuth("admin", testPassword())
		m := tokenRE.FindStringSubmatch(e.do(req).body)
		if m == nil {
			t.Fatal("no csrf field")
		}
		return m[1]
	}())
	if res := post("http://100.101.102.104:8080", tok); res.code != http.StatusForbidden {
		t.Errorf("foreign origin: code %d, want 403", res.code)
	}
	if res := post("http://"+authTailnetHost+":8080", ""); res.code != http.StatusForbidden {
		t.Errorf("missing token: code %d, want 403", res.code)
	}
	if res := post("http://"+authTailnetHost+":8080", tok); res.code != http.StatusSeeOther {
		t.Errorf("own page: code %d, want 303", res.code)
	}
	req := e.postReq("start", tok)
	req.Host = authTailnetHost + ":8080"
	req.Header.Set("Origin", "http://"+authTailnetHost+":8080")
	if res := e.do(req); res.code != http.StatusUnauthorized {
		t.Errorf("valid page post without credential: code %d, want 401", res.code)
	}
}

func TestTailnetBannerSaysPasswordWhenOneIsSet(t *testing.T) {
	e := authEnv(t)
	body := e.tailnetGet("/", "admin", testPassword(), true).body
	if strings.Contains(body, "It has no login") || !strings.Contains(body, "admin password") {
		t.Fatalf("banner should mention the admin password, not 'no login'")
	}
}

// The Host header is chosen by the client: a tailnet peer must not skip the
// password by claiming to be loopback.
func TestTailnetConnectionClaimingLoopbackHostIsRefused(t *testing.T) {
	e := authEnv(t)
	for _, host := range []string{"127.0.0.1:8080", "localhost:8080", "[::1]:8080"} {
		req := arrivedOn(httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/status", nil), authTailnetHost)
		req.Host = host
		req.RemoteAddr = "100.64.0.9:5555"
		if res := e.do(req); res.code != http.StatusUnauthorized {
			t.Errorf("Host %s over the tailnet: code %d, want 401", host, res.code)
		}
	}
}

// Without a known local address the request can't be shown to be loopback.
func TestUnknownLocalAddressNeedsTheCredential(t *testing.T) {
	e := authEnv(t)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/status", nil)
	req.Host = "127.0.0.1:8080"
	if res := e.do(req); res.code != http.StatusUnauthorized {
		t.Errorf("no local address: code %d, want 401", res.code)
	}
}
