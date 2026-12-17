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

// entryList is a /JSON| body the way AssettoServer 0.0.54 shapes it: one car
// per slot, in session id order, with the driver's name while connected.
const entryList = `{"Features":["SPECTATING_AWARE"],"Cars":[
 {"Model":"ks_mazda_mx5_cup","Skin":"00","DriverName":"Alice","DriverTeam":"","IsRequestedGUID":false,"IsEntryList":true,"IsConnected":true},
 {"Model":"ks_mazda_mx5_cup","Skin":"01","DriverName":null,"DriverTeam":null,"IsRequestedGUID":false,"IsEntryList":true,"IsConnected":false},
 {"Model":"ks_toyota_gt86","Skin":"02","DriverName":"<b>Bob</b>","DriverTeam":"","IsRequestedGUID":false,"IsEntryList":true,"IsConnected":true},
 {"Model":"ks_toyota_gt86","Skin":"03","DriverName":"","IsConnected":true}]}`

func TestParseEntryListGivesEachConnectedDriverTheirSlot(t *testing.T) {
	got, err := ParseEntryList(strings.NewReader(entryList))
	if err != nil {
		t.Fatal(err)
	}
	want := []Entry{{Slot: 0, Name: "Alice", Car: "ks_mazda_mx5_cup"}, {Slot: 2, Name: "<b>Bob</b>", Car: "ks_toyota_gt86"}}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("entries = %+v, want %+v", got, want)
	}
	empty, err := ParseEntryList(strings.NewReader(`{"Cars":[{"Model":"a","IsConnected":false}]}`))
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("nobody connected = %+v, %v; want a known empty list", empty, err)
	}
	for _, bad := range []string{`<html>`, `{}`, `{"Cars":"x"}`, `{"Cars":[` + strings.Repeat(`{},`, maxEntries) + `{}]}`} {
		if _, err := ParseEntryList(strings.NewReader(bad)); err == nil {
			t.Errorf("ParseEntryList(%.40q) was accepted", bad)
		}
	}
}

func TestEntryListURLReachesTheJSONRoute(t *testing.T) {
	if got := EntryListURL(8081); got != "http://127.0.0.1:8081/JSON%7C" {
		t.Fatalf("EntryListURL = %q", got)
	}
	var path string
	url := serve(t, func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		_, _ = w.Write([]byte(entryList))
	})
	got, err := FetchEntryList(t.Context(), NewClient(time.Second), url+"/JSON%7C")
	if err != nil || len(got) != 2 || path != "/JSON|" {
		t.Fatalf("fetch = %+v, %v, path %q", got, err, path)
	}
}

func TestPollerListsTheDriversAndForgetsThemWithTheRun(t *testing.T) {
	var body atomic.Value
	body.Store(entryList)
	mux := http.NewServeMux()
	mux.HandleFunc("/INFO", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"clients":2,"maxclients":10}`)) })
	mux.HandleFunc("/JSON|", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body.Load().(string))) })
	base := serve(t, mux.ServeHTTP)
	var running atomic.Bool
	running.Store(true)
	p := &Poller{
		URL:      func() (string, bool) { return base + "/INFO", true },
		ListURL:  func() (string, bool) { return base + "/JSON%7C", true },
		Session:  func() (time.Time, bool) { return time.Unix(1, 0), running.Load() },
		Interval: 5 * time.Millisecond, Timeout: time.Second,
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { p.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()

	waitFor(t, func() bool { e, ok := p.Entries(); return ok && len(e) == 2 })
	// One leaves: the next poll lists only Alice.
	body.Store(`{"Cars":[{"Model":"m","DriverName":"Alice","IsConnected":true},{"Model":"m","DriverName":null,"IsConnected":false}]}`)
	waitFor(t, func() bool { e, ok := p.Entries(); return ok && len(e) == 1 && e[0].Name == "Alice" })
	running.Store(false)
	waitFor(t, func() bool { _, ok := p.Entries(); return !ok })
}

func TestPollerWithoutAListURLKeepsTheCountAndNoList(t *testing.T) {
	url := serve(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"clients":1,"maxclients":10}`)) })
	p := &Poller{URL: func() (string, bool) { return url, true }, Interval: time.Hour, Timeout: time.Second}
	p.poll(t.Context(), NewClient(time.Second), time.Second)
	if _, ok := p.Latest(); !ok {
		t.Fatal("the count is unknown")
	}
	if _, ok := p.Entries(); ok {
		t.Fatal("a poller without ListURL reports a list")
	}
}
