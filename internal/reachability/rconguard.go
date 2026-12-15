package reachability

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	ufwTimeout  = 10 * time.Second
	maxUFWBytes = 256 << 10
	maxUFWLines = 2000
)

// RconVerdict is the outcome of the exposure guard. OK is true only when the
// RCON port is shown to be closed to everything but loopback. Reason is one
// sentence for the owner when it is not. Warnings are things worth knowing on
// a pass.
type RconVerdict struct {
	OK       bool
	Reason   string
	Warnings []string
}

// RconGuard decides whether the game server's RCON port may be switched on.
// AssettoServer binds RCON to every address and has no bind setting, so the
// only safe state is a host firewall that closes the port, and anything this
// code cannot prove counts as open: every error, unknown OS and unreadable
// answer is a failure.
//
// A container fails too. Whether its ports are published is a fact about the
// container runtime that hostd cannot read from inside, and this repository
// has no marker for it, so the RCON port cannot be proven closed there.
type RconGuard struct {
	GOOS        string                                // default runtime.GOOS
	Program     string                                // the game server executable
	Firewall    FirewallProber                        // Windows: reads the rules
	UFW         func(context.Context) ([]byte, error) // Linux: prints `ufw status verbose`
	InContainer func() bool                           // Linux: true inside a container
}

// NewRconGuard returns a guard wired to this host. program is the game server
// executable.
func NewRconGuard(program string) RconGuard {
	return RconGuard{
		GOOS:        runtime.GOOS,
		Program:     program,
		Firewall:    newFirewallProber(program),
		UFW:         func(ctx context.Context) ([]byte, error) { return runUFW(ctx, "ufw") },
		InContainer: func() bool { return inContainerAt("/.dockerenv", "/run/.containerenv") },
	}
}

// Check evaluates the guard for the RCON port.
func (g RconGuard) Check(ctx context.Context, port int) RconVerdict {
	if port < 1 || port > 65535 {
		return rconOff("the RCON port %d is not a valid port", port)
	}
	goos := g.GOOS
	if goos == "" {
		goos = runtime.GOOS
	}
	switch goos {
	case "windows":
		return g.checkWindows(ctx, port)
	case "linux":
		return g.checkLinux(ctx, port)
	}
	return rconOff("RCON port %d cannot be proven closed on %s", port, goos)
}

func rconOff(format string, args ...any) RconVerdict {
	return RconVerdict{Reason: "Live controls off: " + fmt.Sprintf(format, args...)}
}

func (g RconGuard) checkWindows(ctx context.Context, port int) RconVerdict {
	if g.Firewall == nil {
		return rconOff("RCON port %d cannot be proven closed because the Windows Firewall cannot be read", port)
	}
	probeCtx, cancel := context.WithTimeout(ctx, firewallTimeout)
	defer cancel()
	data, err := g.Firewall.Probe(probeCtx)
	if err != nil {
		return rconOff("RCON port %d cannot be proven closed: Windows Firewall rules could not be read (%s)", port, shortReason(err))
	}
	snap, err := ParseFirewall(data)
	if err != nil {
		return rconOff("RCON port %d cannot be proven closed: Windows Firewall rules could not be read (%s)", port, shortReason(err))
	}
	return evaluateRconWindows(snap, port, g.Program)
}

// evaluateRconWindows passes only when an enabled inbound Block rule covers
// TCP on port, from any address, on every profile that governs the tailnet.
// Block beats Allow, including Tailscale's own "Tailscale-In" rule. A rule
// that this code cannot match with certainty does not count.
func evaluateRconWindows(snap FirewallSnapshot, port int, program string) RconVerdict {
	scope := tailnetProfiles(snap)
	if len(scope) == 0 {
		return rconOff("RCON port %d is reachable from the tailnet (Windows Firewall is off for the Tailscale network)", port)
	}
	for _, p := range scope {
		q := fwQuery{proto: "TCP", port: port, program: program, profile: strings.ToLower(strings.TrimSpace(p.Name))}
		if !blockedForEveryone(snap.Rules, q) {
			return rconOff("RCON port %d is reachable from the tailnet (no Windows Firewall block rule); run deploy/windows/firewall.ps1 -Rcon %d as administrator", port, port)
		}
	}
	v := RconVerdict{OK: true}
	for _, r := range snap.Rules {
		if allowsProgramOnPort(r, port, program) {
			v.Warnings = append(v.Warnings, fmt.Sprintf("A Windows Firewall Allow rule covers RCON port %d for the game server; the Block rule still wins, so do not remove it", port))
			break
		}
	}
	return v
}

// blockedForEveryone reports whether a Block rule matches q from any address.
func blockedForEveryone(rules []FirewallRule, q fwQuery) bool {
	for _, r := range rules {
		if strings.EqualFold(r.Action, "block") && r.applies(q) && isAny(r.RemoteAddress) {
			return true
		}
	}
	return false
}

// allowsProgramOnPort is a program-wide (or port-wide) Allow rule for the game
// server executable that would open port if no Block rule applied.
func allowsProgramOnPort(r FirewallRule, port int, program string) bool {
	p := strings.TrimSpace(r.Program)
	return strings.EqualFold(r.Action, "allow") && program != "" && !isAny(stringList{p}) &&
		programMatches(p, program) && protocolMatches(r.Protocol, "TCP") && portMatches(r.LocalPort, port)
}

func (g RconGuard) checkLinux(ctx context.Context, port int) RconVerdict {
	if g.InContainer == nil || g.InContainer() {
		return rconOff("hostd runs in a container, so it cannot prove the RCON port is closed (port %d)", port)
	}
	if g.UFW == nil {
		return rconOff("RCON port %d cannot be proven closed because UFW cannot be read", port)
	}
	ufwCtx, cancel := context.WithTimeout(ctx, ufwTimeout)
	defer cancel()
	out, err := g.UFW(ufwCtx)
	if err != nil {
		return rconOff("RCON port %d cannot be proven closed: UFW status could not be read (%s)", port, shortReason(err))
	}
	return evaluateUFW(string(out), port)
}

var ufwColumns = regexp.MustCompile(`\s{2,}`)

// evaluateUFW reads `ufw status verbose`: UFW must be active, deny incoming by
// default and hold no inbound allow rule that could reach port.
func evaluateUFW(out string, port int) RconVerdict {
	lines := strings.Split(strings.ReplaceAll(out, "\r", ""), "\n")
	if len(lines) > maxUFWLines {
		return rconOff("RCON port %d cannot be proven closed: the UFW listing is too long to read", port)
	}
	active, denyIn, allowed := scanUFW(lines, port)
	switch {
	case allowed:
		return rconOff("RCON port %d is reachable: UFW allows RCON port %d", port, port)
	case !active:
		return rconOff("RCON port %d is not protected: UFW is not active", port)
	case !denyIn:
		return rconOff("RCON port %d is not protected: UFW does not deny incoming connections by default", port)
	}
	return RconVerdict{OK: true}
}

// scanUFW reads the status, the default policy and the rule rows.
func scanUFW(lines []string, port int) (active, denyIn, allowed bool) {
	inRules := false
	for _, line := range lines {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "Status:"):
			active = strings.EqualFold(strings.TrimSpace(strings.TrimPrefix(line, "Status:")), "active")
		case strings.HasPrefix(line, "Default:"):
			denyIn = ufwDeniesIncoming(line)
		case strings.HasPrefix(line, "--"):
			inRules = true
		case inRules && line != "":
			allowed = allowed || ufwRuleAllows(line, port)
		}
	}
	return active, denyIn, allowed
}

// ufwDeniesIncoming reads "Default: deny (incoming), allow (outgoing), ...".
func ufwDeniesIncoming(line string) bool {
	for _, part := range strings.Split(strings.TrimPrefix(line, "Default:"), ",") {
		part = strings.ToLower(strings.TrimSpace(part))
		if strings.HasSuffix(part, "(incoming)") {
			action := strings.TrimSpace(strings.TrimSuffix(part, "(incoming)"))
			return action == "deny" || action == "reject"
		}
	}
	return false
}

// ufwRuleAllows reports whether one rule row lets inbound TCP reach port. A
// row it cannot read counts as allowing.
func ufwRuleAllows(row string, port int) bool {
	cols := ufwColumns.Split(row, -1)
	if len(cols) < 2 {
		return true
	}
	if !ufwAllowsInbound(strings.ToUpper(cols[1])) {
		return false
	}
	to := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(cols[0]), "(v6)"))
	fields := strings.Fields(to)
	if len(fields) == 0 || strings.EqualFold(fields[0], "anywhere") {
		return true // every port, or nothing readable
	}
	spec := fields[len(fields)-1] // "10.0.0.5 8082/tcp" names a destination first
	if c := spec[0]; c < '0' || c > '9' {
		return false // an application profile such as OpenSSH names a service, not a port
	}
	return ufwPortsInclude(spec, port)
}

// ufwAllowsInbound is true for the actions that admit inbound traffic.
func ufwAllowsInbound(action string) bool {
	if !strings.HasPrefix(action, "ALLOW") && !strings.HasPrefix(action, "LIMIT") {
		return false
	}
	return !strings.HasSuffix(action, " OUT") && !strings.HasSuffix(action, " FWD")
}

// ufwPortsInclude reads "8082", "8082/tcp", "8000:8100/tcp" and "80,8082/tcp".
// A spec that is not plain numbers includes the port, to be safe.
func ufwPortsInclude(spec string, port int) bool {
	list, proto, hasProto := strings.Cut(spec, "/")
	if hasProto && !strings.EqualFold(proto, "tcp") {
		return strings.EqualFold(proto, "any") // udp, esp and the like are not TCP
	}
	for _, item := range strings.Split(list, ",") {
		if ufwItemIncludes(item, port) {
			return true
		}
	}
	return false
}

// ufwItemIncludes reads one "8082" or "8000:8100"; text that is not a number
// includes the port.
func ufwItemIncludes(item string, port int) bool {
	lo, hi, isRange := strings.Cut(item, ":")
	first, err := strconv.Atoi(lo)
	if err != nil {
		return true
	}
	last := first
	if isRange {
		if last, err = strconv.Atoi(hi); err != nil {
			return true
		}
	}
	return port >= first && port <= last
}

// runUFW prints `ufw status verbose` for the C locale, with at most
// maxUFWBytes of output. ufw needs root to answer; without it the error says so
// and the guard fails closed.
func runUFW(ctx context.Context, path string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, path, "status", "verbose") //nolint:gosec // G204: the arguments are fixed.
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	cmd.WaitDelay = 2 * time.Second
	out := &limitedBuffer{max: maxUFWBytes}
	stderr := &limitedBuffer{max: 512}
	cmd.Stdout, cmd.Stderr = out, stderr
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(stderr.buf.String()); msg != "" {
			return nil, fmt.Errorf("%w: %s", err, msg)
		}
		return nil, err
	}
	if out.overflow {
		return nil, errors.New("ufw output is too large")
	}
	return out.buf.Bytes(), nil
}

// inContainerAt reports whether any of the marker files exists. Docker writes
// /.dockerenv and Podman /run/.containerenv.
func inContainerAt(markers ...string) bool {
	for _, m := range markers {
		if _, err := os.Stat(m); err == nil {
			return true
		}
	}
	return false
}
