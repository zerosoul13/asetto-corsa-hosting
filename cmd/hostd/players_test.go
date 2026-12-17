package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/players"
)

type snapshotOnly struct{ state lifecycle.State }

func (s snapshotOnly) Status() lifecycle.Snapshot { return lifecycle.Snapshot{State: s.state} }

func TestPlayersPollerUsesTheConfiguredHTTPPortOnlyWhileRunning(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	port := srv.URL[strings.LastIndex(srv.URL, ":")+1:]
	if _, err := strconv.Atoi(port); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(t.TempDir(), "server_cfg.ini")
	if err := os.WriteFile(cfg, []byte("[SERVER]\nHTTP_PORT="+port+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	running := newPlayersPoller(cfg, snapshotOnly{lifecycle.Running})
	if url, ok := running.URL(); !ok || url != "http://127.0.0.1:"+port+"/INFO" {
		t.Fatalf("URL = %q, %v", url, ok)
	}
	if _, ok := newPlayersPoller(cfg, snapshotOnly{lifecycle.Stopped}).URL(); ok {
		t.Fatal("a stopped server is polled")
	}
	if _, ok := newPlayersPoller(filepath.Join(t.TempDir(), "missing.ini"), snapshotOnly{lifecycle.Running}).URL(); ok {
		t.Fatal("an unreadable config is polled")
	}
	if newPlayersPoller("", snapshotOnly{lifecycle.Running}) != nil || playersSource(nil) != nil {
		t.Fatal("no server config should mean no counts")
	}
}

func TestSessionSourceReportsTheSessionTheServerIsRunning(t *testing.T) {
	if sessionSource(nil) != nil {
		t.Fatal("no poller should mean no session source")
	}
	for _, c := range []struct {
		name, body string
		running    bool
		want       string
	}{
		{"practice", `{"clients":0,"maxclients":10,"session":0}`, true, agent.SessionPractice},
		{"race", `{"clients":2,"maxclients":10,"session":2}`, true, agent.SessionRace},
		{"older server without session", `{"clients":2,"maxclients":10}`, true, ""},
		{"not running", `{"clients":2,"maxclients":10,"session":2}`, false, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(c.body)) }))
			defer srv.Close()
			p := &players.Poller{URL: func() (string, bool) { return srv.URL, c.running }, Interval: time.Hour, Timeout: time.Second}
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() { p.Run(ctx); close(done) }()
			defer func() { cancel(); <-done }()
			deadline := time.Now().Add(5 * time.Second)
			for _, known := p.Latest(); c.running && !known; _, known = p.Latest() {
				if time.Now().After(deadline) {
					t.Fatal("the poller never read /INFO")
				}
				time.Sleep(2 * time.Millisecond)
			}
			if got := sessionSource(p)(); got != c.want {
				t.Fatalf("session = %q, want %q", got, c.want)
			}
		})
	}
}

func TestThePollerAlsoReadsTheDriverListOnTheSamePort(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "server_cfg.ini")
	if err := os.WriteFile(cfg, []byte("[SERVER]\nHTTP_PORT=8081\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if url, ok := newPlayersPoller(cfg, snapshotOnly{lifecycle.Running}).ListURL(); !ok || url != "http://127.0.0.1:8081/JSON%7C" {
		t.Fatalf("ListURL = %q, %v", url, ok)
	}
	if _, ok := newPlayersPoller(cfg, snapshotOnly{lifecycle.Stopped}).ListURL(); ok {
		t.Fatal("a stopped server's list is read")
	}
	if rosterSource(nil) != nil {
		t.Fatal("no poller should mean no list")
	}
}

func TestToRosterCleansAndCutsTheServersText(t *testing.T) {
	got := toRoster([]players.Entry{
		{Slot: 0, Name: "Alice", Car: "ks_mazda_mx5_cup"},
		{Slot: 1, Name: "\u202e\u0007 ", Car: "x"}, // nothing left of the name: dropped
		{Slot: 2, Name: "B\u200bob\n" + strings.Repeat("z", 60), Car: strings.Repeat("c", 80)},
	})
	if len(got.Players) != 2 || got.Players[0] != (agent.Player{Slot: 0, Name: "Alice", Car: "ks_mazda_mx5_cup"}) {
		t.Fatalf("roster = %+v", got)
	}
	bob := got.Players[1]
	if bob.Slot != 2 || !strings.HasPrefix(bob.Name, "Bobz") || len([]rune(bob.Name)) != agent.MaxPlayerNameRunes || len([]rune(bob.Car)) != agent.MaxPlayerCarRunes {
		t.Fatalf("bob = %+v", bob)
	}
}
