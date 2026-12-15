package reachability

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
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
	UFWIPv6     func() (bool, error)                  // Linux: whether UFW filters IPv6 (IPV6=yes in /etc/default/ufw)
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
		UFWIPv6:     func() (bool, error) { return ufwIPv6At("/etc/default/ufw") },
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

// rconProfiles are the Windows Firewall profiles the Block rule must cover.
// The Tailscale adapter's own profile is not enough: a program-wide Allow rule
// on another profile would leave the LAN open.
var rconProfiles = []string{"domain", "private", "public"}

// evaluateRconWindows passes only when every profile (Domain, Private and
// Public) is on and an enabled inbound Block rule covers TCP on port there,
// with no narrowing condition. Block beats Allow, including Tailscale's own
// "Tailscale-In" rule. A rule this code cannot match with certainty does not
// count.
func evaluateRconWindows(snap FirewallSnapshot, port int, program string) RconVerdict {
	for _, name := range rconProfiles {
		p, ok := findProfile(snap, name)
		switch {
		case !ok:
			return rconOff("RCON port %d cannot be proven closed: the firewall report has no %s profile", port, name)
		case strings.EqualFold(strings.TrimSpace(p.Enabled), "false"):
			return rconOff("RCON port %d is reachable (Windows Firewall is off for the %s network)", port, name)
		}
		q := fwQuery{proto: "TCP", port: port, program: program, profile: name}
		if !blockedForEveryone(snap.Rules, q) {
			return rconOff("RCON port %d is reachable from the tailnet (no Windows Firewall block rule for every network profile); run deploy/windows/firewall.ps1 -Rcon %d as administrator", port, port)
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

func findProfile(snap FirewallSnapshot, name string) (FirewallProfile, bool) {
	for _, p := range snap.Profiles {
		if strings.EqualFold(strings.TrimSpace(p.Name), name) {
			return p, true
		}
	}
	return FirewallProfile{}, false
}

// blockedForEveryone reports whether a Block rule matches q with no narrowing
// condition: any interface, interface type, local and remote address, remote
// port and service, for any user and app package, and for any program or the
// game server's own.
func blockedForEveryone(rules []FirewallRule, q fwQuery) bool {
	for _, r := range rules {
		if strings.EqualFold(r.Action, "block") && r.applies(q) && isAny(r.Interface) && isAny(r.InterfaceType) &&
			isAny(r.LocalAddress) && isAny(r.RemoteAddress) && isAny(r.RemotePort) && isAny(stringList{r.Service}) {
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
	if v := evaluateUFW(string(out), port); !v.OK {
		return v
	}
	// Tailnet traffic can arrive over IPv6 (fd7a:...). With UFW's IPv6 off
	// it is not filtered at all.
	if g.UFWIPv6 == nil {
		return rconOff("RCON port %d cannot be proven closed because UFW's IPv6 setting cannot be read", port)
	}
	v6, err := g.UFWIPv6()
	switch {
	case err != nil:
		return rconOff("RCON port %d cannot be proven closed: UFW's IPv6 setting could not be read (%s)", port, shortReason(err))
	case !v6:
		return rconOff("RCON port %d cannot be proven closed: UFW has IPv6 off, so tailnet IPv6 traffic bypasses it", port)
	}
	return RconVerdict{OK: true}
}

// ufwIPv6At reads IPV6= from UFW's default file. A missing key is an error:
// UFW's own default is yes, but this code does not guess.
func ufwIPv6At(path string) (bool, error) {
	data, err := os.ReadFile(path) //nolint:gosec // G304: a fixed system path.
	if err != nil {
		return false, err
	}
	return parseUFWIPv6(string(data))
}

func parseUFWIPv6(text string) (bool, error) {
	value, found := "", false
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if k, v, ok := strings.Cut(line, "="); ok && strings.TrimSpace(k) == "IPV6" {
			value, found = strings.Trim(strings.ToLower(strings.TrimSpace(v)), `"'`), true
		}
	}
	switch {
	case !found:
		return false, errors.New("no IPV6= setting")
	case value == "yes":
		return true, nil
	case value == "no":
		return false, nil
	}
	return false, fmt.Errorf("IPV6=%q is not yes or no", value)
}

// Why a UFW rule row stops the guard.
const (
	ufwRuleFine       = ""
	ufwRuleOpens      = "UFW allows RCON port %d"
	ufwRuleAppProfile = "UFW has app-profile rules hostd cannot check"
	ufwRuleUnreadable = "UFW lists a rule hostd cannot read"
)

// evaluateUFW reads `ufw status verbose`: UFW must be active, deny incoming by
// default and hold no inbound allow rule that could reach port, on any
// interface and from any source. A row it does not fully understand fails.
func evaluateUFW(out string, port int) RconVerdict {
	lines := strings.Split(strings.ReplaceAll(out, "\r", ""), "\n")
	if len(lines) > maxUFWLines {
		return rconOff("RCON port %d cannot be proven closed: the UFW listing is too long to read", port)
	}
	active, denyIn, problem := scanUFW(lines, port)
	switch {
	case problem == ufwRuleOpens:
		return rconOff("RCON port %d is reachable: "+ufwRuleOpens, port, port)
	case problem != ufwRuleFine:
		return rconOff("RCON port %d cannot be proven closed: %s", port, problem)
	case !active:
		return rconOff("RCON port %d is not protected: UFW is not active", port)
	case !denyIn:
		return rconOff("RCON port %d is not protected: UFW does not deny incoming connections by default", port)
	}
	return RconVerdict{OK: true}
}

// scanUFW reads the status, the default policy and the rule rows. problem is
// the most serious thing a rule row showed, ufwRuleFine when none.
func scanUFW(lines []string, port int) (active, denyIn bool, problem string) {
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
			problem = worseUFWProblem(problem, ufwRule(line, port))
		}
	}
	return active, denyIn, problem
}

// worseUFWProblem keeps the more specific of two problems: an open port first.
func worseUFWProblem(a, b string) string {
	if a == ufwRuleOpens || b == ufwRuleFine {
		return a
	}
	if b == ufwRuleOpens || a == ufwRuleFine || (a == ufwRuleUnreadable && b == ufwRuleAppProfile) {
		return b
	}
	return a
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

var (
	// ufwRow splits a rule row into its To, Action and From cells. UFW pads
	// the columns but a long To cell can leave a single space, so the action
	// word is what separates them.
	ufwRow = regexp.MustCompile(`^(.*?)\s+(ALLOW|DENY|REJECT|LIMIT)(?:\s+(IN|OUT|FWD))?\s+(\S.*)$`)
	// ufwTail is what UFW appends to a To or From cell: "(v6)" and "on <iface>".
	ufwTail = regexp.MustCompile(`(\s*\(v6\))?(\s+on\s+\S+)?(\s*\(v6\))?$`)
)

// ufwRule classifies one rule row: ufwRuleFine when it cannot admit inbound
// TCP to port, otherwise why it stops the guard. The interface a rule names
// and its source do not matter: any allow that covers the port opens it. A
// row, action or cell it cannot read is ufwRuleUnreadable.
func ufwRule(row string, port int) string {
	m := ufwRow.FindStringSubmatch(row)
	if m == nil || strings.TrimSpace(m[1]) == "" || !ufwFromReadable(m[4]) {
		return ufwRuleUnreadable
	}
	cols := []string{m[1], m[2] + " " + m[3]}
	inbound, allows, ok := ufwAction(cols[1])
	switch {
	case !ok:
		return ufwRuleUnreadable
	case !allows || !inbound:
		return ufwRuleFine // a deny, or an outbound or forwarded rule
	}
	to := strings.TrimSpace(ufwTail.ReplaceAllString(strings.TrimSpace(cols[0]), ""))
	fields := strings.Fields(to)
	if len(fields) == 0 {
		return ufwRuleUnreadable
	}
	first := fields[0]
	switch {
	case strings.EqualFold(first, "anywhere"):
		return ufwRuleOpens // every port
	case first[0] < '0' || first[0] > '9':
		return ufwRuleAppProfile // OpenSSH, "Nginx Full": ports unknown here
	}
	spec := first
	if len(fields) == 2 && isAddr(first) {
		spec = fields[1] // "10.0.0.5 8082/tcp" names a destination first
	} else if len(fields) != 1 {
		return ufwRuleUnreadable
	}
	if spec[0] < '0' || spec[0] > '9' {
		return ufwRuleUnreadable
	}
	if ufwPortsInclude(spec, port) {
		return ufwRuleOpens
	}
	return ufwRuleFine
}

// ufwFromReadable is true when the From cell starts with Anywhere or an
// address, as UFW prints it; anything else means the row was not split as
// expected.
func ufwFromReadable(from string) bool {
	first, _, _ := strings.Cut(strings.TrimSpace(from), " ")
	return strings.EqualFold(first, "anywhere") || isAddr(first)
}

func isAddr(s string) bool {
	if _, err := netip.ParseAddr(s); err == nil {
		return true
	}
	_, err := netip.ParsePrefix(s)
	return err == nil
}

// ufwAction reads "ALLOW IN", "LIMIT", "DENY OUT"...: whether it is inbound
// (no direction means inbound), whether it admits traffic, and whether it was
// understood.
func ufwAction(cell string) (inbound, allows, ok bool) {
	f := strings.Fields(strings.ToUpper(cell))
	if len(f) < 1 || len(f) > 2 {
		return false, false, false
	}
	switch f[0] {
	case "ALLOW", "LIMIT":
		allows = true
	case "DENY", "REJECT":
	default:
		return false, false, false
	}
	switch {
	case len(f) == 1 || f[1] == "IN":
		return true, allows, true
	case f[1] == "OUT" || f[1] == "FWD":
		return false, allows, true
	}
	return false, false, false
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
