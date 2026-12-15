package reachability

import (
	"context"
	"errors"
	"os"
	"path/filepath"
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

func TestRconGuardWindows(t *testing.T) {
	tests := []struct {
		name     string
		doc      string
		ok       bool
		contains string
	}{
		{"block on every profile", doc("Private", allBlock, rconBlockAny), true, ""},
		{"block on the tailscale profile only", doc("Private", allBlock, rconBlockPriv), true, ""},
		{"block on another profile only", doc("Public", allBlock, rconBlockPriv), false, "no Windows Firewall block rule"},
		{"block range covers the port", doc("Private", allBlock, rconBlockRange), true, ""},
		{"no block rule, tailscale-in allows", doc("Private", allBlock, tailscaleIn), false, "RCON port 8082 is reachable from the tailnet (no Windows Firewall block rule)"},
		{"block for another port", doc("Private", allBlock, `{"Action":"Block","Profile":"Any","Program":"Any","Protocol":"TCP","LocalPort":"8083","RemoteAddress":"Any"}`), false, "no Windows Firewall block rule"},
		{"udp block does not cover tcp", doc("Private", allBlock, `{"Action":"Block","Profile":"Any","Program":"Any","Protocol":"UDP","LocalPort":"8082","RemoteAddress":"Any"}`), false, "no Windows Firewall block rule"},
		{"block only for the tailnet leaves the LAN open", doc("Private", allBlock, `{"Action":"Block","Profile":"Any","Program":"Any","Protocol":"TCP","LocalPort":"8082","RemoteAddress":"100.64.0.0/10"}`), false, "no Windows Firewall block rule"},
		{"block on another interface", doc("Private", allBlock, `{"Action":"Block","Profile":"Any","Program":"Any","Protocol":"TCP","LocalPort":"8082","RemoteAddress":"Any","Interface":"Ethernet"}`), false, "no Windows Firewall block rule"},
		{"block scoped to one user", doc("Private", allBlock, `{"Action":"Block","Owner":"S-1-5-21-1","Profile":"Any","Program":"Any","Protocol":"TCP","LocalPort":"8082","RemoteAddress":"Any"}`), false, "no Windows Firewall block rule"},
		{"firewall off for the tailscale profile", doc("Private", `{"Name":"Private","Enabled":"False","DefaultInboundAction":"Block","AllowInboundRules":"True"}`, rconBlockAny), false, "Windows Firewall is off"},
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

func TestRconGuardContainerReason(t *testing.T) {
	v := RconGuard{GOOS: "linux", UFW: ufwOut(ufwGood), InContainer: func() bool { return true }}.Check(t.Context(), 8082)
	if !strings.Contains(v.Reason, "cannot prove the RCON port is closed") {
		t.Fatalf("Reason = %q", v.Reason)
	}
}

const ufwGood = `Status: active
Logging: on (low)
Default: deny (incoming), allow (outgoing), disabled (routed)
New profiles: skip

To                         Action      From
--                         ------      ----
22/tcp                     ALLOW IN    Anywhere
9600/udp                   ALLOW IN    Anywhere
9600/tcp                   ALLOW IN    Anywhere
8081/tcp                   ALLOW IN    Anywhere
22/tcp (v6)                ALLOW IN    Anywhere (v6)
OpenSSH                    ALLOW IN    Anywhere
`

func ufwOut(s string) func(context.Context) ([]byte, error) {
	return func(context.Context) ([]byte, error) { return []byte(s), nil }
}

func linuxGuard(out string) RconGuard {
	return RconGuard{GOOS: "linux", UFW: ufwOut(out), InContainer: func() bool { return false }}
}

func TestRconGuardUFW(t *testing.T) {
	withRule := func(rule string) string { return ufwGood + rule + "\n" }
	tests := []struct {
		name, out string
		ok        bool
		contains  string
	}{
		{"active, deny incoming, no rule", ufwGood, true, ""},
		{"reject incoming counts as closed", strings.Replace(ufwGood, "deny (incoming)", "reject (incoming)", 1), true, ""},
		{"inactive", strings.Replace(ufwGood, "Status: active", "Status: inactive", 1), false, "UFW is not active"},
		{"default allow incoming", strings.Replace(ufwGood, "deny (incoming)", "allow (incoming)", 1), false, "default"},
		{"no default line", strings.Replace(ufwGood, "Default: deny (incoming), allow (outgoing), disabled (routed)\n", "", 1), false, "default"},
		{"allow by port", withRule("8082                       ALLOW IN    Anywhere"), false, "allows RCON port 8082"},
		{"allow tcp", withRule("8082/tcp                   ALLOW IN    192.168.1.0/24"), false, "allows RCON port 8082"},
		{"allow v6", withRule("8082/tcp (v6)              ALLOW IN    Anywhere (v6)"), false, "allows RCON port 8082"},
		{"allow range", withRule("8000:8100/tcp             ALLOW IN    Anywhere"), false, "allows RCON port 8082"},
		{"allow list", withRule("8081,8082,8083/tcp        ALLOW IN    Anywhere"), false, "allows RCON port 8082"},
		{"limit counts as allow", withRule("8082/tcp                   LIMIT IN    Anywhere"), false, "allows RCON port 8082"},
		{"allow to an address and port", withRule("10.0.0.5 8082/tcp           ALLOW IN    Anywhere"), false, "allows RCON port 8082"},
		{"allow anywhere", withRule("Anywhere                   ALLOW IN    10.0.0.9"), false, "allows RCON port 8082"},
		{"garbled port is not trusted", withRule("80x2/tcp                   ALLOW IN    Anywhere"), false, "allows RCON port 8082"},
		{"udp only is fine", withRule("8082/udp                   ALLOW IN    Anywhere"), true, ""},
		{"other port is fine", withRule("8083/tcp                   ALLOW IN    Anywhere"), true, ""},
		{"deny rule is fine", withRule("8082/tcp                   DENY IN     Anywhere"), true, ""},
		{"outbound rule is fine", withRule("8082/tcp                   ALLOW OUT   Anywhere"), true, ""},
		{"range elsewhere is fine", withRule("9000:9100/tcp             ALLOW IN    Anywhere"), true, ""},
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
	huge := ufwGood + strings.Repeat("22/tcp                     ALLOW IN    Anywhere\n", maxUFWLines+1)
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
	if g.GOOS != runtime.GOOS || g.Program != gameExe || g.InContainer == nil || g.UFW == nil {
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
	if !strings.Contains(branch, "-Action Block") || strings.Contains(branch, "-Action Allow") {
		t.Errorf("the -Rcon branch must create a Block rule only:\n%s", branch)
	}
	if strings.Contains(rest, "$Rcon") {
		t.Errorf("the Allow rules refer to the RCON port:\n%s", rest)
	}
}
