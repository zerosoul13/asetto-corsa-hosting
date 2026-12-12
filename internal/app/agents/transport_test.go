package agents_test

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
)

// transportStatus sends a request that lacks the Upgrade header straight into
// the handler, so the transport check is the only thing that can refuse it
// with 403; an accepted transport falls through to 400 "upgrade required".
func transportStatus(t *testing.T, opt agents.Options, local, remote string, headers map[string]string) int {
	t.Helper()
	svc := agents.New(openStore(t), opt)
	t.Cleanup(svc.Close)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, agent.Path, nil)
	req.RemoteAddr = remote
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if local != "" {
		la := &net.TCPAddr{IP: net.ParseIP(local), Port: 8090}
		req = req.WithContext(context.WithValue(req.Context(), http.LocalAddrContextKey, net.Addr(la)))
	}
	rec := httptest.NewRecorder()
	svc.Handler().ServeHTTP(rec, req)
	return rec.Code
}

func TestTrustedProxy(t *testing.T) {
	proxies := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/24"), netip.MustParsePrefix("fd00::/64")}
	https := map[string]string{"X-Forwarded-Proto": "https"}
	for name, tc := range map[string]struct {
		remote  string
		headers map[string]string
		want    int
	}{
		"trusted peer with https":                   {"10.0.0.7:5555", https, http.StatusBadRequest},
		"trusted peer, header case-insensitive":     {"10.0.0.7:5555", map[string]string{"X-Forwarded-Proto": "HTTPS"}, http.StatusBadRequest},
		"trusted v6 peer with https":                {"[fd00::9]:5555", https, http.StatusBadRequest},
		"trusted peer, mapped v6 form":              {"[::ffff:10.0.0.7]:5555", https, http.StatusBadRequest},
		"trusted peer without header":               {"10.0.0.7:5555", nil, http.StatusForbidden},
		"trusted peer says http":                    {"10.0.0.7:5555", map[string]string{"X-Forwarded-Proto": "http"}, http.StatusForbidden},
		"trusted peer, https not first":             {"10.0.0.7:5555", map[string]string{"X-Forwarded-Proto": "http, https"}, http.StatusForbidden},
		"untrusted peer with https":                 {"10.0.1.7:5555", https, http.StatusForbidden},
		"public peer with https":                    {"203.0.113.9:5555", https, http.StatusForbidden},
		"spoofed X-Forwarded-For is irrelevant":     {"203.0.113.9:5555", map[string]string{"X-Forwarded-Proto": "https", "X-Forwarded-For": "10.0.0.7"}, http.StatusForbidden},
		"forwarded-for cannot help a missing proto": {"10.0.0.7:5555", map[string]string{"X-Forwarded-For": "10.0.0.7"}, http.StatusForbidden},
		"unparsable peer":                           {"not-an-address", https, http.StatusForbidden},
	} {
		t.Run(name, func(t *testing.T) {
			got := transportStatus(t, agents.Options{TrustedProxies: proxies}, "", tc.remote, tc.headers)
			if got != tc.want {
				t.Fatalf("status = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestNoTrustedProxiesMeansTheHeaderIsIgnored(t *testing.T) {
	got := transportStatus(t, agents.Options{}, "", "10.0.0.7:5555", map[string]string{"X-Forwarded-Proto": "https"})
	if got != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", got)
	}
}

func TestTailnetTransport(t *testing.T) {
	for name, tc := range map[string]struct {
		local, remote string
		want          int
	}{
		"tailnet to tailnet v4":          {"100.64.0.1", "100.100.1.2:4000", http.StatusBadRequest},
		"tailnet to tailnet v6":          {"fd7a:115c:a1e0::1", "[fd7a:115c:a1e0::2]:4000", http.StatusBadRequest},
		"mapped v6 on both ends":         {"::ffff:100.64.0.1", "[::ffff:100.64.0.2]:4000", http.StatusBadRequest},
		"tailnet local, LAN remote":      {"100.64.0.1", "192.168.1.5:4000", http.StatusForbidden},
		"tailnet local, public remote":   {"100.64.0.1", "203.0.113.9:4000", http.StatusForbidden},
		"LAN local, tailnet remote":      {"192.168.1.2", "100.64.0.2:4000", http.StatusForbidden},
		"public local, tailnet remote":   {"203.0.113.1", "100.64.0.2:4000", http.StatusForbidden},
		"edge below the range":           {"100.63.255.255", "100.64.0.2:4000", http.StatusForbidden},
		"edge above the range":           {"100.64.0.1", "100.128.0.0:4000", http.StatusForbidden},
		"loopback to loopback":           {"127.0.0.1", "127.0.0.1:4000", http.StatusForbidden},
		"loopback local, tailnet remote": {"127.0.0.1", "100.64.0.2:4000", http.StatusForbidden},
		"no local address in context":    {"", "100.64.0.2:4000", http.StatusForbidden},
	} {
		t.Run(name, func(t *testing.T) {
			got := transportStatus(t, agents.Options{}, tc.local, tc.remote, nil)
			if got != tc.want {
				t.Fatalf("status = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestTailnetTransportDoesNotTrustForwardedHeaders(t *testing.T) {
	// A LAN peer cannot borrow a tailnet identity through headers.
	got := transportStatus(t, agents.Options{}, "100.64.0.1", "192.168.1.5:4000",
		map[string]string{"X-Forwarded-For": "100.64.0.2", "X-Real-Ip": "100.64.0.2"})
	if got != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", got)
	}
}

func TestInsecureFlagStillAcceptsEverything(t *testing.T) {
	got := transportStatus(t, agents.Options{AllowInsecure: true}, "192.168.1.2", "203.0.113.9:4000", nil)
	if got != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", got)
	}
}

func TestTrustedProxyUpgradeEndToEnd(t *testing.T) {
	st := openStore(t)
	svc := agents.New(st, agents.Options{TrustedProxies: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}})
	t.Cleanup(svc.Close)
	srv := httptest.NewServer(svc.Handler())
	t.Cleanup(srv.Close)
	_, cred, _ := agents.Mint(context.Background(), st, "vm", time.Now())

	if got := statusOf(upgrade(t, srv.URL, cred)); got != http.StatusForbidden {
		t.Fatalf("without the header: status = %d, want 403", got)
	}
	status, rw := dialWith(t, srv.URL, cred, map[string]string{"X-Forwarded-Proto": "https"})
	if status != http.StatusSwitchingProtocols || rw == nil {
		t.Fatalf("with the header: status = %d, want 101 and an open stream", status)
	}
}

func parsePrefixes(cidrs ...string) []netip.Prefix {
	out := make([]netip.Prefix, 0, len(cidrs))
	for _, c := range cidrs {
		out = append(out, netip.MustParsePrefix(c))
	}
	return out
}
