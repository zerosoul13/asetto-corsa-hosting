package main

import (
	"bytes"
	"context"
	"os"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/players"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/reachability"
)

// newPlayersPoller returns the poller that reads the connected-player count
// from AssettoServer's local /INFO, and the drivers from /JSON|, on the
// HTTP_PORT in server_cfg.ini. It reports no address, so both are unknown,
// until the server is Running and its config can be read. It returns nil when
// hostd has no server config.
func newPlayersPoller(serverCfg string, sup interface{ Status() lifecycle.Snapshot }) *players.Poller {
	if serverCfg == "" {
		return nil
	}
	at := func(url func(port int) string) func() (string, bool) {
		return func() (string, bool) {
			port, ok := runningHTTPPort(serverCfg, sup)
			if !ok {
				return "", false
			}
			return url(port), true
		}
	}
	return &players.Poller{Session: func() (time.Time, bool) {
		snap := sup.Status()
		return snap.Since, snap.State == lifecycle.Running
	}, URL: at(players.InfoURL), ListURL: at(players.EntryListURL)}
}

// runningHTTPPort is the HTTP_PORT of server_cfg.ini, and false while the
// server is not Running or the file cannot be read.
func runningHTTPPort(serverCfg string, sup interface{ Status() lifecycle.Snapshot }) (int, bool) {
	if sup.Status().State != lifecycle.Running {
		return 0, false
	}
	data, err := os.ReadFile(serverCfg) //nolint:gosec // G304: the operator names this file with -server-cfg
	if err != nil {
		return 0, false
	}
	ports, err := reachability.ParseServerConfig(bytes.NewReader(data))
	if err != nil {
		return 0, false
	}
	return ports.HTTP, true
}

// rosterSource adapts a poller to the player list the agent client reports.
// A nil poller reports nothing.
func rosterSource(p *players.Poller) func() (agent.Roster, bool) {
	if p == nil {
		return nil
	}
	return func() (agent.Roster, bool) {
		entries, ok := p.Entries()
		if !ok {
			return agent.Roster{}, false
		}
		return toRoster(entries), true
	}
}

// toRoster turns the drivers /JSON| listed into the agent's player list,
// cleaned and bounded.
func toRoster(entries []players.Entry) agent.Roster {
	r := agent.Roster{Players: make([]agent.Player, 0, len(entries))}
	for _, e := range entries {
		r.Players = append(r.Players, agent.Player{Slot: e.Slot, Name: e.Name, Car: e.Car})
	}
	return r.Cleaned()
}

// playersSource adapts a poller to what the agent client reports. A nil poller
// reports nothing.
func playersSource(p *players.Poller) func() (online, slots int, ok bool) {
	if p == nil {
		return nil
	}
	return func() (int, int, bool) {
		c, ok := p.Latest()
		return c.Online, c.Max, ok
	}
}

// sessionSource adapts a poller to the session the agent client reports: ""
// while the count is unknown or /INFO names no session. A nil poller reports
// nothing.
func sessionSource(p *players.Poller) func() string {
	if p == nil {
		return nil
	}
	return func() string {
		c, _ := p.Latest() // an unknown count is the zero Count, with no session
		return c.Session
	}
}

// playerSources is what the agent client reports from the poller.
type playerSources struct {
	count   func() (online, slots int, ok bool)
	session func() string
	roster  func() (agent.Roster, bool)
}

// startPlayers runs the player poller in the background and returns what the
// agent client reports from it, the counts, the session and the drivers, and
// the function that stops it and waits. Without a server config there is
// nothing to read: no sources, a no-op stop.
func startPlayers(ctx context.Context, serverCfg string, sup interface{ Status() lifecycle.Snapshot }) (playerSources, func()) {
	poller := newPlayersPoller(serverCfg, sup)
	if poller == nil {
		return playerSources{}, func() {}
	}
	ctx, end := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { poller.Run(ctx); close(done) }()
	return playerSources{playersSource(poller), sessionSource(poller), rosterSource(poller)}, func() { end(); <-done }
}
