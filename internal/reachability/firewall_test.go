package reachability

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

const gameExe = `C:\ac\AssettoServer.exe`

var gamePorts = Ports{TCP: 9600, UDP: 9600, HTTP: 8081}

// allBlock lists the three profiles, every one blocking inbound by default.
const allBlock = `{"Name":"Domain","Enabled":"True","DefaultInboundAction":"Block","AllowInboundRules":"True"},
 {"Name":"Private","Enabled":"True","DefaultInboundAction":"Block","AllowInboundRules":"True"},
 {"Name":"Public","Enabled":"True","DefaultInboundAction":"Block","AllowInboundRules":"True"}`

func doc(category, profiles string, rules ...string) string {
	return `{"TailscaleCategory":"` + category + `","Profiles":[` + profiles + `],"Rules":[` + strings.Join(rules, ",") + `]}`
}

const (
	allowTCP9600 = `{"Action":"Allow","Profile":"Any","Program":"C:\\ac\\AssettoServer.exe","Protocol":"TCP","LocalPort":"9600","RemoteAddress":"Any"}`
	// Windows prints the mask form and lower-cased paths.
	tailnetTCP9600 = `{"Action":"Allow","Profile":"Any","Program":"c:\\AC\\assettoserver.exe","Protocol":"TCP","LocalPort":"9600","RemoteAddress":"100.64.0.0/255.192.0.0","Interface":"Any","InterfaceType":"Any"}`
	tailnetUDP9600 = `{"Action":"Allow","Profile":"Any","Program":"C:\\ac\\AssettoServer.exe","Protocol":"UDP","LocalPort":"9600","RemoteAddress":"100.64.0.0/10"}`
	tailnetTCP8081 = `{"Action":"Allow","Profile":"Any","Program":"C:\\ac\\AssettoServer.exe","Protocol":"TCP","LocalPort":"8081","RemoteAddress":"100.64.0.0/10"}`
	unrelatedBlock = `{"Action":"Block","Profile":"Any","Program":"Any","Protocol":"TCP","LocalPort":"445","RemoteAddress":"Any"}`
	otherBlock     = `{"Action":"Block","Profile":"Public","Program":"Any","Protocol":"UDP","LocalPort":["5353","1900"],"RemoteAddress":["LocalSubnet"]}`
)

func evalJSON(t *testing.T, doc string) []Check {
	t.Helper()
	snap, err := ParseFirewall([]byte(doc))
	if err != nil {
		t.Fatalf("ParseFirewall: %v", err)
	}
	return EvaluateFirewall(snap, gamePorts, gameExe)
}

func passes(cs []Check) []bool {
	out := make([]bool, len(cs))
	for i, c := range cs {
		out[i] = c.OK
	}
	return out
}

func TestEvaluateFirewallOwnerStates(t *testing.T) {
	before := evalJSON(t, doc("Private", allBlock, allowTCP9600, otherBlock))
	wantNames := []string{"Firewall TCP 9600", "Firewall UDP 9600", "Firewall TCP 8081"}
	for i, c := range before {
		if c.Name != wantNames[i] {
			t.Errorf("check %d name = %q, want %q", i, c.Name, wantNames[i])
		}
	}
	if got := passes(before); !got[0] || got[1] || got[2] {
		t.Fatalf("before = %v, want [true false false]", got)
	}
	want := "Windows Firewall blocks inbound UDP 9600 from the tailnet; set the Tailscale network to Private, or run deploy/windows/firewall.ps1 as administrator"
	if before[1].Detail != want {
		t.Errorf("detail = %q, want %q", before[1].Detail, want)
	}
	// The owner's real state after the script: three tailnet rules,
	// Tailscale on Private, every profile blocking, two unrelated Block rules.
	real := doc("Private", allBlock, tailnetTCP9600, tailnetUDP9600, tailnetTCP8081, unrelatedBlock, otherBlock)
	disabled := doc("", `{"Name":"Domain","Enabled":"False","DefaultInboundAction":"Block"},{"Name":"Private","Enabled":"False","DefaultInboundAction":"NotConfigured"},{"Name":"Public","Enabled":"False","DefaultInboundAction":"Block"}`)
	offForTailscale := doc("Private", `{"Name":"Private","Enabled":"False","DefaultInboundAction":"Block"},{"Name":"Public","Enabled":"True","DefaultInboundAction":"Block"}`)
	for name, d := range map[string]string{"real": real, "disabled": disabled, "off for the Tailscale profile": offForTailscale} {
		for _, c := range evalJSON(t, d) {
			if !c.OK {
				t.Errorf("%s: want all allowed, got %+v", name, c)
			}
		}
	}
}

func TestEvaluateFirewallRules(t *testing.T) {
	udp := func(rule string) string { return doc("Public", allBlock, rule) }
	tests := []struct {
		name string
		doc  string
		want bool // UDP 9600
	}{
		{"any program any port", udp(`{"Action":"Allow","Profile":"Any","Program":"Any","Protocol":"Any","LocalPort":"Any","RemoteAddress":"Any"}`), true},
		{"empty fields mean any", udp(`{"Action":"Allow","Profile":"Any"}`), true},
		{"no action is not an allow", udp(`{"Profile":"Any"}`), false},
		{"other program", udp(`{"Action":"Allow","Profile":"Any","Program":"C:\\x\\other.exe","Protocol":"UDP","LocalPort":"9600"}`), false},
		{"wrong protocol", udp(`{"Action":"Allow","Profile":"Any","Protocol":"TCP","LocalPort":"9600"}`), false},
		{"numeric protocol", udp(`{"Action":"Allow","Profile":"Any","Protocol":"17","LocalPort":"9600"}`), true},
		{"port range", udp(`{"Action":"Allow","Profile":"Any","Protocol":"UDP","LocalPort":"9000-9700"}`), true},
		{"port list", udp(`{"Action":"Allow","Profile":"Any","Protocol":"UDP","LocalPort":["80","9600"]}`), true},
		{"port range misses", udp(`{"Action":"Allow","Profile":"Any","Protocol":"UDP","LocalPort":"9601-9700"}`), false},
		{"named port set", udp(`{"Action":"Allow","Profile":"Any","Protocol":"UDP","LocalPort":"RPC"}`), false},
		{"local subnet only", udp(`{"Action":"Allow","Profile":"Any","Protocol":"UDP","LocalPort":"9600","RemoteAddress":"LocalSubnet"}`), false},
		{"single tailnet host", udp(`{"Action":"Allow","Profile":"Any","Protocol":"UDP","LocalPort":"9600","RemoteAddress":"100.64.0.5"}`), false},
		{"narrower prefix", udp(`{"Action":"Allow","Profile":"Any","Protocol":"UDP","LocalPort":"9600","RemoteAddress":"100.64.0.0/16"}`), false},
		{"wider prefix", udp(`{"Action":"Allow","Profile":"Any","Protocol":"UDP","LocalPort":"9600","RemoteAddress":"100.0.0.0/8"}`), true},
		{"address range", udp(`{"Action":"Allow","Profile":"Any","Protocol":"UDP","LocalPort":"9600","RemoteAddress":"100.64.0.0-100.127.255.255"}`), true},
		{"short range", udp(`{"Action":"Allow","Profile":"Any","Protocol":"UDP","LocalPort":"9600","RemoteAddress":"100.64.0.0-100.100.0.0"}`), false},
		{"address list", udp(`{"Action":"Allow","Profile":"Any","Protocol":"UDP","LocalPort":"9600","RemoteAddress":["10.0.0.0/8","100.64.0.0/10"]}`), true},
		{"bad mask", udp(`{"Action":"Allow","Profile":"Any","Protocol":"UDP","LocalPort":"9600","RemoteAddress":"100.64.0.0/255.0.255.0"}`), false},
		{"store app rule scoped by owner", udp(`{"Action":"Allow","Profile":"Any","Owner":"S-1-5-21-1-2-3-1001","Program":"Any","Protocol":"Any","LocalPort":"Any","RemoteAddress":"Any"}`), false},
		{"store app rule scoped by package", udp(`{"Action":"Allow","Profile":"Any","Package":"S-1-15-2-1-2-3","Program":"Any","Protocol":"Any","LocalPort":"Any","RemoteAddress":"Any"}`), false},
		{"package Any is no scope", udp(`{"Action":"Allow","Profile":"Any","Package":"Any","Owner":""}`), true},
		{"scoped block rule is ignored", udp(`{"Action":"Allow","Profile":"Any"},{"Action":"Block","Profile":"Any","Owner":"S-1-5-21-1-2-3-1001"}`), true},
		{"allow only on Public while Tailscale is Private", doc("Private", allBlock, `{"Action":"Allow","Profile":"Public","Protocol":"UDP","LocalPort":"9600"}`), false},
		{"allow on Private and Public", doc("Private", allBlock, `{"Action":"Allow","Profile":"Public, Private","Protocol":"UDP","LocalPort":"9600"}`), true},
		{"unknown category needs every profile", doc("", allBlock, `{"Action":"Allow","Profile":"Public, Private","Protocol":"UDP","LocalPort":"9600"}`), false},
		{"unknown category, rule on any profile", doc("", allBlock, `{"Action":"Allow","Profile":"Any","Protocol":"UDP","LocalPort":"9600"}`), true},
		{"interface scoped to Wi-Fi", udp(`{"Action":"Allow","Profile":"Any","Protocol":"UDP","LocalPort":"9600","Interface":["Wi-Fi"],"InterfaceType":"Any"}`), false},
		{"interface scoped to Tailscale", udp(`{"Action":"Allow","Profile":"Any","Protocol":"UDP","LocalPort":"9600","Interface":["Wi-Fi","Tailscale"]}`), true},
		{"interface type we cannot judge", udp(`{"Action":"Allow","Profile":"Any","Protocol":"UDP","LocalPort":"9600","InterfaceType":["Wireless"]}`), false},
		{"block wins over allow", udp(`{"Action":"Allow","Profile":"Any","Protocol":"UDP","LocalPort":"9600"},{"Action":"Block","Profile":"Any","Protocol":"UDP","LocalPort":"9600","RemoteAddress":"Any"}`), false},
		{"block of a tailnet host", udp(`{"Action":"Allow","Profile":"Any","Protocol":"UDP","LocalPort":"9600"},{"Action":"Block","Profile":"Any","Protocol":"UDP","LocalPort":"9600","RemoteAddress":"100.64.0.9"}`), false},
		{"block of the LAN does not matter", udp(`{"Action":"Allow","Profile":"Any","Protocol":"UDP","LocalPort":"9600"},{"Action":"Block","Profile":"Any","Protocol":"UDP","LocalPort":"9600","RemoteAddress":"192.168.0.0/16"}`), true},
		{"block on another interface does not matter", udp(`{"Action":"Allow","Profile":"Any","Protocol":"UDP","LocalPort":"9600"},{"Action":"Block","Profile":"Any","Protocol":"UDP","LocalPort":"9600","Interface":"Ethernet"}`), true},
		{"block on a profile Tailscale is not on", doc("Private", allBlock, `{"Action":"Allow","Profile":"Any","Protocol":"UDP","LocalPort":"9600"}`, `{"Action":"Block","Profile":"Public","Protocol":"UDP","LocalPort":"9600"}`), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := evalJSON(t, tt.doc)[1]
			if got.OK != tt.want {
				t.Fatalf("UDP 9600 OK = %v, want %v (%s)", got.OK, tt.want, got.Detail)
			}
		})
	}
}

// Tailscale for Windows installs two inbound allow-all rules for the Domain
// and Private profiles. They open the tailnet exactly when Tailscale's
// network is Private.
func TestEvaluateFirewallTailscaleInRules(t *testing.T) {
	in := `{"Action":"Allow","Profile":"Domain, Private","Program":"Any","Protocol":"Any","LocalPort":"Any","RemoteAddress":"Any","Owner":""}`
	for _, c := range evalJSON(t, doc("Private", allBlock, in, in)) {
		if !c.OK {
			t.Errorf("Tailscale-In with a Private network should open %s", c.Name)
		}
	}
	for _, c := range evalJSON(t, doc("Public", allBlock, in, in)) {
		if c.OK || !strings.Contains(c.Detail, "set the Tailscale network to Private, or run deploy/windows/firewall.ps1 as administrator") {
			t.Errorf("Tailscale-In with a Public network should block %s: %+v", c.Name, c)
		}
	}
}

func TestEvaluateFirewallProfileSettings(t *testing.T) {
	allow := `{"Action":"Allow","Profile":"Any","Protocol":"Any","LocalPort":"Any"}`
	noRules := `{"Name":"Private","Enabled":"True","DefaultInboundAction":"Block","AllowInboundRules":"False"}`
	if evalJSON(t, doc("Private", noRules, allow))[1].OK {
		t.Error("AllowInboundRules=False must ignore allow rules")
	}
	defaultAllow := `{"Name":"Private","Enabled":"True","DefaultInboundAction":"Allow","AllowInboundRules":"True"}`
	if !evalJSON(t, doc("Private", defaultAllow))[1].OK {
		t.Error("default allow should open the port")
	}
	if evalJSON(t, doc("Private", defaultAllow, `{"Action":"Block","Profile":"Any","Protocol":"UDP","LocalPort":"9600"}`))[1].OK {
		t.Error("a Block rule beats a default allow")
	}
}

func TestParseFirewallRejectsGarbage(t *testing.T) {
	tooMany := `{"Profiles":[{"Name":"Public"}],"Rules":[` + strings.Repeat(`{},`, maxFirewallRules) + `{}]}`
	tests := map[string]string{
		"empty":         ``,
		"not json":      `Get-NetFirewallRule : access denied`,
		"no profiles":   `{"Profiles":[],"Rules":[]}`,
		"wrong type":    `{"Profiles":[{"Name":"Public"}],"Rules":[{"LocalPort":5}]}`,
		"too many":      tooMany,
		"too big":       strings.Repeat(" ", maxFirewallBytes+1),
		"long list":     `{"Profiles":[{"Name":"Public"}],"Rules":[{"LocalPort":[` + strings.Repeat(`"1",`, maxFirewallEntries) + `"1"]}]}`,
		"profiles null": `{"Profiles":null}`,
	}
	for name, body := range tests {
		if _, err := ParseFirewall([]byte(body)); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

type fakeProber struct {
	out   string
	err   error
	calls int
}

func (f *fakeProber) Probe(context.Context) ([]byte, error) { f.calls++; return []byte(f.out), f.err }

var ownerBefore = doc("Private", allBlock, allowTCP9600, otherBlock)
var ownerAfter = doc("Private", allBlock, tailnetTCP9600, tailnetUDP9600, tailnetTCP8081, unrelatedBlock, otherBlock)

func TestFirewallCheckerCachesAndBustsOnDemand(t *testing.T) {
	now := fixedNow
	p := &fakeProber{out: ownerBefore}
	f := &FirewallChecker{Prober: p, Program: gameExe, Now: func() time.Time { return now }}
	ctx := context.Background()
	for range 3 {
		if got := f.Check(ctx, gamePorts); len(got) != 3 {
			t.Fatalf("checks = %+v", got)
		}
	}
	if p.calls != 1 {
		t.Fatalf("probed %d times within the TTL, want 1", p.calls)
	}
	// The owner runs the script, then asks for a re-check.
	p.out = ownerAfter
	if got := f.Check(ctx, gamePorts); got[1].OK {
		t.Fatal("still cached before the manual re-check")
	}
	for _, c := range f.Check(ForceFreshFirewall(ctx), gamePorts) {
		if !c.OK {
			t.Fatalf("a forced re-check must read the new rules: %+v", c)
		}
	}
	if p.calls != 2 {
		t.Fatalf("probed %d times, want 2", p.calls)
	}
	now = now.Add(firewallTTL + time.Second)
	f.Check(ctx, gamePorts)
	f.Check(ctx, Ports{TCP: 1, UDP: 2, HTTP: 3})
	if p.calls != 4 {
		t.Fatalf("probed %d times after expiry and a port change, want 4", p.calls)
	}
	if got := (*FirewallChecker)(nil).Check(ctx, gamePorts); got != nil {
		t.Fatalf("nil checker = %+v", got)
	}
}

func TestFirewallCheckerFailureIsNotCachedAndFailsSafe(t *testing.T) {
	p := &fakeProber{err: errors.New("Access is denied\r\n  at line 3")}
	f := &FirewallChecker{Prober: p, Program: gameExe}
	got := f.Check(context.Background(), gamePorts)
	want := "Could not read Windows Firewall rules: Access is denied at line 3"
	if len(got) != 1 || got[0].OK || got[0].Skipped || got[0].Detail != want {
		t.Fatalf("got %+v, want one failing check %q", got, want)
	}
	f.Check(context.Background(), gamePorts)
	if p.calls != 2 {
		t.Fatalf("a failure was cached: %d probes", p.calls)
	}
	p.err, p.out = nil, "not json"
	if got := f.Check(context.Background(), gamePorts); got[0].OK || got[0].Skipped || !strings.HasPrefix(got[0].Detail, "Could not read Windows Firewall rules: ") {
		t.Fatalf("garbage output: %+v", got)
	}
	p.err = context.DeadlineExceeded
	if got := f.Check(context.Background(), gamePorts); !strings.HasSuffix(got[0].Detail, ": timed out") {
		t.Fatalf("timeout: %+v", got)
	}
}

func TestCheckerRunFirewallDrivesState(t *testing.T) {
	healthy := gameServer(t, http.StatusOK)
	run := func(fw *FirewallChecker) Report {
		c := &Checker{Tailscale: fakeTailscale{tn: Tailnet{Up: true, IPv4: "127.0.0.1"}}, Ports: healthy, Firewall: fw, Timeout: time.Second, Now: func() time.Time { return fixedNow }}
		return c.Run(context.Background())
	}
	if r := run(nil); r.State != Reachable || len(r.Checks) != 3 {
		t.Fatalf("no firewall checker: %q %+v", r.State, r.Checks)
	}
	allOpen := doc("Private", `{"Name":"Private","Enabled":"False","DefaultInboundAction":"Block"}`)
	if r := run(&FirewallChecker{Prober: &fakeProber{out: allOpen}, Program: gameExe}); r.State != Reachable {
		t.Fatalf("allowed firewall: %q %+v", r.State, r.Checks)
	}
	r := run(&FirewallChecker{Prober: &fakeProber{err: errors.New("x")}})
	if r.State != Unreachable || !hasFailed(r.Checks, "Firewall") {
		t.Fatalf("unreadable firewall must not read as Reachable: %q %+v", r.State, r.Checks)
	}
	r = run(&FirewallChecker{Prober: &fakeProber{out: ownerBefore}, Program: gameExe})
	if r.State != Unreachable {
		t.Fatalf("blocked firewall: state %q, want Unreachable", r.State)
	}
	if !hasFailed(r.Checks, "Firewall TCP ") {
		t.Fatalf("want a failing firewall check with a reason, got %+v", r.Checks)
	}
}

func TestFirewallScriptIsReadOnlyAndQuotesTheProgram(t *testing.T) {
	script := FirewallScript(`C:\ac\it's\AssettoServer.exe`)
	if !strings.Contains(script, "\n$exe = 'C:\\ac\\it''s\\AssettoServer.exe'\n") {
		t.Errorf("program not quoted: %q", script[:90])
	}
	for _, verb := range []string{"New-", "Set-", "Remove-", "Enable-", "Disable-", "Add-", "Start-Process", "Invoke-"} {
		if strings.Contains(script, verb) {
			t.Errorf("script must not contain %q", verb)
		}
	}
	for _, need := range []string{"-PolicyStore", "ActiveStore"} {
		if !strings.Contains(script, need) {
			t.Errorf("script lacks %q", need)
		}
	}
	if strings.Contains(script, "Filter -All") && !strings.Contains(script, "ApplicationFilter -PolicyStore $store -All") {
		t.Error("only the application filter may be read in bulk: the others need administrator rights")
	}
}

func TestLimitedBuffer(t *testing.T) {
	b := &limitedBuffer{max: 4}
	_, _ = b.Write([]byte("abc"))
	if b.overflow {
		t.Fatal("no overflow yet")
	}
	_, _ = b.Write([]byte("defg"))
	if !b.overflow || b.buf.String() != "abcd" {
		t.Fatalf("got %q overflow=%v", b.buf.String(), b.overflow)
	}
}

// A child's output past the cap is dropped, not reported as a short write:
// os/exec fails the whole run with io.ErrShortWrite otherwise, which is what
// PowerShell's progress records on stderr did on a real Windows host.
func TestLimitedBufferDropsExcessWithoutShortWrite(t *testing.T) {
	b := &limitedBuffer{max: 4}
	n, err := io.Copy(b, strings.NewReader("progress records past the cap"))
	if err != nil {
		t.Fatalf("copy: %v", err)
	}
	if n != int64(len("progress records past the cap")) {
		t.Fatalf("copied %d bytes", n)
	}
	if got := b.buf.String(); got != "prog" || !b.overflow {
		t.Fatalf("kept %q, overflow %v", got, b.overflow)
	}
}

func TestFirewallScriptSilencesProgress(t *testing.T) {
	if !strings.HasPrefix(FirewallScript(`C:\srv\AssettoServer.exe`), "$ProgressPreference = 'SilentlyContinue'") {
		t.Fatal("the script must silence progress records first")
	}
}
