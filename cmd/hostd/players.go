package main

import (
	"bytes"
	"context"
	"os"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/players"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/reachability"
)

// newPlayersPoller returns the poller that reads the connected-player count
// from AssettoServer's local /INFO, on the HTTP_PORT in server_cfg.ini. It
// reports no address, so the count is unknown, until the server is Running and
// its config can be read. It returns nil when hostd has no server config.
func newPlayersPoller(serverCfg string, sup interface{ Status() lifecycle.Snapshot }) *players.Poller {
	if serverCfg == "" {
		return nil
	}
	return &players.Poller{Session: func() (time.Time, bool) {
		snap := sup.Status()
		return snap.Since, snap.State == lifecycle.Running
	}, URL: func() (string, bool) {
		if sup.Status().State != lifecycle.Running {
			return "", false
		}
		data, err := os.ReadFile(serverCfg) //nolint:gosec // G304: the operator names this file with -server-cfg
		if err != nil {
			return "", false
		}
		ports, err := reachability.ParseServerConfig(bytes.NewReader(data))
		if err != nil {
			return "", false
		}
		return players.InfoURL(ports.HTTP), true
	}}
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

// startPlayers runs the player-count poller in the background and returns what
// the agent client reports from it, and the function that stops it and waits.
// Without a server config there is nothing to read: no source, a no-op stop.
func startPlayers(ctx context.Context, serverCfg string, sup interface{ Status() lifecycle.Snapshot }) (source func() (online, slots int, ok bool), stop func()) {
	poller := newPlayersPoller(serverCfg, sup)
	if poller == nil {
		return nil, func() {}
	}
	ctx, end := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { poller.Run(ctx); close(done) }()
	return playersSource(poller), func() { end(); <-done }
}
