package agent

import (
	"bufio"
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// testCredential is a fake agent credential, built at run time so secret
// scanners do not mistake the fixture for a real key.
var testCredential = strings.Repeat("0123456789abcdef", 1) + "." + base64.RawStdEncoding.EncodeToString([]byte("secretsecretsecret"))

// pairServer is a fake appd: script runs once per pairing connection with the
// frames already upgraded, and receives the request headers.
func pairServer(t *testing.T, script func(n int, h http.Header, send func(PairFrame))) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != PairPath || r.Header.Get("Upgrade") != PairProtocol {
			http.Error(w, "bad", http.StatusBadRequest)
			return
		}
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = conn.Write([]byte("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " + PairProtocol + "\r\n\r\n"))
		w2 := bufio.NewWriter(conn)
		send := func(f PairFrame) {
			b := `{"type":"` + f.Type + `","code":"` + f.Code + `","expires_in":` + strconv.Itoa(f.ExpiresIn) + `,"credential":"` + f.Credential + `"}` + "\n"
			_, _ = w2.WriteString(b)
			_ = w2.Flush()
		}
		script(int(n.Add(1)), r.Header, send)
	}))
	t.Cleanup(srv.Close)
	return srv, &n
}

func fastClient(url string) *Client {
	return &Client{URL: url, Hostname: "vm-1", MinBackoff: time.Millisecond, MaxBackoff: 5 * time.Millisecond, rnd: func(int64) int64 { return 0 }}
}

func TestPairReceivesTheCredentialAndAnnouncesTheCode(t *testing.T) {
	var gotHost string
	srv, _ := pairServer(t, func(_ int, h http.Header, send func(PairFrame)) {
		gotHost = h.Get(HostnameHeader)
		if h.Get("Authorization") != "" {
			t.Error("pairing must not send a credential")
		}
		send(PairFrame{Type: PairTypeCode, Code: "ABCD-EFGH", ExpiresIn: 600})
		send(PairFrame{Type: PairTypeCredential, Credential: testCredential})
	})
	var code string
	var valid time.Duration
	got, err := fastClient(srv.URL).Pair(t.Context(), func(c string, v time.Duration) { code, valid = c, v })
	if err != nil || got != testCredential {
		t.Fatalf("Pair = %q, %v", got, err)
	}
	if code != "ABCD-EFGH" || valid != 10*time.Minute || gotHost != "vm-1" {
		t.Fatalf("code=%q valid=%v host=%q", code, valid, gotHost)
	}
}

func TestPairRequestsANewCodeWhenTheFirstExpires(t *testing.T) {
	srv, n := pairServer(t, func(i int, _ http.Header, send func(PairFrame)) {
		if i == 1 {
			send(PairFrame{Type: PairTypeCode, Code: "AAAA-AAAA", ExpiresIn: 600})
			send(PairFrame{Type: PairTypeExpired})
			return
		}
		send(PairFrame{Type: PairTypeCode, Code: "BBBB-BBBB", ExpiresIn: 600})
		send(PairFrame{Type: PairTypeCredential, Credential: testCredential})
	})
	var mu sync.Mutex
	var codes []string
	got, err := fastClient(srv.URL).Pair(t.Context(), func(c string, _ time.Duration) { mu.Lock(); codes = append(codes, c); mu.Unlock() })
	if err != nil || got != testCredential || n.Load() != 2 {
		t.Fatalf("Pair = %q, %v after %d connections", got, err, n.Load())
	}
	if strings.Join(codes, ",") != "AAAA-AAAA,BBBB-BBBB" {
		t.Fatalf("codes = %v", codes)
	}
}

func TestPairRetriesWhenAppdIsDownOrDrops(t *testing.T) {
	srv, n := pairServer(t, func(i int, _ http.Header, send func(PairFrame)) {
		if i < 3 {
			return // drop with no code
		}
		send(PairFrame{Type: PairTypeCode, Code: "AAAA-AAAA", ExpiresIn: 600})
		send(PairFrame{Type: PairTypeCredential, Credential: testCredential})
	})
	got, err := fastClient(srv.URL).Pair(t.Context(), func(string, time.Duration) {})
	if err != nil || got != testCredential || n.Load() != 3 {
		t.Fatalf("Pair = %q, %v after %d connections", got, err, n.Load())
	}
}

func TestPairRefusesBadFramesAndKeepsTrying(t *testing.T) {
	for name, bad := range map[string]PairFrame{
		"credential with whitespace": {Type: PairTypeCredential, Credential: "id.sec ret"},
		"credential with newline":    {Type: PairTypeCredential, Credential: "id.secret\\n"},
		"credential without a dot":   {Type: PairTypeCredential, Credential: "nodothere"},
		"empty credential":           {Type: PairTypeCredential},
		"oversized credential":       {Type: PairTypeCredential, Credential: "a." + strings.Repeat("x", 600)},
		"code without validity":      {Type: PairTypeCode, Code: "AAAA-AAAA"},
		"unknown type":               {Type: "shell"},
	} {
		t.Run(name, func(t *testing.T) {
			srv, n := pairServer(t, func(i int, _ http.Header, send func(PairFrame)) {
				if i == 1 {
					if bad.Type == PairTypeCredential {
						send(PairFrame{Type: PairTypeCode, Code: "AAAA-AAAA", ExpiresIn: 600})
					}
					send(bad)
					return
				}
				send(PairFrame{Type: PairTypeCode, Code: "BBBB-BBBB", ExpiresIn: 600})
				send(PairFrame{Type: PairTypeCredential, Credential: testCredential})
			})
			got, err := fastClient(srv.URL).Pair(t.Context(), func(string, time.Duration) {})
			if err != nil || got != testCredential || n.Load() != 2 {
				t.Fatalf("Pair = %q, %v after %d connections; the bad frame must be dropped, not stored", got, err, n.Load())
			}
		})
	}
}

func TestPairStopsWhenContextEnds(t *testing.T) {
	srv, _ := pairServer(t, func(_ int, _ http.Header, send func(PairFrame)) {
		send(PairFrame{Type: PairTypeCode, Code: "AAAA-AAAA", ExpiresIn: 600})
		time.Sleep(2 * time.Second) // never claimed
	})
	ctx, cancel := context.WithCancel(t.Context())
	announced := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := fastClient(srv.URL).Pair(ctx, func(string, time.Duration) { close(announced) })
		done <- err
	}()
	<-announced
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("Pair returned a credential after cancel")
		}
	case <-time.After(time.Second):
		t.Fatal("Pair did not stop")
	}
}

func TestPairEnforcesTransportRules(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	t.Cleanup(srv.Close)
	// A plain-http URL on a public name is refused before any dial.
	c := &Client{URL: "http://appd.example.com"}
	if _, err := c.Pair(t.Context(), func(string, time.Duration) {}); err == nil {
		t.Fatal("plain http to a public host accepted")
	}
	// A tailnet name that resolves to a public address is refused at dial time.
	c = fastClient("http://box.tail1.ts.net")
	c.resolve = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("203.0.113.9")}, nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if _, err := c.Pair(ctx, func(string, time.Duration) {}); err == nil || hits.Load() != 0 {
		t.Fatalf("Pair = %v, listener hits = %d; want refusal with no traffic", err, hits.Load())
	}
}

func TestPairRefusesRedirects(t *testing.T) {
	var followed atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { followed.Add(1) }))
	t.Cleanup(target.Close)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+PairPath, http.StatusFound)
	}))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if _, err := fastClient(srv.URL).Pair(ctx, func(string, time.Duration) {}); err == nil || followed.Load() != 0 {
		t.Fatalf("err=%v followed=%d; a redirect must not be followed", err, followed.Load())
	}
}
