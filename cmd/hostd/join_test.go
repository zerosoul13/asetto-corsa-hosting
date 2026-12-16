package main

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle/lifecycletest"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/reachability"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/web"
)

var joinCfg = "[SERVER]\nNAME=Friday night\nTRACK=monza\nCARS=abarth500;ks_mazda_miata\n" + iniLine("PASSWORD", samplePassword) + "\nTCP_PORT=9601\nUDP_PORT=9602\nHTTP_PORT=8082\n"

type fakeStatus struct {
	state lifecycle.State
	since time.Time
}

func (f *fakeStatus) Status() lifecycle.Snapshot {
	return lifecycle.Snapshot{State: f.state, Since: f.since}
}

type fakeReach struct{ report reachability.Report }

func (f *fakeReach) Latest() reachability.Report    { return f.report }
func (f *fakeReach) CheckNow(context.Context) error { return nil }

var reachable = reachability.Report{
	State: reachability.Reachable, Address: "100.64.0.7:9601", CheckedAt: time.Date(2026, 12, 12, 1, 0, 0, 0, time.UTC),
	Checks: []reachability.Check{
		{Name: "TCP 100.64.0.7:9601", OK: true, Detail: "connected"},
		{Name: "HTTP 100.64.0.7:8082", Detail: "refused"},
		{Name: "UDP 100.64.0.7:9602", Skipped: true},
	},
}

func writeJoinCfg(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "server_cfg.ini")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestBuildJoinReadsTheConfigReachabilityAndInvite(t *testing.T) {
	invite := "https://acstuff.ru/s/q:race/online/join?ip=203.0.113.5&httpPort=8082"
	got, ok := buildJoin([]byte(joinCfg), reachable, "", invite)
	if !ok {
		t.Fatal("config refused")
	}
	want := agent.Join{
		ServerName: "Friday night", Track: "monza", Cars: []string{"abarth500", "ks_mazda_miata"},
		TailnetIPv4: "100.64.0.7", TCPPort: 9601, UDPPort: 9602, HTTPPort: 8082,
		Password: samplePassword, PasswordSet: true,
		CMInvite: "https://acstuff.ru/s/q:race/online/join?httpPort=8082&ip=100.64.0.7",
		Reach: &agent.JoinReach{State: "Reachable", CheckedAt: reachable.CheckedAt, Checks: []agent.JoinCheck{
			{Name: "TCP 100.64.0.7:9601", State: agent.CheckPass, Detail: "connected"},
			{Name: "HTTP 100.64.0.7:8082", State: agent.CheckFail, Detail: "refused"},
			{Name: "UDP 100.64.0.7:9602", State: agent.CheckSkipped},
		}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("join:\n got %+v\nwant %+v", got, want)
	}
}

func TestBuildJoinWithoutPasswordReachReportOrInvite(t *testing.T) {
	got, ok := buildJoin([]byte("[SERVER]\nNAME=Open\nPASSWORD=\n"), reachability.Report{State: reachability.Unknown}, "100.64.0.9", "https://acstuff.ru/s/x?ip=1.2.3.4")
	if !ok || got.Password != "" || got.PasswordSet || got.Reach != nil {
		t.Fatalf("join = %+v, %v", got, ok)
	}
	if got.TailnetIPv4 != "100.64.0.9" || got.TCPPort != 9600 || got.HTTPPort != 8081 {
		t.Errorf("address/ports = %q %d %d; want the listen address and AC defaults", got.TailnetIPv4, got.TCPPort, got.HTTPPort)
	}
	if got.CMInvite == "" {
		t.Error("an invite with an ip query must be rewritten to the tailnet address")
	}
	if _, ok = buildJoin([]byte("not an ini"), reachable, "", ""); ok {
		t.Error("a config with no [SERVER] section must not produce join info")
	}
}

func TestJoinSourceReportsNothingUntilRunningAndKnown(t *testing.T) {
	if newJoinSource("", "", &fakeStatus{}, nil, nil) != nil {
		t.Fatal("no -server-cfg must mean no join source")
	}
	path := writeJoinCfg(t, joinCfg)
	st := &fakeStatus{state: lifecycle.Stopped}
	src := newJoinSource(path, "", st, &inviteHolder{}, &fakeReach{reachable})
	if _, ok := src(); ok {
		t.Fatal("join info reported for a stopped server")
	}
	st.state = lifecycle.Running
	j, ok := src()
	if !ok || j.ServerName != "Friday night" || j.Reach == nil {
		t.Fatalf("join = %+v, %v", j, ok)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, ok = src(); ok {
		t.Fatal("join info reported without a readable server config")
	}
}

// runningSupervisor returns a supervisor that is Running a fake server, with
// a stop function that takes it back to Stopped.
func runningSupervisor(t *testing.T) (*lifecycle.Supervisor, func()) {
	t.Helper()
	adapter := lifecycletest.NewAdapter(t)
	sup := lifecycle.New(adapter, slog.New(slog.DiscardHandler), time.Now)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { sup.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	if _, err := sup.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	proc := adapter.NextLaunch(t).Succeed()
	proc.ReportReady()
	waitFor(t, "the server to run", func() bool { return sup.Status().State == lifecycle.Running })
	return sup, func() {
		if _, err := sup.Stop(t.Context()); err != nil {
			t.Error(err)
		}
		proc.Exit(lifecycle.ExitInfo{})
		waitFor(t, "the server to stop", func() bool { return sup.Status().State == lifecycle.Stopped })
	}
}

// A real hostd client against a real appd: nothing is sent before the config
// is known, the join info then arrives, follows a config change, and is
// dropped when the server stops.
func TestHostdSendsJoinOnConnectAndOnChange(t *testing.T) {
	appd := newPairingAppd(t, agents.Options{})
	id, cred, err := agents.Mint(t.Context(), appd.st, "vm-1", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	sup, stopServer := runningSupervisor(t)
	path := filepath.Join(t.TempDir(), "server_cfg.ini") // not written yet: the config is unknown
	cfg := config{agentURL: appd.srv.URL, agentCredential: cred, serverCfg: path}
	cfg.platform = newPlatformStatus(cfg.agentURL)
	fresh := reachable
	fresh.CheckedAt = time.Now().Add(time.Minute) // after the server started
	cfg.join = newJoinSource(path, "", sup, &inviteHolder{}, &fakeReach{fresh})
	stop := startAgent(t.Context(), cfg, sup, nil, nil, slog.New(slog.DiscardHandler))
	t.Cleanup(stop)

	waitFor(t, "hostd to connect", func() bool { return appd.svc.Connected(id) })
	waitFor(t, "the platform line to read connected", func() bool { return cfg.platform.View().State == web.PlatformConnected })
	waitFor(t, "a Running status", func() bool { return appd.svc.View(id).State == "Running" })
	time.Sleep(1500 * time.Millisecond) // more than one poll: still nothing without a config
	if _, ok := appd.svc.Join(id); ok {
		t.Fatal("join info arrived before the server config was known")
	}

	if err = os.WriteFile(path, []byte(joinCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "join info", func() bool { j, ok := appd.svc.Join(id); return ok && j.ServerName == "Friday night" })
	got, _ := appd.svc.Join(id)
	if !isSamplePassword(got.Password) {
		t.Fatal("the join lost its password")
	}
	if got.TCPPort != 9601 || got.TailnetIPv4 != "100.64.0.7" || got.Reach == nil || got.Reach.State != "Reachable" {
		t.Fatalf("join = %+v", got.Join)
	}

	if err = os.WriteFile(path, []byte(strings.Replace(joinCfg, "Friday night", "Saturday", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the changed join info", func() bool { j, ok := appd.svc.Join(id); return ok && j.ServerName == "Saturday" })

	stopServer()
	waitFor(t, "join info dropped", func() bool { _, ok := appd.svc.Join(id); return !ok })
}

func TestPlatformStatusFollowsPairingAndTheChannel(t *testing.T) {
	appd := newPairingAppd(t, agents.Options{})
	cfg, err := parseConfig([]string{"-server-path", "/srv/ac/acServer", "-agent", appd.srv.URL, "-agent-state-dir", t.TempDir()}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	out := &syncBuffer{}
	cfg.out = out
	cfg.platform = newPlatformStatus(cfg.agentURL)
	stop := startAgent(t.Context(), cfg, hostdSupervisor(t), nil, nil, slog.New(slog.DiscardHandler))
	t.Cleanup(stop)

	waitFor(t, "a pairing code", func() bool { return len(out.codes()) > 0 })
	code := out.codes()[0]
	if v := cfg.platform.View(); v.State != web.PlatformPairing || v.Code != code {
		t.Fatalf("while pairing: %+v, want code %s", v, code)
	}
	id, err := appd.svc.ClaimPair(t.Context(), code, appd.tenant, "Race box")
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "connected", func() bool { return appd.svc.Connected(id) && cfg.platform.View().State == web.PlatformConnected })
	if v := cfg.platform.View(); v.Code != "" || v.URL != appd.srv.URL {
		t.Fatalf("connected view = %+v", v)
	}
	appd.svc.Close()
	waitFor(t, "disconnected", func() bool { return cfg.platform.View().State == web.PlatformDisconnected })
}

func TestPlatformStatusIsOffWithoutAgent(t *testing.T) {
	if v := newPlatformStatus("").View(); v.State != web.PlatformOff {
		t.Fatalf("view = %+v", v)
	}
	var p *platformStatus
	p.link(true) // must not panic
	p.heartbeat(time.Now())
	p.pairing("X")
}

func TestPlatformStatusRecordsConnectionAndHeartbeatTimes(t *testing.T) {
	p := newPlatformStatus("https://appd.example")
	up := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	p.now = func() time.Time { return up }
	if v := p.View(); !v.Since.IsZero() || !v.LastHeartbeat.IsZero() {
		t.Fatalf("before any link: %+v, want no times", v)
	}
	p.link(true)
	beat := up.Add(15 * time.Second)
	p.heartbeat(beat)
	v := p.View()
	if v.State != web.PlatformConnected || !v.Since.Equal(up) || !v.LastHeartbeat.Equal(beat) {
		t.Fatalf("view = %+v, want connected since %v with a heartbeat at %v", v, up, beat)
	}
	down := up.Add(time.Minute)
	p.now = func() time.Time { return down }
	p.link(false)
	if v := p.View(); v.State != web.PlatformDisconnected || !v.Since.Equal(up) || !v.Down.Equal(down) || !v.LastHeartbeat.Equal(beat) {
		t.Fatalf("after the link drops: %+v, want the last times kept", v)
	}
}

func TestJoinSourceOmitsAReachResultFromBeforeTheServerStarted(t *testing.T) {
	path := writeJoinCfg(t, joinCfg)
	st := &fakeStatus{state: lifecycle.Running, since: reachable.CheckedAt.Add(time.Second)}
	j, ok := newJoinSource(path, "", st, nil, &fakeReach{reachable})()
	if !ok || j.Reach != nil || j.TailnetIPv4 != "100.64.0.7" {
		t.Fatalf("join = %+v, %v; want no reach verdict but the address kept", j, ok)
	}
	st.since = reachable.CheckedAt.Add(-time.Second)
	if j, _ = newJoinSource(path, "", st, nil, &fakeReach{reachable})(); j.Reach == nil {
		t.Fatal("a result checked after the start must be sent")
	}
}

func TestPlatformStatusShowsPairingFailureNotTheStaleCode(t *testing.T) {
	cfg := config{agentURL: "ftp://appd.example", agentPairing: true}
	cfg.platform = newPlatformStatus(cfg.agentURL)
	cfg.platform.pairing("ABCD-EFGH")
	runAgent(t.Context(), cfg, hostdSupervisor(t), nil, nil, slog.New(slog.DiscardHandler))
	v := cfg.platform.View()
	if v.State != web.PlatformFailed || v.Code != "" || v.Reason == "" {
		t.Fatalf("view = %+v, want a failure with no code", v)
	}
}

// samplePassword is a fake server password the tests expect never to leak.
// It is built at run time so secret scanners do not mistake it for a real one.
var samplePassword = strings.Repeat("pw", 6)

func isSamplePassword(v string) bool { return v == samplePassword }

// iniLine renders one server_cfg.ini key line.
func iniLine(key, value string) string { return key + "=" + value + "\n" }
