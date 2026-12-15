package reachability

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

const (
	rconBlockAny   = `{"Action":"Block","Profile":"Any","Program":"Any","Protocol":"TCP","LocalPort":"8082","RemoteAddress":"Any"}`
	rconBlockPriv  = `{"Action":"Block","Profile":"Private","Program":"Any","Protocol":"TCP","LocalPort":"8082","RemoteAddress":"Any"}`
	rconBlockRange = `{"Action":"Block","Profile":"Any","Program":"Any","Protocol":"Any","LocalPort":"8000-8100","RemoteAddress":"Any"}`
	tailscaleIn    = `{"Action":"Allow","Profile":"Private","Program":"Any","Protocol":"Any","LocalPort":"Any","RemoteAddress":"100.64.0.0/10","Interface":"Tailscale"}`
	exeAllow       = `{"Action":"Allow","Profile":"Any","Program":"C:\\ac\\AssettoServer.exe","Protocol":"Any","LocalPort":"Any","RemoteAddress":"Any"}`
)

func winGuard(t *testing.T, out string, err error) RconGuard {
	t.Helper()
	return RconGuard{GOOS: "windows", Program: gameExe, Firewall: &fakeProber{out: out, err: err}}
}

func blockWith(extra string) string {
	return `{"Action":"Block","Profile":"Any","Program":"Any","Protocol":"TCP","LocalPort":"8082","RemoteAddress":"Any"` + extra + `}`
}

func TestRconGuardWindows(t *testing.T) {
	noBlock := "no Windows Firewall block rule for every network profile"
	tests := []struct {
		name     string
		doc      string
		ok       bool
		contains string
	}{
		{"block on every profile", doc("Private", allBlock, rconBlockAny), true, ""},
		{"block with every condition spelled Any", doc("Private", allBlock, blockWith(`,"Interface":"Any","InterfaceType":"Any","LocalAddress":"Any","RemotePort":"Any","Service":"Any","Owner":"","Package":""`)), true, ""},
		{"block for the game server's own program", doc("Private", allBlock, `{"Action":"Block","Profile":"Any","Program":"c:\\AC\\assettoserver.exe","Protocol":"TCP","LocalPort":"8082","RemoteAddress":"Any"}`), true, ""},
		{"block range covers the port", doc("Private", allBlock, rconBlockRange), true, ""},
		{"block listed profile by profile", doc("Private", allBlock, `{"Action":"Block","Profile":"Domain, Private, Public","Program":"Any","Protocol":"TCP","LocalPort":"8082","RemoteAddress":"Any"}`), true, ""},
		{"block on the tailscale profile only", doc("Private", allBlock, rconBlockPriv), false, noBlock},
		{"block on two profiles only", doc("Private", allBlock, `{"Action":"Block","Profile":"Domain,Private","Program":"Any","Protocol":"TCP","LocalPort":"8082","RemoteAddress":"Any"}`), false, noBlock},
		{"block on another profile only", doc("Public", allBlock, rconBlockPriv), false, noBlock},
		{"no block rule, tailscale-in allows", doc("Private", allBlock, tailscaleIn), false, "RCON port 8082 is reachable from the tailnet (" + noBlock},
		{"block for another port", doc("Private", allBlock, `{"Action":"Block","Profile":"Any","Program":"Any","Protocol":"TCP","LocalPort":"8083","RemoteAddress":"Any"}`), false, noBlock},
		{"udp block does not cover tcp", doc("Private", allBlock, `{"Action":"Block","Profile":"Any","Program":"Any","Protocol":"UDP","LocalPort":"8082","RemoteAddress":"Any"}`), false, noBlock},
		{"block only for the tailnet leaves the LAN open", doc("Private", allBlock, `{"Action":"Block","Profile":"Any","Program":"Any","Protocol":"TCP","LocalPort":"8082","RemoteAddress":"100.64.0.0/10"}`), false, noBlock},
		{"block on another interface", doc("Private", allBlock, blockWith(`,"Interface":"Ethernet"`)), false, noBlock},
		{"block on the tailscale interface only", doc("Private", allBlock, blockWith(`,"Interface":"Tailscale"`)), false, noBlock},
		{"block on one interface type", doc("Private", allBlock, blockWith(`,"InterfaceType":"Wireless"`)), false, noBlock},
		{"block for one local address", doc("Private", allBlock, blockWith(`,"LocalAddress":"192.168.1.5"`)), false, noBlock},
		{"block for one remote port", doc("Private", allBlock, blockWith(`,"RemotePort":"1000"`)), false, noBlock},
		{"block scoped to a service", doc("Private", allBlock, blockWith(`,"Service":"Spooler"`)), false, noBlock},
		{"block scoped to one user", doc("Private", allBlock, blockWith(`,"Owner":"S-1-5-21-1"`)), false, noBlock},
		{"block scoped to an app package", doc("Private", allBlock, blockWith(`,"Package":"S-1-15-2-1"`)), false, noBlock},
		{"firewall off for one profile", doc("Private", strings.Replace(allBlock, `"Name":"Domain","Enabled":"True"`, `"Name":"Domain","Enabled":"False"`, 1), rconBlockAny), false, "Windows Firewall is off for the domain network"},
		{"profile missing from the report", doc("Private", `{"Name":"Private","Enabled":"True","DefaultInboundAction":"Block","AllowInboundRules":"True"}`, rconBlockAny), false, "no domain profile"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			v := winGuard(t, tc.doc, nil).Check(t.Context(), 8082)
			if v.OK != tc.ok {
				t.Fatalf("OK = %t (%q), want %t", v.OK, v.Reason, tc.ok)
			}
			if tc.ok && v.Reason != "" {
				t.Errorf("a pass carries a reason: %q", v.Reason)
			}
			if !tc.ok && (!strings.HasPrefix(v.Reason, "Live controls off: ") || !strings.Contains(v.Reason, tc.contains) || strings.Contains(v.Reason, "\n")) {
				t.Errorf("Reason = %q, want a one-line 'Live controls off: ...' containing %q", v.Reason, tc.contains)
			}
		})
	}
}

func TestRconGuardWindowsWarnsOnAProgramWideAllowRule(t *testing.T) {
	v := winGuard(t, doc("Private", allBlock, rconBlockAny, exeAllow), nil).Check(t.Context(), 8082)
	if !v.OK || len(v.Warnings) != 1 || !strings.Contains(v.Warnings[0], "Allow rule") {
		t.Fatalf("verdict = %+v, want a pass with one Allow-rule warning", v)
	}
	v = winGuard(t, doc("Private", allBlock, rconBlockAny, allowTCP9600), nil).Check(t.Context(), 8082)
	if !v.OK || len(v.Warnings) != 0 {
		t.Fatalf("a port-specific Allow for another port warned: %+v", v)
	}
	// Another program's rule is not ours.
	other := `{"Action":"Allow","Profile":"Any","Program":"C:\\other.exe","Protocol":"Any","LocalPort":"Any","RemoteAddress":"Any"}`
	if v = winGuard(t, doc("Private", allBlock, rconBlockAny, other), nil).Check(t.Context(), 8082); len(v.Warnings) != 0 {
		t.Fatalf("another program's Allow warned: %+v", v)
	}
}

func TestRconGuardFailsClosedOnAnyError(t *testing.T) {
	for name, g := range map[string]RconGuard{
		"probe error":       winGuard(t, "", errors.New("powershell blew up")),
		"garbage report":    winGuard(t, "not json", nil),
		"no prober":         {GOOS: "windows", Program: gameExe},
		"unsupported os":    {GOOS: "plan9"},
		"ufw missing":       {GOOS: "linux", UFW: func(context.Context) ([]byte, error) { return nil, errors.New("ufw: not found") }, InContainer: func() bool { return false }},
		"ufw not wired":     {GOOS: "linux", InContainer: func() bool { return false }},
		"empty ufw":         linuxGuard(""),
		"container":         {GOOS: "linux", UFW: ufwOut(ufwGood), InContainer: func() bool { return true }},
		"port out of range": winGuard(t, doc("Private", allBlock, rconBlockAny), nil),
	} {
		port := 8082
		if name == "port out of range" {
			port = 0
		}
		v := g.Check(t.Context(), port)
		if v.OK || !strings.HasPrefix(v.Reason, "Live controls off: ") {
			t.Errorf("%s: verdict = %+v, want a failure with a reason", name, v)
		}
	}
}

func ipv6(on bool, err error) func() (bool, error) {
	return func() (bool, error) { return on, err }
}

func TestParseUFWIPv6(t *testing.T) {
	for in, want := range map[string]struct {
		on  bool
		err bool
	}{
		"# comment\nIPV6=yes\n":                       {true, false},
		"IPV6=\"yes\"\nDEFAULT_INPUT_POLICY=\"DROP\"": {true, false},
		"IPV6 = YES":   {true, false},
		"IPV6=no\n":    {false, false},
		"#IPV6=yes\n":  {false, true},
		"":             {false, true},
		"IPV6=maybe\n": {false, true},
	} {
		got, err := parseUFWIPv6(in)
		if got != want.on || (err != nil) != want.err {
			t.Errorf("parseUFWIPv6(%q) = %t, %v; want %t, err=%t", in, got, err, want.on, want.err)
		}
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "ufw")
	if _, err := ufwIPv6At(path); err == nil {
		t.Error("a missing file read as fine")
	}
	if err := os.WriteFile(path, []byte("IPV6=yes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if on, err := ufwIPv6At(path); err != nil || !on {
		t.Errorf("ufwIPv6At = %t, %v", on, err)
	}
}

func TestRconGuardContainerReason(t *testing.T) {
	v := RconGuard{GOOS: "linux", UFW: ufwOut(ufwGood), InContainer: func() bool { return true }, UFWIPv6: ipv6(true, nil)}.Check(t.Context(), 8082)
	if !strings.Contains(v.Reason, "cannot prove the RCON port is closed") {
		t.Fatalf("Reason = %q", v.Reason)
	}
}

// ufwHead and ufwTable build the exact text of `ufw status verbose`.
const ufwHead = "Status: active\nLogging: on (low)\nDefault: deny (incoming), allow (outgoing), disabled (routed)\nNew profiles: skip\n\nTo                         Action      From\n--                         ------      ----\n"

func ufwTable(rows ...string) string { return ufwHead + strings.Join(rows, "\n") + "\n" }

// Rows as UFW prints them, v4 then v6.
const (
	rowSSH     = "22/tcp                     ALLOW IN    Anywhere"
	rowSSHv6   = "22/tcp (v6)                ALLOW IN    Anywhere (v6)"
	rowGameUDP = "9600/udp                   ALLOW IN    Anywhere"
	rowGameTCP = "9600/tcp                   ALLOW IN    Anywhere"
	rowHTTP    = "8081/tcp                   ALLOW IN    Anywhere"
	rowHTTPv6  = "8081/tcp (v6)              ALLOW IN    Anywhere (v6)"
	ufwGood    = ufwHead + rowSSH + "\n" + rowGameUDP + "\n" + rowGameTCP + "\n" + rowHTTP + "\n" + rowSSHv6 + "\n"
)

func ufwOut(s string) func(context.Context) ([]byte, error) {
	return func(context.Context) ([]byte, error) { return []byte(s), nil }
}

func linuxGuard(out string) RconGuard {
	return RconGuard{
		GOOS: "linux", UFW: ufwOut(out), InContainer: func() bool { return false },
		UFWIPv6: func() (bool, error) { return true, nil },
	}
}

func TestRconGuardUFW(t *testing.T) {
	tests := []struct {
		name, out string
		ok        bool
		contains  string
	}{
		{"active, deny incoming, no rule", ufwGood, true, ""},
		{"README's tailscale0 rules for the game ports", ufwTable(
			"9600/tcp on tailscale0     ALLOW IN    Anywhere", "9600/udp on tailscale0     ALLOW IN    Anywhere", "8081/tcp on tailscale0     ALLOW IN    Anywhere",
			"9600/tcp (v6) on tailscale0 ALLOW IN   Anywhere (v6)"), true, ""},
		{"reject incoming counts as closed", strings.Replace(ufwGood, "deny (incoming)", "reject (incoming)", 1), true, ""},
		{"no rules at all", ufwHead, true, ""},
		{"inactive", strings.Replace(ufwGood, "Status: active", "Status: inactive", 1), false, "UFW is not active"},
		{"default allow incoming", strings.Replace(ufwGood, "deny (incoming)", "allow (incoming)", 1), false, "default"},
		{"no default line", strings.Replace(ufwGood, "Default: deny (incoming), allow (outgoing), disabled (routed)\n", "", 1), false, "default"},
		{"allow by port", ufwTable(rowSSH, "8082                       ALLOW IN    Anywhere"), false, "allows RCON port 8082"},
		{"allow tcp from a subnet", ufwTable("8082/tcp                   ALLOW IN    192.168.1.0/24"), false, "allows RCON port 8082"},
		{"allow v6", ufwTable("8082/tcp (v6)              ALLOW IN    Anywhere (v6)"), false, "allows RCON port 8082"},
		{"allow range", ufwTable("8000:8100/tcp             ALLOW IN    Anywhere"), false, "allows RCON port 8082"},
		{"allow list", ufwTable("8081,8082,8083/tcp        ALLOW IN    Anywhere"), false, "allows RCON port 8082"},
		{"allow list of other ports", ufwTable("80,443/tcp                ALLOW IN    Anywhere"), true, ""},
		{"allow list without protocol", ufwTable("80,8082                   ALLOW IN    Anywhere"), false, "allows RCON port 8082"},
		{"limit counts as allow", ufwTable("8082/tcp                   LIMIT IN    Anywhere"), false, "allows RCON port 8082"},
		{"allow to an address and port", ufwTable("10.0.0.5 8082/tcp           ALLOW IN    Anywhere"), false, "allows RCON port 8082"},
		{"allow anywhere", ufwTable("Anywhere                   ALLOW IN    10.0.0.9"), false, "allows RCON port 8082"},
		{"allow any port on one interface", ufwTable("Anywhere on tailscale0     ALLOW IN    Anywhere"), false, "allows RCON port 8082"},
		{"allow a range on tailscale0", ufwTable("8000:9700/tcp on tailscale0  ALLOW IN    Anywhere"), false, "allows RCON port 8082"},
		{"allow the port on tailscale0", ufwTable("8082/tcp on tailscale0      ALLOW IN    Anywhere"), false, "allows RCON port 8082"},
		{"allow the port on tailscale0 over v6", ufwTable("8082/tcp (v6) on tailscale0 ALLOW IN    Anywhere (v6)"), false, "allows RCON port 8082"},
		{"allow with an interface in the from cell", ufwTable("8082/tcp                   ALLOW IN    Anywhere on tailscale0"), false, "allows RCON port 8082"},
		{"a range on tailscale0 that misses the port", ufwTable("9000:9700/tcp on tailscale0  ALLOW IN    Anywhere"), true, ""},
		{"garbled port is not trusted", ufwTable("80x2/tcp                   ALLOW IN    Anywhere"), false, "allows RCON port 8082"},
		{"app profile", ufwTable(rowSSH, "OpenSSH                    ALLOW IN    Anywhere", "OpenSSH (v6)               ALLOW IN    Anywhere (v6)"), false, "UFW has app-profile rules hostd cannot check"},
		{"app profile with a space", ufwTable("Nginx Full                 ALLOW IN    Anywhere"), false, "app-profile rules"},
		{"app profile on an interface", ufwTable("OpenSSH on tailscale0        ALLOW IN    Anywhere"), false, "app-profile rules"},
		{"a denied app profile is fine", ufwTable("OpenSSH                    DENY IN     Anywhere"), true, ""},
		{"a row with two cells", ufwTable("8082/tcp ALLOW IN"), false, "cannot read"},
		{"a row with an unknown action", ufwTable("8082/tcp                   PERMIT IN   Anywhere"), false, "cannot read"},
		{"a row with an unknown direction", ufwTable("8083/tcp                   ALLOW SIDEWAYS Anywhere"), false, "cannot read"},
		{"a row with an empty to cell", ufwTable("(v6)                       ALLOW IN    Anywhere"), false, "cannot read"},
		{"a destination with an odd port", ufwTable("10.0.0.5 ssh              ALLOW IN    Anywhere"), false, "cannot read"},
		{"three words in the to cell", ufwTable("10.0.0.5 8083/tcp extra   ALLOW IN    Anywhere"), false, "cannot read"},
		{"udp only is fine", ufwTable("8082/udp                   ALLOW IN    Anywhere"), true, ""},
		{"other port is fine", ufwTable("8083/tcp                   ALLOW IN    Anywhere"), true, ""},
		{"deny rule is fine", ufwTable("8082/tcp                   DENY IN     Anywhere"), true, ""},
		{"reject rule is fine", ufwTable("8082/tcp                   REJECT IN   Anywhere"), true, ""},
		{"outbound rule is fine", ufwTable("8082/tcp                   ALLOW OUT   Anywhere"), true, ""},
		{"forward rule is fine", ufwTable("8082/tcp                   ALLOW FWD   Anywhere"), true, ""},
		{"range elsewhere is fine", ufwTable("9000:9100/tcp             ALLOW IN    Anywhere"), true, ""},
		{"an open port outranks an app profile", ufwTable("OpenSSH                    ALLOW IN    Anywhere", "8082/tcp                   ALLOW IN    Anywhere"), false, "allows RCON port 8082"},
		{"an app profile after an unreadable row", ufwTable("8082/tcp ALLOW IN", "OpenSSH                    ALLOW IN    Anywhere"), false, "cannot"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			v := linuxGuard(tc.out).Check(t.Context(), 8082)
			if v.OK != tc.ok {
				t.Fatalf("OK = %t (%q), want %t", v.OK, v.Reason, tc.ok)
			}
			if !tc.ok && !strings.Contains(v.Reason, tc.contains) {
				t.Errorf("Reason = %q, want %q", v.Reason, tc.contains)
			}
		})
	}
}

func TestRconGuardUFWLimits(t *testing.T) {
	huge := ufwGood + strings.Repeat(rowSSH+"\n", maxUFWLines+1)
	if v := linuxGuard(huge).Check(t.Context(), 8082); v.OK || !strings.Contains(v.Reason, "too long") {
		t.Fatalf("verdict = %+v, want a failure for an oversized listing", v)
	}
}

func TestRunUFWRunsTheCommandReadOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script")
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "ufw")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n[ \"$1 $2\" = \"status verbose\" ] || exit 3\necho \"Status: active\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	out, err := runUFW(t.Context(), script)
	if err != nil || !strings.Contains(string(out), "Status: active") {
		t.Fatalf("runUFW = %q, %v", out, err)
	}
	bad := filepath.Join(dir, "ufw-bad")
	if err := os.WriteFile(bad, []byte("#!/bin/sh\necho 'ERROR: need root' >&2\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := runUFW(t.Context(), bad); err == nil || !strings.Contains(err.Error(), "need root") {
		t.Fatalf("err = %v, want the stderr text", err)
	}
	if _, err := runUFW(t.Context(), filepath.Join(dir, "missing")); err == nil {
		t.Fatal("a missing ufw binary did not fail")
	}
}

func TestInContainerReadsTheMarkers(t *testing.T) {
	dir := t.TempDir()
	if inContainerAt(filepath.Join(dir, "a"), filepath.Join(dir, "b")) {
		t.Fatal("no marker, yet in a container")
	}
	marker := filepath.Join(dir, "b")
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if !inContainerAt(filepath.Join(dir, "a"), marker) {
		t.Fatal("marker present, yet not in a container")
	}
}

func TestNewRconGuardWiresTheHost(t *testing.T) {
	g := NewRconGuard(gameExe)
	if g.GOOS != runtime.GOOS || g.Program != gameExe || g.InContainer == nil || g.UFW == nil || g.UFWIPv6 == nil {
		t.Fatalf("guard = %+v", g)
	}
	if runtime.GOOS == "windows" && g.Firewall == nil {
		t.Fatal("no firewall prober on Windows")
	}
}

func TestEvaluateFirewallNeverNamesTheRconPort(t *testing.T) {
	// The three checks are the game's own ports, whatever rules exist for RCON.
	cs := evalJSON(t, doc("Private", allBlock, allowTCP9600, rconBlockAny))
	for _, c := range cs {
		if strings.Contains(c.Name, "8082") || strings.Contains(c.Detail, "8082") {
			t.Fatalf("check %+v mentions the RCON port", c)
		}
	}
}

func TestFirewallScriptBlocksRconAndNeverAllowsIt(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "deploy", "windows", "firewall.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	script := string(data)
	_, allow, ok := strings.Cut(script, "$PSBoundParameters.ContainsKey('Rcon')")
	if !ok {
		t.Fatal("firewall.ps1 has no -Rcon branch")
	}
	branch, rest, _ := strings.Cut(allow, "\n}\n")
	if !strings.Contains(branch, "-Profile Any") {
		t.Errorf("the Block rule must cover every profile:\n%s", branch)
	}
	if !strings.Contains(branch, "-Action Block") || strings.Contains(branch, "-Action Allow") {
		t.Errorf("the -Rcon branch must create a Block rule only:\n%s", branch)
	}
	if strings.Contains(rest, "$Rcon") {
		t.Errorf("the Allow rules refer to the RCON port:\n%s", rest)
	}
}

// TestWindowsScriptsHaveNoDriveQualifiedVariables guards a PowerShell parse
// error no Linux CI run sees: inside a double-quoted string, "$Rcon:" reads as
// a drive-qualified variable and the whole script fails to parse. Write
// "${Rcon}:" instead.
func TestWindowsScriptsHaveNoDriveQualifiedVariables(t *testing.T) {
	scripts, err := filepath.Glob(filepath.Join("..", "..", "deploy", "windows", "*.ps1"))
	if err != nil || len(scripts) == 0 {
		t.Fatalf("no scripts found: %v", err)
	}
	bad := regexp.MustCompile(`"[^"\n]*\$[A-Za-z_][A-Za-z0-9_]*:[^"\n]*"`)
	for _, path := range scripts {
		data, err := os.ReadFile(path) //nolint:gosec // G304: a repository file.
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(data), "\n") {
			if m := bad.FindString(line); m != "" && !strings.Contains(m, "$env:") && !strings.Contains(m, "$script:") {
				t.Errorf("%s:%d: %s is a drive-qualified variable in PowerShell; use ${name}:", filepath.Base(path), i+1, m)
			}
		}
	}
}
