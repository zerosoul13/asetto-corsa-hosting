package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/players"
)

func intp(n int) *int { return &n }

func TestStatusFrameRoundTripsWithAndWithoutPlayerCounts(t *testing.T) {
	var wire bytes.Buffer
	codec := NewCodec(nil, &wire)
	if err := codec.Write(Frame{Type: TypeStatus, State: "Running", Players: intp(0), MaxPlayers: intp(18)}); err != nil {
		t.Fatal(err)
	}
	if err := codec.Write(Frame{Type: TypeStatus, State: "Stopped"}); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(wire.String()), "\n")
	if !strings.Contains(lines[0], `"players":0`) || !strings.Contains(lines[0], `"max_players":18`) {
		t.Fatalf("a zero count must still be sent: %s", lines[0])
	}
	if strings.Contains(lines[1], "players") {
		t.Fatalf("an unknown count must be omitted: %s", lines[1])
	}
	first, err := NewCodec(strings.NewReader(lines[0]+"\n"+lines[1]+"\n"), nil).Read()
	if err != nil || first.Players == nil || *first.Players != 0 || first.MaxPlayers == nil || *first.MaxPlayers != 18 {
		t.Fatalf("decoded %+v, %v", first, err)
	}
	var older struct { // what an appd from before the counts decodes
		Type  string `json:"type"`
		State string `json:"state"`
	}
	if err = json.Unmarshal([]byte(lines[0]), &older); err != nil || older.State != "Running" {
		t.Fatalf("older decoder: %+v, %v", older, err)
	}
	second, err := NewCodec(strings.NewReader(lines[1]+"\n"), nil).Read()
	if err != nil || second.Players != nil || second.MaxPlayers != nil {
		t.Fatalf("decoded %+v, %v", second, err)
	}
}

type runningController struct{ nopController }

func (runningController) Status() lifecycle.Snapshot {
	return lifecycle.Snapshot{State: lifecycle.Running}
}

// statusServer reports every status frame a client sends.
func statusServer(t *testing.T) (string, <-chan Frame) {
	t.Helper()
	got := make(chan Frame, 32)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = conn.Write([]byte("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " + Protocol + "\r\n\r\n"))
		codec := NewCodec(buf.Reader, nil)
		for {
			f, err := codec.Read()
			if err != nil {
				return
			}
			if f.Type == TypeStatus {
				got <- f
			}
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL, got
}

func TestClientSendsPlayerCountsAndResendsWhenTheyChange(t *testing.T) {
	url, frames := statusServer(t)
	var online atomic.Int32
	var known atomic.Bool
	c := &Client{
		URL: url, Credential: "x", Controller: runningController{},
		Players:   func() (int, int, bool) { return int(online.Load()), 18, known.Load() },
		Heartbeat: time.Hour, StatusPoll: 5 * time.Millisecond,
		MinBackoff: 5 * time.Millisecond, MaxBackoff: 10 * time.Millisecond,
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	go func() { _ = c.Run(ctx) }()

	next := func() Frame {
		select {
		case f := <-frames:
			return f
		case <-ctx.Done():
			t.Fatal("no status frame arrived")
			return Frame{}
		}
	}
	if f := next(); f.State != "Running" || f.Players != nil || f.MaxPlayers != nil {
		t.Fatalf("first status = %+v, want no counts while unknown", f)
	}
	online.Store(3)
	known.Store(true)
	if f := next(); f.Players == nil || *f.Players != 3 || *f.MaxPlayers != 18 {
		t.Fatalf("status = %+v, want 3 / 18", f)
	}
	online.Store(0)
	if f := next(); f.Players == nil || *f.Players != 0 {
		t.Fatalf("status = %+v, want 0 players", f)
	}
	known.Store(false)
	if f := next(); f.Players != nil {
		t.Fatalf("status = %+v, want the count dropped", f)
	}
}

func TestClientOmitsPlayerCountsWhileNotRunning(t *testing.T) {
	url, frames := statusServer(t)
	c := &Client{
		URL: url, Credential: "x", Controller: nopController{},
		Players:   func() (int, int, bool) { return 5, 18, true },
		Heartbeat: time.Hour, StatusPoll: 5 * time.Millisecond,
		MinBackoff: 5 * time.Millisecond, MaxBackoff: 10 * time.Millisecond,
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	go func() { _ = c.Run(ctx) }()
	select {
	case f := <-frames:
		if f.Players != nil || f.MaxPlayers != nil {
			t.Fatalf("a stopped server sent counts: %+v", f)
		}
	case <-ctx.Done():
		t.Fatal("no status frame arrived")
	}
}

// A poller feeding a client that keeps reconnecting, while the server's run
// changes underneath: exercised under -race, and no stale count may be sent.
func TestPollerFeedsClientAcrossReconnectsAndRuns(t *testing.T) {
	info := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"clients":4,"maxclients":10}`))
	}))
	t.Cleanup(info.Close)

	var run atomic.Int64
	run.Store(1)
	session := func() (time.Time, bool) { r := run.Load(); return time.Unix(r, 0), r > 0 }
	poller := &players.Poller{
		URL: func() (string, bool) { return info.URL, true }, Session: session,
		Interval: 2 * time.Millisecond, Timeout: time.Second,
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	go poller.Run(ctx)

	frames := make(chan Frame, 256)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = conn.Write([]byte("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " + Protocol + "\r\n\r\n"))
		codec := NewCodec(buf.Reader, nil)
		for range 3 { // hang up after a few frames: the client must reconnect
			f, err := codec.Read()
			if err != nil {
				return
			}
			if f.Type == TypeStatus {
				frames <- f
			}
		}
	}))
	t.Cleanup(srv.Close)

	c := &Client{
		URL: srv.URL, Credential: "x", Controller: runningController{},
		Players: func() (int, int, bool) {
			n, ok := poller.Latest()
			return n.Online, n.Max, ok
		},
		Heartbeat: 3 * time.Millisecond, StatusPoll: time.Millisecond,
		MinBackoff: time.Millisecond, MaxBackoff: 2 * time.Millisecond,
	}
	go func() { _ = c.Run(ctx) }()

	seen := 0
	for seen < 3 {
		select {
		case f := <-frames:
			if f.Players != nil {
				seen++
				if *f.Players != 4 || *f.MaxPlayers != 10 {
					t.Fatalf("status = %+v", f)
				}
			}
			run.Add(1) // a restart between frames
		case <-ctx.Done():
			t.Fatalf("only %d status frames carried a count", seen)
		}
	}
}

func TestSessionNamesMatchWhatThePollerReads(t *testing.T) {
	for _, c := range []struct{ wire, poller string }{
		{SessionPractice, players.Practice},
		{SessionQualify, players.Qualify},
		{SessionRace, players.Race},
	} {
		if c.wire != c.poller {
			t.Errorf("wire name %q, poller name %q", c.wire, c.poller)
		}
	}
}

func TestStatusFrameRoundTripsTheSession(t *testing.T) {
	for _, c := range []struct {
		name, session string
		wantKey       bool   // whether the wire carries a "session" key at all
		wantWire      string // the exact key and value, when it does
	}{
		{"race", SessionRace, true, `"session":"race"`},
		{"unknown is omitted", "", false, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			var wire bytes.Buffer
			if err := NewCodec(nil, &wire).Write(Frame{Type: TypeStatus, State: "Running", Session: c.session}); err != nil {
				t.Fatal(err)
			}
			line := wire.String()
			if got := strings.Contains(line, `"session"`); got != c.wantKey {
				t.Fatalf("session key on the wire = %t, want %t: %s", got, c.wantKey, line)
			}
			if c.wantKey && !strings.Contains(line, c.wantWire) {
				t.Fatalf("wire = %s, want %s", line, c.wantWire)
			}
			got, err := NewCodec(strings.NewReader(line), nil).Read()
			if err != nil || got.Session != c.session {
				t.Fatalf("decoded %+v, %v", got, err)
			}
		})
	}
}

func TestClientSendsTheSessionOnlyWhileRunningAndResendsWhenItChanges(t *testing.T) {
	url, frames := statusServer(t)
	var current atomic.Value
	current.Store("")
	c := &Client{
		URL: url, Credential: "x", Controller: runningController{},
		Session:   func() string { return current.Load().(string) },
		Heartbeat: time.Hour, StatusPoll: 5 * time.Millisecond,
		MinBackoff: 5 * time.Millisecond, MaxBackoff: 10 * time.Millisecond,
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	go func() { _ = c.Run(ctx) }()
	next := func() Frame {
		select {
		case f := <-frames:
			return f
		case <-ctx.Done():
			t.Fatal("no status frame arrived")
			return Frame{}
		}
	}
	if f := next(); f.Session != "" {
		t.Fatalf("first status = %+v, want no session while unknown", f)
	}
	for _, s := range []string{SessionPractice, SessionRace, ""} {
		current.Store(s)
		if f := next(); f.Session != s {
			t.Fatalf("status = %+v, want session %q", f, s)
		}
	}

	stoppedURL, stopped := statusServer(t)
	idle := &Client{
		URL: stoppedURL, Credential: "x", Controller: nopController{},
		Session:   func() string { return SessionRace },
		Heartbeat: time.Hour, StatusPoll: 5 * time.Millisecond,
		MinBackoff: 5 * time.Millisecond, MaxBackoff: 10 * time.Millisecond,
	}
	go func() { _ = idle.Run(ctx) }()
	select {
	case f := <-stopped:
		if f.Session != "" {
			t.Fatalf("a stopped server sent a session: %+v", f)
		}
	case <-ctx.Done():
		t.Fatal("no status frame arrived")
	}
}
