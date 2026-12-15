package reachability

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// firewallTTL is how long a firewall verdict is reused. Rules change
	// rarely, and reading them costs a PowerShell start.
	firewallTTL = 3 * time.Minute
	// firewallTimeout bounds one read of the rules.
	firewallTimeout = 25 * time.Second

	maxFirewallBytes   = 2 << 20
	maxFirewallRules   = 10000
	maxFirewallEntries = 256

	firewallFix = "set the Tailscale network to Private, or run deploy/windows/firewall.ps1 as administrator"
)

// FirewallScript returns the read-only PowerShell that lists the host's
// effective inbound rules as JSON. It never creates, changes or removes
// anything and needs no elevation: it reads ActiveStore, and runs the port,
// address and interface filters only for the rules that can apply to program
// (the bulk -All forms of those need administrator rights). program is the
// game server executable.
func FirewallScript(program string) string {
	return "$ProgressPreference = 'SilentlyContinue'\n$exe = '" + strings.ReplaceAll(program, "'", "''") + "'\n" + firewallScriptBody
}

const firewallScriptBody = `$ErrorActionPreference = 'Stop'
$store = 'ActiveStore'
function Texts($v) { @($v | ForEach-Object { [string]$_ }) }
$profiles = @(Get-NetFirewallProfile -PolicyStore $store | ForEach-Object {
  [pscustomobject]@{ Name = [string]$_.Name; Enabled = [string]$_.Enabled; DefaultInboundAction = [string]$_.DefaultInboundAction; AllowInboundRules = [string]$_.AllowInboundRules }
})
$category = ''
try { $category = [string](Get-NetConnectionProfile -InterfaceAlias 'Tailscale' -ErrorAction Stop | Select-Object -First 1).NetworkCategory } catch { $category = '' }
$programs = @{}; $packages = @{}
Get-NetFirewallApplicationFilter -PolicyStore $store -All | ForEach-Object {
  $programs[[string]$_.InstanceID] = [Environment]::ExpandEnvironmentVariables([string]$_.Program)
  $packages[[string]$_.InstanceID] = [string]$_.Package
}
$subset = @(Get-NetFirewallRule -PolicyStore $store -Direction Inbound -Enabled True | Where-Object {
  $p = $programs[[string]$_.InstanceID]
  (-not $p) -or ($p -ieq 'Any') -or ($p -ieq $exe)
})
$ports = @{}; $addrs = @{}; $ifaces = @{}; $types = @{}; $svcs = @{}
if ($subset.Count -gt 0) {
  $subset | Get-NetFirewallPortFilter | ForEach-Object { $ports[[string]$_.InstanceID] = $_ }
  $subset | Get-NetFirewallAddressFilter | ForEach-Object { $addrs[[string]$_.InstanceID] = $_ }
  $subset | Get-NetFirewallInterfaceFilter | ForEach-Object { $ifaces[[string]$_.InstanceID] = $_ }
  $subset | Get-NetFirewallInterfaceTypeFilter | ForEach-Object { $types[[string]$_.InstanceID] = $_ }
  $subset | Get-NetFirewallServiceFilter | ForEach-Object { $svcs[[string]$_.InstanceID] = $_ }
}
$rules = @($subset | ForEach-Object {
  $id = [string]$_.InstanceID
  [pscustomobject]@{
    Action = [string]$_.Action
    Profile = [string]$_.Profile
    Owner = [string]$_.Owner
    Package = [string]$packages[$id]
    Program = $(if ($programs[$id]) { $programs[$id] } else { 'Any' })
    Protocol = $(if ($ports[$id]) { [string]$ports[$id].Protocol } else { 'Any' })
    LocalPort = @(Texts $ports[$id].LocalPort)
    RemotePort = @(Texts $ports[$id].RemotePort)
    LocalAddress = @(Texts $addrs[$id].LocalAddress)
    RemoteAddress = @(Texts $addrs[$id].RemoteAddress)
    Service = $(if ($svcs[$id]) { [string]$svcs[$id].Service } else { 'Any' })
    Interface = @(Texts $ifaces[$id].InterfaceAlias)
    InterfaceType = @(Texts $types[$id].InterfaceType)
  }
})
[pscustomobject]@{ Profiles = $profiles; TailscaleCategory = $category; Rules = $rules } | ConvertTo-Json -Depth 4 -Compress`

// tailscaleAlias is the Windows name of Tailscale's network adapter.
const tailscaleAlias = "tailscale"

// FirewallProfile is one Windows Firewall profile (Domain, Private, Public).
type FirewallProfile struct {
	Name                 string
	Enabled              string
	DefaultInboundAction string
	AllowInboundRules    string
}

// FirewallRule is one enabled inbound rule that can apply to the game server.
type FirewallRule struct {
	Action        string
	Profile       string
	Owner         string // user SID the rule is scoped to, empty for none
	Package       string // app package the rule is scoped to, empty or Any for none
	Program       string
	Protocol      string
	LocalPort     stringList
	RemotePort    stringList // not read by the reachability checks; the RCON guard needs it
	LocalAddress  stringList // likewise
	RemoteAddress stringList
	Service       string // the Windows service the rule is scoped to, empty or Any for none
	Interface     stringList
	InterfaceType stringList
}

// FirewallSnapshot is what FirewallScript reports. TailscaleCategory is the
// network category of the Tailscale adapter (Public, Private or
// DomainAuthenticated), empty when it could not be read.
type FirewallSnapshot struct {
	Profiles          []FirewallProfile
	TailscaleCategory string
	Rules             []FirewallRule
}

// stringList decodes a JSON string, an array of strings or null: PowerShell
// writes a one-item list as a bare string.
type stringList []string

func (l *stringList) UnmarshalJSON(data []byte) error {
	var one string
	if json.Unmarshal(data, &one) == nil {
		*l = stringList{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(data, &many); err != nil {
		return fmt.Errorf("want a string or an array of strings: %w", err)
	}
	*l = many
	return nil
}

// ParseFirewall decodes FirewallScript output, refusing oversized or empty
// input so garbage cannot become a verdict.
func ParseFirewall(data []byte) (FirewallSnapshot, error) {
	if len(data) > maxFirewallBytes {
		return FirewallSnapshot{}, errors.New("firewall report is too large")
	}
	var snap FirewallSnapshot
	if err := json.Unmarshal(bytes.TrimSpace(data), &snap); err != nil {
		return FirewallSnapshot{}, fmt.Errorf("decode firewall report: %w", err)
	}
	if len(snap.Profiles) == 0 {
		return FirewallSnapshot{}, errors.New("firewall report has no profiles")
	}
	if len(snap.Rules) > maxFirewallRules {
		return FirewallSnapshot{}, errors.New("firewall report has too many rules")
	}
	for _, r := range snap.Rules {
		if len(r.LocalPort) > maxFirewallEntries || len(r.RemoteAddress) > maxFirewallEntries {
			return FirewallSnapshot{}, errors.New("firewall rule has too many entries")
		}
	}
	return snap, nil
}

// fwQuery is one port the evaluator asks about, on one profile.
type fwQuery struct {
	proto   string
	port    int
	program string
	profile string
}

// EvaluateFirewall says, for each of the three ports friends need, whether
// Windows Firewall lets a tailnet address reach it. program is the game
// server executable; a rule scoped to another program does not count. A port
// is open when the firewall is off for the Tailscale profile, or when rules
// are honoured, an Allow rule covers it and no Block rule applies (Block
// wins). A rule condition this code cannot judge never opens a port.
func EvaluateFirewall(snap FirewallSnapshot, ports Ports, program string) []Check {
	scope := tailnetProfiles(snap)
	needs := []struct {
		proto string
		port  int
	}{{"TCP", ports.TCP}, {"UDP", ports.UDP}, {"TCP", ports.HTTP}}
	checks := make([]Check, 0, len(needs))
	for _, n := range needs {
		c := Check{Name: fmt.Sprintf("Firewall %s %d", n.proto, n.port)}
		if portOpen(snap, scope, fwQuery{proto: n.proto, port: n.port, program: program}) {
			c.OK, c.Detail = true, "allowed from the tailnet"
		} else {
			c.Detail = fmt.Sprintf("Windows Firewall blocks inbound %s %d from the tailnet; %s", n.proto, n.port, firewallFix)
		}
		checks = append(checks, c)
	}
	return checks
}

// tailnetProfiles are the enabled profiles that govern tailnet traffic: the
// Tailscale adapter's own, or every enabled one when that is unknown.
func tailnetProfiles(snap FirewallSnapshot) []FirewallProfile {
	want := ""
	switch strings.ToLower(strings.TrimSpace(snap.TailscaleCategory)) {
	case "public":
		want = "public"
	case "private":
		want = "private"
	case "domainauthenticated", "domain":
		want = "domain"
	}
	var out []FirewallProfile
	for _, p := range snap.Profiles {
		name := strings.ToLower(strings.TrimSpace(p.Name))
		if (want == "" || name == want) && !strings.EqualFold(strings.TrimSpace(p.Enabled), "false") {
			out = append(out, p)
		}
	}
	return out
}

func portOpen(snap FirewallSnapshot, scope []FirewallProfile, q fwQuery) bool {
	for _, p := range scope {
		q.profile = strings.ToLower(strings.TrimSpace(p.Name))
		if !profileOpen(snap, p, q) {
			return false
		}
	}
	return true
}

func profileOpen(snap FirewallSnapshot, p FirewallProfile, q fwQuery) bool {
	if blockedByRule(snap.Rules, q) {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(p.DefaultInboundAction), "allow") {
		return true
	}
	return !strings.EqualFold(strings.TrimSpace(p.AllowInboundRules), "false") && allowedByRule(snap.Rules, q)
}

func blockedByRule(rules []FirewallRule, q fwQuery) bool {
	for _, r := range rules {
		if strings.EqualFold(r.Action, "block") && r.applies(q) && overlapsTailnet(r.RemoteAddress) {
			return true
		}
	}
	return false
}

// allowedByRule needs an Allow rule that covers the whole tailnet range. An
// interface-type condition cannot be matched to Tailscale's adapter, so such
// a rule never counts.
func allowedByRule(rules []FirewallRule, q fwQuery) bool {
	for _, r := range rules {
		if strings.EqualFold(r.Action, "allow") && r.applies(q) && coversTailnet(r.RemoteAddress) && isAny(r.InterfaceType) {
			return true
		}
	}
	return false
}

// applies reports whether the rule's profile, protocol, port, program and
// interface conditions include q.
func (r FirewallRule) applies(q fwQuery) bool {
	if !isAny(stringList{r.Owner, r.Package}) {
		return false // scoped to one user or app, which is not the game server
	}
	return profileIncludes(r.Profile, q.profile) && protocolMatches(r.Protocol, q.proto) &&
		portMatches(r.LocalPort, q.port) && programMatches(r.Program, q.program) && interfaceMatches(r.Interface)
}

func profileIncludes(ruleProfile, profile string) bool {
	for _, part := range strings.Split(ruleProfile, ",") {
		part = strings.ToLower(strings.TrimSpace(part))
		if part == "" || part == "any" || part == "all" || part == profile {
			return true
		}
	}
	return false
}

// isAny is true for no condition at all or the single value Any.
func isAny(list stringList) bool {
	for _, v := range list {
		if v = strings.ToLower(strings.TrimSpace(v)); v != "" && v != "any" && v != "*" {
			return false
		}
	}
	return true
}

// interfaceMatches is true for a rule on any interface or on Tailscale's.
func interfaceMatches(list stringList) bool {
	if isAny(list) {
		return true
	}
	for _, v := range list {
		if strings.EqualFold(strings.TrimSpace(v), tailscaleAlias) {
			return true
		}
	}
	return false
}

func protocolMatches(ruleProto, want string) bool {
	p := strings.ToLower(strings.TrimSpace(ruleProto))
	switch p {
	case "", "any", "*":
		return true
	case "6":
		p = "tcp"
	case "17":
		p = "udp"
	}
	return p == strings.ToLower(want)
}

func portMatches(list stringList, port int) bool {
	if len(list) == 0 {
		return true
	}
	for _, entry := range list {
		if portEntryMatches(strings.ToLower(strings.TrimSpace(entry)), port) {
			return true
		}
	}
	return false
}

// portEntryMatches reads "any", "9600" or "9000-9700"; a named set such as
// RPC is not a plain port and never matches.
func portEntryMatches(entry string, port int) bool {
	if entry == "any" || entry == "*" {
		return true
	}
	lo, hi, isRange := strings.Cut(entry, "-")
	first, err := strconv.Atoi(lo)
	if err != nil {
		return false
	}
	last := first
	if isRange {
		if last, err = strconv.Atoi(hi); err != nil {
			return false
		}
	}
	return port >= first && port <= last
}

func programMatches(ruleProgram, want string) bool {
	p := strings.TrimSpace(ruleProgram)
	if p == "" || strings.EqualFold(p, "any") {
		return true
	}
	return want != "" && normalizeProgram(p) == normalizeProgram(want)
}

func normalizeProgram(p string) string {
	return strings.ToLower(strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(p), "/", `\`), `\`))
}

var (
	tailnetFirst = netip.MustParseAddr("100.64.0.0")
	tailnetLast  = netip.MustParseAddr("100.127.255.255")
	tailnetNet   = netip.MustParsePrefix("100.64.0.0/10")
)

// coversTailnet reports whether one rule entry matches all of 100.64.0.0/10,
// the range Tailscale assigns. A rule with no remote address matches any.
func coversTailnet(list stringList) bool {
	if len(list) == 0 {
		return true
	}
	for _, entry := range list {
		if entryCoversTailnet(strings.ToLower(strings.TrimSpace(entry))) {
			return true
		}
	}
	return false
}

func entryCoversTailnet(entry string) bool {
	switch {
	case entry == "any" || entry == "*":
		return true
	case strings.Contains(entry, "/"):
		p, ok := parseAddrMask(entry)
		return ok && p.Bits() <= 10 && p.Contains(tailnetFirst)
	case strings.Contains(entry, "-"):
		return rangeCoversTailnet(entry)
	}
	return false
}

func rangeCoversTailnet(entry string) bool {
	a, b, ok := parseAddrRange(entry)
	return ok && a.Compare(tailnetFirst) <= 0 && b.Compare(tailnetLast) >= 0
}

// overlapsTailnet reports whether any entry of a Block rule's remote
// addresses can match a tailnet address. A rule with none matches all.
func overlapsTailnet(list stringList) bool {
	if len(list) == 0 {
		return true
	}
	for _, entry := range list {
		if entryOverlapsTailnet(strings.ToLower(strings.TrimSpace(entry))) {
			return true
		}
	}
	return false
}

func entryOverlapsTailnet(entry string) bool {
	switch {
	case entry == "any" || entry == "*":
		return true
	case strings.Contains(entry, "/"):
		p, ok := parseAddrMask(entry)
		return ok && p.Overlaps(tailnetNet)
	case strings.Contains(entry, "-"):
		return rangeOverlapsTailnet(entry)
	}
	ip, err := netip.ParseAddr(entry)
	return err == nil && tailnetNet.Contains(ip)
}

func rangeOverlapsTailnet(entry string) bool {
	a, b, ok := parseAddrRange(entry)
	return ok && a.Compare(tailnetLast) <= 0 && b.Compare(tailnetFirst) >= 0
}

func parseAddrRange(entry string) (lo, hi netip.Addr, ok bool) {
	first, last, _ := strings.Cut(entry, "-")
	lo, errLo := netip.ParseAddr(strings.TrimSpace(first))
	hi, errHi := netip.ParseAddr(strings.TrimSpace(last))
	return lo, hi, errLo == nil && errHi == nil
}

// parseAddrMask reads "a.b.c.d/len" and the "a.b.c.d/255.192.0.0" form
// Windows prints.
func parseAddrMask(entry string) (netip.Prefix, bool) {
	addr, mask, _ := strings.Cut(entry, "/")
	if strings.Contains(mask, ".") {
		m, err := netip.ParseAddr(mask)
		if err != nil || !m.Is4() {
			return netip.Prefix{}, false
		}
		bits, ok := maskBits(m.As4())
		if !ok {
			return netip.Prefix{}, false
		}
		mask = strconv.Itoa(bits)
	}
	p, err := netip.ParsePrefix(addr + "/" + mask)
	if err != nil || !p.Addr().Is4() {
		return netip.Prefix{}, false
	}
	return p.Masked(), true
}

// maskBits returns the prefix length of a contiguous netmask.
func maskBits(m [4]byte) (int, bool) {
	v := uint32(m[0])<<24 | uint32(m[1])<<16 | uint32(m[2])<<8 | uint32(m[3])
	n := 0
	for ; n < 32 && v&(1<<(31-n)) != 0; n++ {
	}
	if v<<n != 0 {
		return 0, false
	}
	return n, true
}

// FirewallProber reads the firewall's rules as FirewallScript output.
type FirewallProber interface {
	Probe(ctx context.Context) ([]byte, error)
}

// FirewallChecker turns the host firewall's rules into reachability checks.
// A nil *FirewallChecker, which is what non-Windows hosts get, reports
// nothing. It never changes a rule.
type FirewallChecker struct {
	Prober  FirewallProber
	Program string           // the game server executable
	TTL     time.Duration    // default 3m
	Now     func() time.Time // default time.Now

	mu     sync.Mutex
	at     time.Time
	ports  Ports
	checks []Check
}

type freshKey struct{}

// ForceFreshFirewall marks ctx so FirewallChecker.Check ignores its cache:
// an operator who asked for a re-check wants the rules read again.
func ForceFreshFirewall(ctx context.Context) context.Context {
	return context.WithValue(ctx, freshKey{}, true)
}

// Check returns the firewall checks for ports, reusing a recent answer unless
// ctx came from ForceFreshFirewall. When the rules cannot be read it returns
// one failing check, not cached: an unknown firewall must not read as open.
func (f *FirewallChecker) Check(ctx context.Context, ports Ports) []Check {
	if f == nil || f.Prober == nil {
		return nil
	}
	now, ttl := f.clock()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fresh(ctx, ports, now(), ttl) {
		return append([]Check(nil), f.checks...)
	}
	checks, err := f.read(ctx, ports)
	if ctx.Err() != nil {
		return nil
	}
	if err != nil {
		f.checks = nil
		return []Check{{Name: "Firewall", Detail: "Could not read Windows Firewall rules: " + shortReason(err)}}
	}
	f.at, f.ports, f.checks = now(), ports, checks
	return append([]Check(nil), checks...)
}

// fresh reports whether the cached checks answer this call.
func (f *FirewallChecker) fresh(ctx context.Context, ports Ports, now time.Time, ttl time.Duration) bool {
	return f.checks != nil && f.ports == ports && now.Sub(f.at) < ttl && ctx.Value(freshKey{}) == nil
}

func (f *FirewallChecker) clock() (func() time.Time, time.Duration) {
	now, ttl := f.Now, f.TTL
	if now == nil {
		now = time.Now
	}
	if ttl <= 0 {
		ttl = firewallTTL
	}
	return now, ttl
}

// read probes the rules once and evaluates them.
func (f *FirewallChecker) read(ctx context.Context, ports Ports) ([]Check, error) {
	probeCtx, cancel := context.WithTimeout(ctx, firewallTimeout)
	defer cancel()
	data, err := f.Prober.Probe(probeCtx)
	if err != nil {
		return nil, err
	}
	snap, err := ParseFirewall(data)
	if err != nil {
		return nil, err
	}
	return EvaluateFirewall(snap, ports, f.Program), nil
}

// shortReason is err on one line, at most 120 characters.
func shortReason(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "timed out"
	}
	msg := strings.Join(strings.Fields(err.Error()), " ")
	if r := []rune(msg); len(r) > 120 {
		msg = string(r[:120]) + "…"
	}
	return msg
}

// limitedBuffer keeps at most max bytes and records that it dropped the rest.
type limitedBuffer struct {
	buf      bytes.Buffer
	max      int
	overflow bool
}

// Write keeps what fits and drops the rest, still reporting all of p as
// written: a short count makes os/exec fail the whole run with
// io.ErrShortWrite.
func (l *limitedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	room := l.max - l.buf.Len()
	if n > room {
		l.overflow = true
		p = p[:max(room, 0)]
	}
	l.buf.Write(p)
	return n, nil
}
