package agent

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

func TestBackoffGrowsCapsAndJitters(t *testing.T) {
	lo, hi := time.Second, 30*time.Second
	top := func(n int64) int64 { return n - 1 } // largest jitter
	zero := func(int64) int64 { return 0 }      // smallest jitter

	wantMax := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 30 * time.Second, 30 * time.Second}
	for attempt, ceiling := range wantMax {
		if got := Backoff(attempt, lo, hi, top); got != ceiling {
			t.Errorf("attempt %d, max jitter = %v, want %v", attempt, got, ceiling)
		}
		if got := Backoff(attempt, lo, hi, zero); got != ceiling/2 {
			t.Errorf("attempt %d, min jitter = %v, want %v", attempt, got, ceiling/2)
		}
	}
	if got := Backoff(1<<20, lo, hi, top); got != hi {
		t.Errorf("huge attempt = %v, want the cap %v", got, hi)
	}
}

func TestValidateURL(t *testing.T) {
	for url, ok := range map[string]bool{
		"https://appd.example.com":         true,
		"http://127.0.0.1:8090":            true,
		"http://localhost:8090":            true,
		"http://[::1]:8090":                true,
		"http://appd.example.com":          false,
		"http://100.64.0.7:8090":           true,
		"http://100.100.100.100":           true,
		"http://[fd7a:115c:a1e0::5]:8090":  true,
		"http://box.tail1234.ts.net:8090":  true,
		"http://100.63.255.255:8090":       false,
		"http://100.128.0.0:8090":          false,
		"http://ts.net":                    false,
		"http://box.ts.net.evil.com":       false,
		"http://evil-ts.net":               false,
		"http://192.168.1.5:8090":          false,
		"http://10.0.0.5:8090":             false,
		"ftp://appd.example.com":           false,
		"https://user:pw@appd.example.com": false,
		"appd.example.com":                 false,
		"":                                 false,
	} {
		if err := ValidateURL(url); (err == nil) != ok {
			t.Errorf("ValidateURL(%q) = %v, want ok=%v", url, err, ok)
		}
	}
}

func TestRunRejectsUnusableConfig(t *testing.T) {
	for name, c := range map[string]*Client{
		"plain http off loopback": {URL: "http://appd.example.com", Credential: "x", Controller: nopController{}},
		"no credential":           {URL: "https://appd.example.com", Controller: nopController{}},
		"no controller":           {URL: "https://appd.example.com", Credential: "x"},
	} {
		if err := c.Run(context.Background()); err == nil {
			t.Errorf("%s: Run accepted it", name)
		}
	}
}

// capture is a slog handler that records "retry_in" delays.
type capture struct {
	mu     sync.Mutex
	delays []time.Duration
}

func (c *capture) Enabled(context.Context, slog.Level) bool { return true }
func (c *capture) WithAttrs([]slog.Attr) slog.Handler       { return c }
func (c *capture) WithGroup(string) slog.Handler            { return c }
func (c *capture) Handle(_ context.Context, r slog.Record) error {
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "retry_in" {
			d, _ := time.ParseDuration(a.Value.String())
			c.mu.Lock()
			c.delays = append(c.delays, d)
			c.mu.Unlock()
		}
		return true
	})
	return nil
}

func (c *capture) got() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.delays)
}

// dropper accepts the upgrade and closes the connection at once.
func dropper(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		_, _ = conn.Write([]byte("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " + Protocol + "\r\n\r\n"))
		_ = conn.Close()
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestBackoffKeepsGrowingWhenTheServerAcceptsThenDrops(t *testing.T) {
	srv := dropper(t)
	logs := &capture{}
	c := &Client{
		URL: srv.URL, Credential: "x", Controller: nopController{}, Log: slog.New(logs),
		Heartbeat: time.Hour, MinBackoff: 10 * time.Millisecond, MaxBackoff: 80 * time.Millisecond,
		rnd: func(n int64) int64 { return n - 1 },
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go func() { _ = c.Run(ctx) }()
	deadline := time.Now().Add(4 * time.Second)
	for len(logs.got()) < 4 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	got := logs.got()
	if len(got) < 4 {
		t.Fatalf("only %d reconnects: %v", len(got), got)
	}
	want := []time.Duration{10, 20, 40, 80}
	for i, w := range want {
		if got[i] != w*time.Millisecond {
			t.Fatalf("delays = %v, want 10ms, 20ms, 40ms, 80ms", got[:4])
		}
	}
}

func TestRedirectIsARefusalAndNeverCarriesTheCredential(t *testing.T) {
	var sawAuth atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc(Path, func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/elsewhere", http.StatusFound) })
	mux.HandleFunc("/elsewhere", func(_ http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			sawAuth.Store(true)
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c := &Client{URL: srv.URL, Credential: "x", Controller: nopController{}}
	c.setDefaults()
	_, _, err := c.session(context.Background())
	if err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("err = %v, want a refusal", err)
	}
	if sawAuth.Load() {
		t.Fatal("the credential followed the redirect")
	}
}

// stuck is a stream whose writes block until it is closed.
type stuck struct{ closed chan struct{} }

func (s stuck) Write([]byte) (int, error) { <-s.closed; return 0, io.ErrClosedPipe }
func (s stuck) Close() error              { close(s.closed); return nil }

func TestWriteDeadlineClosesAStuckStream(t *testing.T) {
	s := stuck{closed: make(chan struct{})}
	w := timeoutWriter{w: s, c: s, d: 20 * time.Millisecond}
	done := make(chan error, 1)
	go func() { _, err := w.Write([]byte("x")); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("write should fail")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("write never gave up")
	}
}

func TestValidateURLDoesNotEchoUserinfo(t *testing.T) {
	pw := strings.Repeat("q", 12)
	for _, raw := range []string{"https://user:" + pw + "@appd.example.com", "http://user:" + pw + "@appd.example.com"} {
		if err := ValidateURL(raw); err == nil || strings.Contains(err.Error(), pw) {
			t.Errorf("ValidateURL(%q) = %v; must fail without echoing the password", raw, err)
		}
	}
}

func TestApplyWithoutApplierReturnsClearError(t *testing.T) {
	c := &Client{Controller: nopController{}}
	got := c.execute(context.Background(), Frame{
		Type: TypeCommand, ID: "apply-1", Action: ActionApply, Match: &servercfg.Match{},
	})
	if got.OK || !strings.Contains(got.Error, "-server-cfg") {
		t.Fatalf("apply result = %+v; want a clear missing -server-cfg error", got)
	}
}

// plainDialRig serves a listener that counts accepted connections and lets a
// test decide what a name resolves to.
func plainDialRig(t *testing.T, resolved map[string][]netip.Addr) (c *Client, port string, accepted *atomic.Int32) {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	accepted = new(atomic.Int32)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			_ = conn.Close()
		}
	}()
	_, port, _ = net.SplitHostPort(ln.Addr().String())
	c = &Client{resolve: func(_ context.Context, host string) ([]netip.Addr, error) {
		if a, ok := resolved[host]; ok {
			return a, nil
		}
		return nil, errors.New("no such host")
	}}
	return c, port, accepted
}

func TestPlainHTTPDialRefusesNonTailnetAddresses(t *testing.T) {
	lo := netip.MustParseAddr("127.0.0.1")
	for name, tc := range map[string]struct {
		host  string
		addrs []netip.Addr
	}{
		"ts.net name resolving to a public address":   {"box.tail1.ts.net", []netip.Addr{netip.MustParseAddr("203.0.113.9")}},
		"ts.net name resolving to a LAN address":      {"box.tail1.ts.net", []netip.Addr{netip.MustParseAddr("192.168.1.5")}},
		"one tailnet and one public answer":           {"box.tail1.ts.net", []netip.Addr{netip.MustParseAddr("100.64.0.1"), netip.MustParseAddr("203.0.113.9")}},
		"edge just below the tailnet range":           {"box.tail1.ts.net", []netip.Addr{netip.MustParseAddr("100.63.255.255")}},
		"no addresses":                                {"box.tail1.ts.net", nil},
		"literal public address":                      {"203.0.113.9", nil},
		"loopback mixed with a public answer refused": {"box.tail1.ts.net", []netip.Addr{lo, netip.MustParseAddr("203.0.113.9")}},
	} {
		t.Run(name, func(t *testing.T) {
			c, port, accepted := plainDialRig(t, map[string][]netip.Addr{tc.host: tc.addrs})
			conn, err := c.dialPlain(t.Context(), "tcp", net.JoinHostPort(tc.host, port))
			if err == nil {
				_ = conn.Close()
				t.Fatal("dial succeeded, want refusal")
			}
			time.Sleep(20 * time.Millisecond)
			if n := accepted.Load(); n != 0 {
				t.Fatalf("%d connection(s) reached the listener, want none", n)
			}
		})
	}
}

func TestPlainHTTPDialAllowsLoopbackAndTailnet(t *testing.T) {
	c, port, accepted := plainDialRig(t, map[string][]netip.Addr{
		"box.tail1.ts.net": {netip.MustParseAddr("127.0.0.1")}, // stands in for a tailnet answer we cannot dial in a test
		"localhost":        {netip.MustParseAddr("::1"), netip.MustParseAddr("127.0.0.1")},
	})
	for _, host := range []string{"127.0.0.1", "box.tail1.ts.net", "localhost"} {
		conn, err := c.dialPlain(t.Context(), "tcp", net.JoinHostPort(host, port))
		if err != nil {
			t.Fatalf("%s: %v", host, err)
		}
		_ = conn.Close()
	}
	eventually := time.After(2 * time.Second)
	for accepted.Load() < 3 {
		select {
		case <-eventually:
			t.Fatalf("listener saw %d connections, want 3", accepted.Load())
		case <-time.After(5 * time.Millisecond):
		}
	}
	for _, ip := range []string{"100.64.0.1", "100.127.255.255", "fd7a:115c:a1e0::1", "::ffff:100.64.0.1", "::1"} {
		if !plainAllowed(netip.MustParseAddr(ip)) {
			t.Errorf("plainAllowed(%s) = false, want true", ip)
		}
	}
	for _, ip := range []string{"100.128.0.0", "10.0.0.1", "203.0.113.9"} {
		if plainAllowed(netip.MustParseAddr(ip)) {
			t.Errorf("plainAllowed(%s) = true, want false", ip)
		}
	}
}

func TestDefaultTransportGuardsOnlyPlainHTTP(t *testing.T) {
	for url, guarded := range map[string]bool{"http://box.tail1.ts.net": true, "https://appd.example.com": false} {
		c := &Client{URL: url}
		c.setDefaults()
		tr := c.HTTPClient.Transport.(*http.Transport)
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
		t.Setenv("HTTP_PROXY", "http://proxy.invalid:3128")
		t.Setenv("HTTPS_PROXY", "http://proxy.invalid:3128")
		if guarded {
			if p, _ := tr.Proxy(req); p != nil {
				t.Errorf("%s: proxy %v used for plain http; the guard would check the proxy, not the target", url, p)
			}
		}
		if got := c.guardPlain; got != guarded {
			t.Errorf("%s: guardPlain = %v, want %v", url, got, guarded)
		}
	}
}

// inventoryServer accepts upgrades and reports, per connection, the inventory
// frames received. When drop is set it closes the connection after the first
// complete batch, so the client must reconnect.
func inventoryServer(t *testing.T, drop bool) (string, <-chan []Frame) {
	t.Helper()
	batches := make(chan []Frame, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = conn.Write([]byte("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " + Protocol + "\r\n\r\n"))
		codec := NewCodec(buf.Reader, nil)
		var got []Frame
		for {
			f, err := codec.Read()
			if err != nil {
				return
			}
			if f.Type != TypeInventory {
				continue
			}
			got = append(got, f)
			if len(got) == f.Parts {
				batches <- got
				if drop {
					return
				}
			}
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL, batches
}

func TestClientSendsInventoryAfterTheScanAndAgainOnReconnect(t *testing.T) {
	url, batches := inventoryServer(t, true)
	var calls atomic.Int32
	inv := bigInventory(1000, 50)
	c := &Client{
		URL: url, Credential: "x", Controller: nopController{},
		Heartbeat: time.Hour, StatusPoll: 5 * time.Millisecond,
		MinBackoff: 5 * time.Millisecond, MaxBackoff: 10 * time.Millisecond,
		Inventory: func() (Inventory, bool) {
			// The first calls are "scan still running".
			return inv, calls.Add(1) > 2
		},
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	go func() { _ = c.Run(ctx) }()

	var batchIDs []string
	for range 2 {
		select {
		case frames := <-batches:
			var cars int
			for _, f := range frames {
				cars += len(f.Cars)
			}
			if cars != 1000 || len(frames) < 2 {
				t.Fatalf("batch = %d frames, %d cars", len(frames), cars)
			}
			batchIDs = append(batchIDs, frames[0].Batch)
		case <-ctx.Done():
			t.Fatalf("only %d inventories arrived; want one per connection", len(batchIDs))
		}
	}
	if batchIDs[0] == batchIDs[1] {
		t.Errorf("both connections used batch id %q", batchIDs[0])
	}
}

func TestClientWithoutInventorySendsNone(t *testing.T) {
	url, batches := inventoryServer(t, false)
	c := &Client{
		URL: url, Credential: "x", Controller: nopController{},
		Heartbeat: 10 * time.Millisecond, StatusPoll: 5 * time.Millisecond,
	}
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	_ = c.Run(ctx)
	select {
	case got := <-batches:
		t.Fatalf("a client with no Inventory sent %d inventory frames", len(got))
	default:
	}
}

func TestClientReportsEachHeartbeat(t *testing.T) {
	url, _ := inventoryServer(t, false)
	beats := make(chan time.Time, 8)
	c := &Client{
		URL: url, Credential: "x", Controller: nopController{},
		Heartbeat: 5 * time.Millisecond, StatusPoll: time.Hour,
		OnHeartbeat: func(at time.Time) {
			select {
			case beats <- at:
			default:
			}
		},
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	before := time.Now()
	go func() { _ = c.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	select {
	case at := <-beats:
		if at.Before(before) {
			t.Errorf("heartbeat time %v is before the client started at %v", at, before)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("OnHeartbeat was never called")
	}
}
