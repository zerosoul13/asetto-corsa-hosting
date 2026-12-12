package agent

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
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
