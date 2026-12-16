package agent

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestPortalURL(t *testing.T) {
	for name, tc := range map[string]struct {
		in   string
		want string
		ok   bool
	}{
		"https":            {in: "https://portal.example", want: "https://portal.example", ok: true},
		"http localhost":   {in: "http://localhost:8190", want: "http://localhost:8190", ok: true},
		"trailing slash":   {in: "https://portal.example/base/", want: "https://portal.example/base", ok: true},
		"absent":           {in: ""},
		"other scheme":     {in: "ftp://portal.example"},
		"javascript":       {in: "javascript:alert(1)"},
		"user info":        {in: "https://user:secret@portal.example"},
		"query":            {in: "https://portal.example/?next=/x"},
		"empty query":      {in: "https://portal.example/?"},
		"fragment":         {in: "https://portal.example/#top"},
		"empty fragment":   {in: "https://portal.example/#"},
		"no host":          {in: "https:///portal"},
		"relative":         {in: "/portal"},
		"not a url":        {in: "http://[::1"},
		"too long":         {in: "https://portal.example/" + strings.Repeat("a", MaxPublicURLBytes)},
		"control char":     {in: "https://portal.example/\x00"},
		"opaque":           {in: "https:portal.example"},
		"uppercase scheme": {in: "HTTPS://portal.example", want: "https://portal.example", ok: true},
	} {
		t.Run(name, func(t *testing.T) {
			got, ok := PortalURL(tc.in)
			if got != tc.want || ok != tc.ok {
				t.Errorf("PortalURL(%q) = %q, %v; want %q, %v", tc.in, got, ok, tc.want, tc.ok)
			}
		})
	}
}

// welcomeServer accepts one upgrade, writes down (as appd would right after
// the 101), then a command no hostd supports, and reports once the client has
// answered it: by then the client has read everything before it.
func welcomeServer(t *testing.T, down []Frame) (string, <-chan struct{}) {
	t.Helper()
	answered := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = conn.Write([]byte("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " + Protocol + "\r\n\r\n"))
		codec := NewCodec(buf.Reader, conn)
		for _, f := range append(down, Frame{Type: TypeCommand, ID: "probe", Action: "probe"}) {
			if err := codec.Write(f); err != nil {
				return
			}
		}
		for {
			f, err := codec.Read()
			if err != nil {
				return
			}
			if f.Type == TypeResult && f.ID == "probe" {
				select {
				case answered <- struct{}{}:
				default:
				}
			}
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL, answered
}

func TestClientReportsAppdsPublicURL(t *testing.T) {
	for name, tc := range map[string]struct {
		down []Frame
		want []string
	}{
		"present":             {down: []Frame{{Type: TypeWelcome, PublicURL: "http://localhost:8190/"}}, want: []string{"http://localhost:8190"}},
		"absent, older appd":  {},
		"welcome without it":  {down: []Frame{{Type: TypeWelcome}}},
		"invalid":             {down: []Frame{{Type: TypeWelcome, PublicURL: "http://user:pw@localhost:8190"}}},
		"not on another type": {down: []Frame{{Type: TypeAck, PublicURL: "http://localhost:8190"}}},
	} {
		t.Run(name, func(t *testing.T) {
			url, answered := welcomeServer(t, tc.down)
			var mu sync.Mutex
			var got []string
			c := &Client{
				URL: url, Credential: "x", Controller: nopController{},
				Heartbeat: time.Hour, StatusPoll: time.Hour,
				OnPortal: func(u string) {
					mu.Lock()
					got = append(got, u)
					mu.Unlock()
				},
			}
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() { _ = c.Run(ctx); close(done) }()
			defer func() { cancel(); <-done }()
			select {
			case <-answered:
			case <-time.After(5 * time.Second):
				t.Fatal("the client never answered the probe command")
			}
			mu.Lock()
			defer mu.Unlock()
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Errorf("OnPortal calls = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestWelcomeFrameWireName(t *testing.T) {
	var b strings.Builder
	if err := NewCodec(nil, &b).Write(Frame{Type: TypeWelcome, PublicURL: "https://portal.example"}); err != nil {
		t.Fatal(err)
	}
	if got, want := b.String(), `{"type":"welcome","public_url":"https://portal.example"}`+"\n"; got != want {
		t.Errorf("wire = %q, want %q", got, want)
	}
	b.Reset()
	if err := NewCodec(nil, &b).Write(Frame{Type: TypeAck}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(b.String(), "public_url") {
		t.Errorf("an empty public_url must be omitted: %q", b.String())
	}
}
