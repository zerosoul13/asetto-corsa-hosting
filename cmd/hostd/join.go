package main

import (
	"bytes"
	"net"
	"net/netip"
	"os"
	"strings"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/reachability"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/web"
)

// newJoinSource returns what the agent client reports as join info: how a
// player joins the server, read fresh each time so a config change shows up.
// It reports false until the server is Running and its config can be read, so
// nothing is sent before hostd knows the facts. reach and invites may be nil.
func newJoinSource(serverCfg, tailnetHost string, sup interface{ Status() lifecycle.Snapshot }, invites *inviteHolder, reach web.Reachability) func() (agent.Join, bool) {
	if serverCfg == "" {
		return nil
	}
	return func() (agent.Join, bool) {
		snap := sup.Status()
		if snap.State != lifecycle.Running {
			return agent.Join{}, false
		}
		data, err := os.ReadFile(serverCfg) //nolint:gosec // G304: the operator names this file with -server-cfg
		if err != nil {
			return agent.Join{}, false
		}
		var report reachability.Report
		if reach != nil {
			report = reach.Latest()
		}
		if !report.CheckedAt.After(snap.Since) {
			// Checked before this run of the server began: it says nothing about
			// it. Keep the address, drop the verdict.
			report.CheckedAt = time.Time{}
		}
		invite := ""
		if invites != nil {
			if got, ok := invites.Get(); ok {
				invite = got.URL
			}
		}
		return buildJoin(data, report, tailnetHost, invite)
	}
}

// buildJoin assembles the join info from the server config, the latest
// reachability report and the invite AssettoServer logged. It reports false
// when the config does not parse.
func buildJoin(cfgData []byte, report reachability.Report, tailnetHost, invite string) (agent.Join, bool) {
	ports, err := reachability.ParseServerConfig(bytes.NewReader(cfgData))
	if err != nil {
		return agent.Join{}, false
	}
	doc := servercfg.Parse(cfgData)
	get := func(key string) string { v, _ := doc.Get("SERVER", key); return v }
	j := agent.Join{
		ServerName: get("NAME"), Track: get("TRACK"),
		TCPPort: ports.TCP, UDPPort: ports.UDP, HTTPPort: ports.HTTP,
		Password: get("PASSWORD"), TailnetIPv4: joinIPv4(report, tailnetHost),
		Reach: joinReach(report),
	}
	j.PasswordSet = j.Password != ""
	for _, car := range strings.Split(get("CARS"), ";") {
		if car = strings.TrimSpace(car); car != "" {
			j.Cars = append(j.Cars, car)
		}
	}
	if j.TailnetIPv4 != "" && invite != "" {
		j.CMInvite, _ = web.TailnetInvite(invite, j.TailnetIPv4)
	}
	return j, true
}

// joinIPv4 is the tailnet address friends join at: the one the reachability
// check observed, else the one hostd was told to listen on.
func joinIPv4(report reachability.Report, tailnetHost string) string {
	host, _, err := net.SplitHostPort(report.Address)
	if err != nil {
		host = tailnetHost
	}
	if ip, err := netip.ParseAddr(host); err == nil && ip.Is4() {
		return ip.String()
	}
	return ""
}

// joinReach maps a report to its wire form; nil until a check has finished.
func joinReach(r reachability.Report) *agent.JoinReach {
	if r.CheckedAt.IsZero() {
		return nil
	}
	out := &agent.JoinReach{State: string(r.State), CheckedAt: r.CheckedAt}
	for _, c := range r.Checks {
		state := agent.CheckFail
		switch {
		case c.Skipped:
			state = agent.CheckSkipped
		case c.OK:
			state = agent.CheckPass
		}
		out.Checks = append(out.Checks, agent.JoinCheck{Name: c.Name, State: state, Detail: c.Detail})
	}
	return out
}
