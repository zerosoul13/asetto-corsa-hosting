// Package reachability answers "can a friend on the tailnet reach the game
// server?" from observed network facts, never from process state.
package reachability

import "time"

// State is what the host screen shows for network reachability.
type State string

const (
	Unknown              State = "Unknown"
	Reachable            State = "Reachable"
	Unreachable          State = "Unreachable"
	TailscaleUnavailable State = "Tailscale unavailable"
)

// Ports are the game server's listening ports, read from server_cfg.ini.
type Ports struct {
	TCP  int
	UDP  int
	HTTP int
}

// Tailnet is this host's observed Tailscale status.
type Tailnet struct {
	Up     bool   // logged in and connected (BackendState "Running")
	IPv4   string // this host's Tailscale IPv4 address, set when Up
	Reason string // why it is not Up, for the operator
}

// Check is one observed fact behind a Report. A Skipped check was not
// probed: it is neither a pass nor a failure and never changes the State.
type Check struct {
	Name    string
	OK      bool
	Skipped bool
	Detail  string
}

// Report is the result of one reachability check run.
type Report struct {
	State     State
	Address   string // host:port friends would join, empty when unknown
	Checks    []Check
	CheckedAt time.Time
}
