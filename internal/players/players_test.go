package players

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func serve(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestParse(t *testing.T) {
	cases := []struct {
		name, body string
		want       Count
		ok         bool
	}{
		{"good", `{"clients":3,"maxclients":18,"name":"x","cars":["a"]}`, Count{Online: 3, Max: 18}, true},
		{"empty server", `{"clients":0,"maxclients":10}`, Count{Online: 0, Max: 10}, true},
		{"practice", `{"clients":1,"maxclients":10,"session":0}`, Count{Online: 1, Max: 10, Session: Practice}, true},
		{"qualify", `{"clients":1,"maxclients":10,"session":1}`, Count{Online: 1, Max: 10, Session: Qualify}, true},
		{"race", `{"clients":1,"maxclients":10,"session":2}`, Count{Online: 1, Max: 10, Session: Race}, true},
		{"unknown session id", `{"clients":1,"maxclients":10,"session":3}`, Count{Online: 1, Max: 10}, true},
		{"negative session id", `{"clients":1,"maxclients":10,"session":-1}`, Count{Online: 1, Max: 10}, true},
		{"session of the wrong type", `{"clients":1,"maxclients":10,"session":"race"}`, Count{Online: 1, Max: 10}, true},
		{"null session", `{"clients":1,"maxclients":10,"session":null}`, Count{Online: 1, Max: 10}, true},
		{"garbage", `<html>nope`, Count{}, false},
		{"missing", `{"clients":3}`, Count{}, false},
		{"negative", `{"clients":-1,"maxclients":10}`, Count{}, false},
		{"more players than slots", `{"clients":12,"maxclients":10}`, Count{}, false},
		{"absurd", `{"clients":1,"maxclients":99999999}`, Count{}, false},
		{"wrong type", `{"clients":"3","maxclients":10}`, Count{}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Parse(strings.NewReader(tc.body))
			if (err == nil) != tc.ok || got != tc.want {
				t.Fatalf("Parse = %+v, %v; want %+v ok=%v", got, err, tc.want, tc.ok)
			}
		})
	}
}

func TestFetchOversizedIsRefused(t *testing.T) {
	url := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"clients":1,"maxclients":2,"pad":"` + strings.Repeat("x", MaxBodyBytes) + `"}`))
	})
	if _, err := Fetch(t.Context(), NewClient(time.Second), url); err == nil {
		t.Fatal("an oversized body was accepted")
	}
}

func TestFetchTimeoutAndStatus(t *testing.T) {
	slow := serve(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
		_, _ = w.Write([]byte(`{}`))
	})
	if _, err := Fetch(t.Context(), NewClient(50*time.Millisecond), slow); err == nil {
		t.Fatal("a slow server did not time out")
	}
	bad := serve(t, func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "no", http.StatusInternalServerError) })
	if _, err := Fetch(t.Context(), NewClient(time.Second), bad); err == nil {
		t.Fatal("a 500 was accepted")
	}
}

func TestInfoURL(t *testing.T) {
	if got := InfoURL(8081); got != "http://127.0.0.1:8081/INFO" {
		t.Fatalf("InfoURL = %q", got)
	}
}

func TestPollerTracksServerAndGoesUnknown(t *testing.T) {
	url := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"clients":2,"maxclients":10}`))
	})
	var running atomic.Bool
	running.Store(true)
	p := &Poller{URL: func() (string, bool) { return url, running.Load() }, Interval: 5 * time.Millisecond, Timeout: time.Second}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { p.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()

	waitFor(t, func() bool { c, ok := p.Latest(); return ok && c == Count{Online: 2, Max: 10} })
	running.Store(false)
	waitFor(t, func() bool { _, ok := p.Latest(); return !ok })
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestPollerForgetsTheCountWhenTheRunChanges(t *testing.T) {
	url := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"clients":4,"maxclients":10}`))
	})
	var mu sync.Mutex
	began, running := time.Unix(100, 0), true
	set := func(b time.Time, r bool) { mu.Lock(); began, running = b, r; mu.Unlock() }
	p := &Poller{
		URL:      func() (string, bool) { return url, true },
		Session:  func() (time.Time, bool) { mu.Lock(); defer mu.Unlock(); return began, running },
		Interval: time.Hour, Timeout: time.Second,
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { p.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()

	waitFor(t, func() bool { c, ok := p.Latest(); return ok && c.Online == 4 })
	set(time.Unix(100, 0), false) // stopped: unknown at once, no poll needed
	if _, ok := p.Latest(); ok {
		t.Fatal("the count outlived the run")
	}
	set(time.Unix(200, 0), true) // started again before the next poll
	if _, ok := p.Latest(); ok {
		t.Fatal("a new run inherited the old count")
	}
}
