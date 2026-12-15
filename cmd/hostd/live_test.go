package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/configapply"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/process"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/rcon"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/reachability"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/web"
)

const rconSecret = "s3cr3t-admin-pw"

// liveEnv is a server folder with server_cfg.ini (HTTP_PORT 8082, so RCON
// defaults to 8083), entry_list.ini and extra_cfg.yml.
type liveEnv struct {
	t       *testing.T
	dir     string
	cfg     string
	applier *configapply.Applier
	logs    *bytes.Buffer
	log     *slog.Logger
	guardN  int
	verdict reachability.RconVerdict
	dialN   int
	dialErr error
	dialPw  string
	dialAt  int
	now     time.Time
}

func newLiveEnv(t *testing.T, admin string) *liveEnv {
	t.Helper()
	dir, cfg := configDirWith(t, "", admin)
	extra, err := os.ReadFile(filepath.Join("..", "..", "internal", "extracfg", "testdata", "extra_cfg.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "extra_cfg.yml"), extra, 0o600); err != nil {
		t.Fatal(err)
	}
	logs := &bytes.Buffer{}
	return &liveEnv{
		t: t, dir: dir, cfg: cfg, logs: logs, verdict: reachability.RconVerdict{OK: true},
		applier: configapply.New(t.Context(), hostdSupervisor(t), configapply.Options{Dir: dir, ParseExtra: configapply.ParseExtraFile}),
		log:     slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		now:     time.Unix(1_700_000_000, 0),
	}
}

func (e *liveEnv) controls(flagPort int) *liveControls {
	return &liveControls{
		serverCfg: e.cfg, enabled: true, port: flagPort, store: e.applier, log: e.log,
		guard: func(context.Context, int) reachability.RconVerdict { e.guardN++; return e.verdict },
		dial: func(_ context.Context, port int, password string) (io.Closer, error) {
			e.dialN++
			e.dialAt, e.dialPw = port, password
			if e.dialErr != nil {
				return nil, e.dialErr
			}
			return io.NopCloser(strings.NewReader("")), nil
		},
		now: func() time.Time { return e.now },
	}
}

func TestLiveControlsOnlyWhenEnabledGuardedAndAuthenticated(t *testing.T) {
	e := newLiveEnv(t, rconSecret)
	lc := e.controls(0)
	if changed, reason := lc.Enable(t.Context()); !changed || reason != "" {
		t.Fatalf("Enable = %t, %q", changed, reason)
	}
	if port, _ := e.applier.RconPort(); port != 8083 {
		t.Fatalf("RconPort = %d, want HTTP_PORT+1 = 8083", port)
	}
	got := lc.Capability(t.Context())
	if !got.Available || got.Reason != "" || strings.Join(got.Actions, ",") != strings.Join(rcon.Actions, ",") {
		t.Fatalf("capability = %+v", got)
	}
	if e.dialAt != 8083 || e.dialPw != rconSecret {
		t.Fatalf("dialed %d with the server's password %q", e.dialAt, e.dialPw)
	}
}

func TestLiveControlsStayOffWithAReasonAndNeverConnect(t *testing.T) {
	for _, tc := range []struct {
		name   string
		setup  func(e *liveEnv)
		admin  string
		want   string
		dialed bool
	}{
		{"guard fails", func(e *liveEnv) {
			e.verdict = reachability.RconVerdict{Reason: "Live controls off: RCON port 8083 is reachable from the tailnet (no Windows Firewall block rule)"}
		}, rconSecret, "RCON port 8083 is reachable from the tailnet", false},
		{"empty admin password", func(*liveEnv) {}, "", "ADMIN_PASSWORD is empty", false},
		{"game port", func(*liveEnv) {}, rconSecret, "is a game port", false},
		{"port out of range", func(*liveEnv) {}, rconSecret, "not a valid port", false},
		{"no extra_cfg.yml", func(e *liveEnv) { _ = os.Remove(filepath.Join(e.dir, "extra_cfg.yml")) }, rconSecret, "extra_cfg.yml was not found", false},
		{"not enabled in extra_cfg.yml yet", func(*liveEnv) {}, rconSecret, "restart", false},
		{"server rejects the password", func(e *liveEnv) { e.setRcon(8083); e.dialErr = rcon.ErrAuth }, rconSecret, "rejected the RCON password", true},
		{"server not listening", func(e *liveEnv) { e.setRcon(8083); e.dialErr = errors.New("dial tcp: connection refused") }, rconSecret, "cannot connect", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newLiveEnv(t, tc.admin)
			tc.setup(e)
			flag := 0
			switch tc.name {
			case "game port":
				flag = 9601
			case "port out of range":
				flag = 70000
			}
			got := e.controls(flag).Capability(t.Context())
			if got.Available || len(got.Actions) != 0 || !strings.Contains(got.Reason, tc.want) {
				t.Fatalf("capability = %+v, want unavailable with %q", got, tc.want)
			}
			if (e.dialN > 0) != tc.dialed {
				t.Fatalf("dialed %d times, want dialed=%t", e.dialN, tc.dialed)
			}
			if e.dialN > 0 && e.guardN == 0 {
				t.Fatal("connected without asking the guard")
			}
		})
	}
}

// handSet makes RconPort the owner's own setting: no hostd marker.
func (e *liveEnv) handSet(port int) {
	e.t.Helper()
	e.setRcon(port)
	if err := os.Remove(filepath.Join(e.dir, ".hostd-rcon")); err != nil {
		e.t.Fatal(err)
	}
}

func (e *liveEnv) setRcon(port int) {
	e.t.Helper()
	if _, err := e.applier.SetRconPort(port); err != nil {
		e.t.Fatal(err)
	}
}

func TestLiveControlsGuardFailureWithRconPortSetNeverConnectsAndResetsIt(t *testing.T) {
	e := newLiveEnv(t, rconSecret)
	e.setRcon(8083)
	e.verdict = reachability.RconVerdict{Reason: "Live controls off: RCON port 8083 cannot be proven closed"}
	lc := e.controls(0)
	got := lc.Capability(t.Context())
	if got.Available || e.dialN != 0 || got.Reason != liveClosedNotice {
		t.Fatalf("capability = %+v, dials = %d; want the closed notice", got, e.dialN)
	}
	if port, _ := e.applier.RconPort(); port != 0 {
		t.Fatalf("RconPort = %d, want 0 after the guard failed", port)
	}
	if !strings.Contains(e.logs.String(), `"level":"WARN"`) || !strings.Contains(e.logs.String(), "RconPort reset to 0") {
		t.Fatalf("no warning logged:\n%s", e.logs.String())
	}
	e.now = e.now.Add(liveTTL + time.Second)
	if again := lc.Capability(t.Context()); again.Reason != liveClosedNotice {
		t.Fatalf("the notice did not stay: %+v", again)
	}
	if changed, reason := lc.Enable(t.Context()); changed || reason != e.verdict.Reason {
		t.Fatalf("Enable = %t, %q", changed, reason)
	}
}

func TestRconPortIsResetWhenTheGuardFailsAfterItWasOn(t *testing.T) {
	// Live controls worked; then firewall.ps1 -Remove or ufw disable.
	e := newLiveEnv(t, rconSecret)
	lc := e.controls(0)
	lc.Enable(t.Context())
	e.setRcon(8083)
	if got := lc.Capability(t.Context()); !got.Available {
		t.Fatalf("capability = %+v, want available", got)
	}
	e.verdict = reachability.RconVerdict{Reason: "Live controls off: RCON port 8083 is reachable from the tailnet (no Windows Firewall block rule for every network profile)"}
	e.now = e.now.Add(liveTTL + time.Second)
	if got := lc.Capability(t.Context()); got.Available || got.Reason != liveClosedNotice {
		t.Fatalf("capability = %+v", got)
	}
	if port, _ := e.applier.RconPort(); port != 0 {
		t.Fatalf("RconPort = %d", port)
	}
	// Back to proven: live controls turn on again after hostd sets it and a restart.
	e.verdict = reachability.RconVerdict{OK: true}
	lc.Enable(t.Context())
	e.now = e.now.Add(liveTTL + time.Second)
	if got := lc.Capability(t.Context()); !got.Available || got.Reason != "" {
		t.Fatalf("capability = %+v, want available with no stale notice", got)
	}
}

func TestWithoutTheFlagHostdLeavesAHandSetRconPortAloneAndWarns(t *testing.T) {
	e := newLiveEnv(t, rconSecret)
	e.handSet(8083)
	before := func() []byte { b, _ := os.ReadFile(filepath.Join(e.dir, "extra_cfg.yml")); return b }()
	lc := e.controls(0)
	lc.enabled = false
	want := "RCON is enabled in extra_cfg.yml (port 8083) and hostd is not managing it. AssettoServer's RCON listens on every network interface with the admin password. Set RconPort: 0 or run hostd with -live-controls so it can check the port is blocked."
	for i := 0; i < 3; i++ {
		if changed, reason := lc.Enable(t.Context()); changed || reason != "" {
			t.Fatalf("Enable = %t, %q", changed, reason)
		}
		if err := lc.BeforeStart(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := lc.Capability(t.Context()); got.Available || got.Reason != want {
			t.Fatalf("capability = %+v, want the unmanaged warning", got)
		}
		e.now = e.now.Add(liveTTL + time.Second)
	}
	if after, _ := os.ReadFile(filepath.Join(e.dir, "extra_cfg.yml")); !bytes.Equal(before, after) {
		t.Fatal("hostd changed a RconPort it does not own")
	}
	if e.guardN != 0 || e.dialN != 0 {
		t.Fatalf("guard ran %d times and dial %d without -live-controls", e.guardN, e.dialN)
	}
	if n := strings.Count(e.logs.String(), "not managing it"); n != 1 {
		t.Fatalf("warning logged %d times, want once\n%s", n, e.logs.String())
	}
	cfg, _ := withLive(t.Context(), newConfigSource(e.cfg, e.applier), lc)()
	if cfg.Live == nil || cfg.Live.Reason != want {
		t.Fatalf("frame live = %+v, want the warning", cfg.Live)
	}
	e.handSet(8090) // a change warns again
	lc.Capability(t.Context())
	e.now = e.now.Add(liveTTL + time.Second)
	lc.Capability(t.Context())
	if n := strings.Count(e.logs.String(), "not managing it"); n != 2 {
		t.Fatalf("warning logged %d times after the port changed, want 2", n)
	}
	e.setRcon(0)
	e.now = e.now.Add(liveTTL + time.Second)
	if got := lc.Capability(t.Context()); got.Reason != "" {
		t.Fatalf("capability = %+v after RconPort was turned off", got)
	}
}

func TestWithoutTheFlagAndNothingToCloseHostdSaysNothing(t *testing.T) {
	e := newLiveEnv(t, rconSecret)
	lc := e.controls(0)
	lc.enabled = false
	lc.Enable(t.Context())
	if got := lc.Capability(t.Context()); got.Available || got.Reason != "" {
		t.Fatalf("capability = %+v, want nothing", got)
	}
	if cfg, _ := withLive(t.Context(), newConfigSource(e.cfg, e.applier), lc)(); cfg.Live != nil {
		t.Fatalf("frame live = %+v; an install without -live-controls sends nothing", cfg.Live)
	}
	_ = os.Remove(filepath.Join(e.dir, "extra_cfg.yml"))
	if _, _, err := lc.secure(t.Context(), false); err != nil {
		t.Fatalf("no extra_cfg.yml is nothing to close: %v", err)
	}
}

func TestResetWhileTheServerRunsSaysARestartClosesIt(t *testing.T) {
	e := newLiveEnv(t, rconSecret)
	e.setRcon(8083)
	e.verdict = reachability.RconVerdict{Reason: "Live controls off: RCON port 8083 cannot be proven closed"}
	lc := e.controls(0)
	lc.running = func() bool { return true }
	got := lc.Capability(t.Context())
	if !strings.HasPrefix(got.Reason, liveClosedNotice) || !strings.Contains(got.Reason, "restart it to close it") || !strings.Contains(got.Reason, "8083") {
		t.Fatalf("reason = %q", got.Reason)
	}
	if len(got.Reason) > agent.MaxLiveReasonBytes {
		t.Fatalf("reason is %d bytes, over the %d bound", len(got.Reason), agent.MaxLiveReasonBytes)
	}
}

func TestBeforeStartClosesRconAndRefusesWhenItCannot(t *testing.T) {
	e := newLiveEnv(t, rconSecret)
	e.setRcon(8083)
	e.verdict = reachability.RconVerdict{Reason: "Live controls off: RCON port 8083 cannot be proven closed"}
	lc := e.controls(0)
	lc.running = func() bool { return true }
	if err := lc.BeforeStart(t.Context()); err != nil {
		t.Fatalf("BeforeStart = %v", err)
	}
	if port, _ := e.applier.RconPort(); port != 0 {
		t.Fatalf("RconPort = %d before the launch", port)
	}
	if strings.Contains(lc.noticeOr(""), "running server") {
		t.Fatal("a start must not claim a running server has RCON open")
	}
	if e.guardN != 1 {
		t.Fatalf("guard ran %d times", e.guardN)
	}
	// A cached verdict is not good enough before a start.
	if err := lc.BeforeStart(t.Context()); err != nil || e.guardN != 2 {
		t.Fatalf("BeforeStart = %v, guard runs = %d; want a fresh check each launch", err, e.guardN)
	}

	// RCON open and not closable: unreadable extra_cfg.yml.
	e = newLiveEnv(t, rconSecret)
	e.setRcon(8083)
	e.verdict = reachability.RconVerdict{Reason: "Live controls off: x"}
	lc = e.controls(0)
	lc.store = brokenStore{e.applier}
	if err := lc.BeforeStart(t.Context()); err == nil {
		t.Fatal("the launch went ahead with RCON open and unclosable")
	}
	lc.enabled = false
	if err := lc.BeforeStart(t.Context()); err != nil {
		t.Fatalf("without -live-controls an unreadable extra_cfg.yml must not block the start: %v", err)
	}
}

// brokenStore reads RconPort fine but cannot close it.
type brokenStore struct{ *configapply.Applier }

func (brokenStore) CloseRconPort() (bool, error)         { return false, errors.New("disk full") }
func (brokenStore) CloseRconPortAtLaunch() (bool, error) { return false, errors.New("disk full") }

// busyStore reads fine but an apply holds the files, so every write is busy.
type busyStore struct{ *configapply.Applier }

func (busyStore) SetRconPort(int) (bool, error)        { return false, configapply.ErrBusy }
func (busyStore) CloseRconPort() (bool, error)         { return false, configapply.ErrBusy }
func (busyStore) CloseRconPortAtLaunch() (bool, error) { return false, configapply.ErrBusy }

type unreadableStore struct{ *configapply.Applier }

func (unreadableStore) RconPort() (int, error) { return 0, errors.New("extra_cfg.yml cannot be read") }

func TestCloseFailuresAreReported(t *testing.T) {
	e := newLiveEnv(t, rconSecret)
	e.verdict = reachability.RconVerdict{Reason: "Live controls off: x"}
	lc := e.controls(0)
	lc.store = unreadableStore{e.applier}
	if _, _, err := lc.secure(t.Context(), false); err == nil {
		t.Fatal("an unreadable RconPort was treated as closed")
	}
	if !strings.Contains(e.logs.String(), "cannot be proven closed") {
		t.Fatalf("no error logged:\n%s", e.logs.String())
	}
}

func TestRconAdapterChecksBeforeLaunchingAndRefusesOnFailure(t *testing.T) {
	e := newLiveEnv(t, rconSecret)
	e.setRcon(8083)
	e.verdict = reachability.RconVerdict{Reason: "Live controls off: x"}
	inner := &fakeLaunchAdapter{}
	a := &rconAdapter{Adapter: inner}
	if _, err := a.Launch(t.Context()); err != nil || inner.launches != 1 {
		t.Fatalf("no controller: err %v, launches %d", err, inner.launches)
	}
	lc := e.controls(0)
	a.live.Store(lc)
	if _, err := a.Launch(t.Context()); err != nil || inner.launches != 2 {
		t.Fatalf("Launch = %v, launches %d", err, inner.launches)
	}
	if port, _ := e.applier.RconPort(); port != 0 {
		t.Fatalf("RconPort = %d when the server launched", port)
	}
	e.setRcon(8083)
	lc.store = brokenStore{e.applier}
	if _, err := a.Launch(t.Context()); err == nil || inner.launches != 2 {
		t.Fatalf("Launch = %v, launches %d; the server must not start with RCON open", err, inner.launches)
	}
}

type fakeLaunchAdapter struct{ launches int }

func (f *fakeLaunchAdapter) Launch(context.Context) (lifecycle.Handle, error) {
	f.launches++
	return nil, nil
}

func TestLiveControlsEnableRefusals(t *testing.T) {
	e := newLiveEnv(t, "")
	if changed, reason := e.controls(0).Enable(t.Context()); changed || !strings.Contains(reason, "ADMIN_PASSWORD is empty") {
		t.Fatalf("Enable = %t, %q", changed, reason)
	}
	if port, _ := e.applier.RconPort(); port != 0 {
		t.Fatalf("RconPort = %d: enabled with an empty password", port)
	}
	e = newLiveEnv(t, rconSecret)
	e.setRcon(8083)
	if changed, reason := e.controls(0).Enable(t.Context()); changed || reason != "" {
		t.Fatalf("Enable on an enabled server = %t, %q; want a quiet no-op", changed, reason)
	}
	e = newLiveEnv(t, rconSecret)
	_ = os.Remove(filepath.Join(e.dir, "extra_cfg.yml"))
	if changed, reason := e.controls(0).Enable(t.Context()); changed || !strings.Contains(reason, "extra_cfg.yml was not found") {
		t.Fatalf("Enable = %t, %q", changed, reason)
	}
}

func TestLiveControlsFlagPortReplacesAnotherPort(t *testing.T) {
	e := newLiveEnv(t, rconSecret)
	e.setRcon(9000)
	if changed, _ := e.controls(8090).Enable(t.Context()); !changed {
		t.Fatal("a different RconPort was kept")
	}
	if port, _ := e.applier.RconPort(); port != 8090 {
		t.Fatalf("RconPort = %d, want the -rcon-port value", port)
	}
}

func TestLiveControlsCacheTheVerdict(t *testing.T) {
	e := newLiveEnv(t, rconSecret)
	e.setRcon(8083)
	lc := e.controls(0)
	lc.Capability(t.Context())
	lc.Capability(t.Context())
	if e.guardN != 1 || e.dialN != 1 {
		t.Fatalf("guard ran %d times and dial %d; a second poll must reuse the answer", e.guardN, e.dialN)
	}
	e.now = e.now.Add(liveTTL + time.Second)
	lc.Capability(t.Context())
	if e.guardN != 2 {
		t.Fatalf("guard ran %d times after the TTL, want 2", e.guardN)
	}
	if changed, _ := e.controls(8099).Enable(t.Context()); !changed {
		t.Fatal("Enable did not change the port")
	}
}

func TestLiveControlsWarningsAreLoggedOnce(t *testing.T) {
	e := newLiveEnv(t, rconSecret)
	e.setRcon(8083)
	e.verdict = reachability.RconVerdict{OK: true, Warnings: []string{"an Allow rule exists"}}
	lc := e.controls(0)
	lc.Capability(t.Context())
	e.now = e.now.Add(liveTTL + time.Second)
	lc.Capability(t.Context())
	if n := strings.Count(e.logs.String(), "an Allow rule exists"); n != 1 {
		t.Fatalf("warning logged %d times\n%s", n, e.logs.String())
	}
}

// The admin password is for the RCON handshake only: it must not reach a log,
// an agent frame or the screen, whatever the outcome.
func TestTheAdminPasswordNeverLeavesTheHost(t *testing.T) {
	for _, tc := range []struct {
		name    string
		dialErr error
		guardOK bool
	}{
		{"connected", nil, true},
		{"auth failed", rcon.ErrAuth, true},
		{"error that quotes the password", errors.New("handshake with " + rconSecret + " failed"), true},
		{"guard failed", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newLiveEnv(t, rconSecret)
			e.dialErr = tc.dialErr
			if !tc.guardOK {
				e.verdict = reachability.RconVerdict{Reason: "Live controls off: RCON port 8083 is reachable from the tailnet"}
			}
			lc := e.controls(0)
			lc.Enable(t.Context())
			lc.Capability(t.Context())
			src := withLive(t.Context(), newConfigSource(e.cfg, e.applier), lc)
			cfg, ok := src()
			if !ok || cfg.Live == nil {
				t.Fatalf("config = %+v, %t", cfg, ok)
			}
			var wire bytes.Buffer
			if err := agent.NewCodec(nil, &wire).Write(agent.Frame{Type: agent.TypeConfig, Config: &cfg}); err != nil {
				t.Fatal(err)
			}
			frameJSON, _ := json.Marshal(cfg)
			for what, text := range map[string]string{"logs": e.logs.String(), "frame": wire.String(), "json": string(frameJSON), "capability": lc.Capability(t.Context()).Reason} {
				if strings.Contains(text, rconSecret) {
					t.Errorf("the admin password is in the %s: %s", what, text)
				}
			}
		})
	}
}

func TestWithLiveAddsTheCapabilityAndKeepsTheRest(t *testing.T) {
	e := newLiveEnv(t, rconSecret)
	e.setRcon(8083)
	lc := e.controls(0)
	cfg, ok := withLive(t.Context(), newConfigSource(e.cfg, e.applier), lc)()
	if !ok || cfg.Live == nil || !cfg.Live.Available || cfg.Validate() != nil || cfg.Version == "" {
		t.Fatalf("config = %+v, %t", cfg, ok)
	}
	if withLive(t.Context(), nil, lc) != nil {
		t.Fatal("no config source must stay none")
	}
	src := newConfigSource(e.cfg, e.applier)
	if cfg, _ := withLive(t.Context(), src, nil)(); cfg.Live != nil {
		t.Fatalf("without live controls the frame carries %+v; an older hostd sends nothing", cfg.Live)
	}
	if err := os.Remove(e.cfg); err != nil {
		t.Fatal(err)
	}
	if _, ok := withLive(t.Context(), src, lc)(); ok {
		t.Fatal("an unreadable config was reported")
	}
}

func TestChooseRconPort(t *testing.T) {
	ports := reachability.Ports{TCP: 9600, UDP: 9601, HTTP: 8081}
	for _, tc := range []struct {
		flag, want int
		err        string
	}{
		{0, 8082, ""},
		{8090, 8090, ""},
		{9600, 0, "game port"},
		{9601, 0, "game port"},
		{8081, 0, "game port"},
		{70000, 0, "not a valid port"},
		{-1, 0, "not a valid port"},
	} {
		got, err := chooseRconPort(tc.flag, ports)
		if tc.err == "" && (err != nil || got != tc.want) {
			t.Errorf("chooseRconPort(%d) = %d, %v; want %d", tc.flag, got, err, tc.want)
		}
		if tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
			t.Errorf("chooseRconPort(%d) err = %v, want %q", tc.flag, err, tc.err)
		}
	}
	if _, err := chooseRconPort(0, reachability.Ports{TCP: 9600, UDP: 9600, HTTP: 65535}); err == nil {
		t.Error("HTTP_PORT+1 past 65535 was accepted")
	}
	if _, err := chooseRconPort(0, reachability.Ports{TCP: 8082, UDP: 9600, HTTP: 8081}); err == nil || !strings.Contains(err.Error(), "-rcon-port") {
		t.Errorf("default port that is a game port: %v", err)
	}
}

func TestNewLiveControlsIsOffUnlessAsked(t *testing.T) {
	e := newLiveEnv(t, rconSecret)
	if lc := newLiveControls(config{serverCfg: e.cfg}, e.applier, e.log); lc == nil || lc.enabled {
		t.Fatalf("without -live-controls: %+v; want a controller that only keeps RCON closed", lc)
	}
	if newLiveControls(config{liveControls: true}, e.applier, e.log) != nil {
		t.Fatal("live controls are on without a server_cfg.ini")
	}
	if newLiveControls(config{liveControls: true, serverCfg: e.cfg}, nil, e.log) != nil {
		t.Fatal("live controls are on without an applier")
	}
	lc := newLiveControls(config{liveControls: true, serverCfg: e.cfg, rconPort: 8090, Config: process.Config{Path: filepath.Join(e.dir, "AssettoServer.exe")}}, e.applier, e.log)
	if lc == nil || !lc.enabled || lc.port != 8090 || lc.guard == nil || lc.dial == nil || lc.store == nil {
		t.Fatalf("live controls = %+v", lc)
	}
}

func TestParseConfigLiveControlsFlags(t *testing.T) {
	c, err := parseConfig([]string{"-server-path", "/srv/ac/acServer"}, io.Discard)
	if err != nil || c.liveControls || c.rconPort != 0 {
		t.Fatalf("defaults: %+v, %v; live controls must be off", c, err)
	}
	c, err = parseConfig([]string{"-server-path", "/srv/ac/acServer", "-live-controls", "-rcon-port", "8090"}, io.Discard)
	if err != nil || !c.liveControls || c.rconPort != 8090 {
		t.Fatalf("flags: %+v, %v", c, err)
	}
	for _, args := range [][]string{
		{"-rcon-port", "8090"},
		{"-live-controls", "-rcon-port", "0"},
		{"-live-controls", "-rcon-port", "70000"},
		{"-live-controls", "-rcon-port", "-3"},
	} {
		if _, err := parseConfig(append([]string{"-server-path", "/srv/ac/acServer"}, args...), io.Discard); err == nil {
			t.Errorf("%v was accepted", args)
		}
	}
}

// fakeRcon is a Source RCON server on loopback that accepts password.
func fakeRcon(t *testing.T, password string) int {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	t.Cleanup(func() { _ = ln.Close(); wg.Wait() })
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			var hdr [12]byte
			if _, err := io.ReadFull(conn, hdr[:4]); err == nil {
				size := binary.LittleEndian.Uint32(hdr[:4])
				body := make([]byte, size)
				if _, err = io.ReadFull(conn, body); err == nil {
					id := int32(binary.LittleEndian.Uint32(body[:4]))
					if string(body[8:len(body)-2]) != password {
						id = -1
					}
					reply := make([]byte, 14)
					binary.LittleEndian.PutUint32(reply[0:], 10)
					binary.LittleEndian.PutUint32(reply[4:], uint32(id))
					binary.LittleEndian.PutUint32(reply[8:], 2)
					_, _ = conn.Write(reply)
				}
			}
			_ = conn.Close()
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

func TestRconDialAuthenticatesAgainstAFakeServer(t *testing.T) {
	port := fakeRcon(t, rconSecret)
	c, err := rconDial(t.Context(), port, rconSecret)
	if err != nil {
		t.Fatalf("rconDial = %v", err)
	}
	_ = c.Close()
	if _, err := rconDial(t.Context(), port, "wrong"); !errors.Is(err, rcon.ErrAuth) {
		t.Fatalf("rconDial with a wrong password = %v, want ErrAuth", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	ln, _ := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	free := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	if _, err := rconDial(ctx, free, rconSecret); err == nil {
		t.Fatal("a closed port authenticated")
	}
}

// The RCON port is a host-internal fact. It must not appear in the join frame,
// the join link or the reachability checks, whatever the firewall says of it.
func TestTheRconPortIsNotInTheJoinFrameOrReachabilityChecks(t *testing.T) {
	e := newLiveEnv(t, rconSecret)
	e.setRcon(8083)
	cfgData, err := os.ReadFile(e.cfg)
	if err != nil {
		t.Fatal(err)
	}
	ports, err := reachability.ParseServerConfig(bytes.NewReader(cfgData))
	if err != nil {
		t.Fatal(err)
	}
	snap, err := reachability.ParseFirewall([]byte(`{"Profiles":[{"Name":"Private","Enabled":"True","DefaultInboundAction":"Block","AllowInboundRules":"True"}],"TailscaleCategory":"Private","Rules":[` +
		`{"Action":"Block","Profile":"Any","Program":"Any","Protocol":"TCP","LocalPort":"8083","RemoteAddress":"Any"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	checks := reachability.EvaluateFirewall(snap, ports, "AssettoServer.exe")
	join, ok := buildJoin(cfgData, reachability.Report{State: reachability.Reachable, Checks: checks}, "100.64.0.7", "")
	if !ok {
		t.Fatal("join refused")
	}
	frame, err := json.Marshal(join)
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{string(frame), join.CMInvite} {
		if strings.Contains(text, "8083") {
			t.Fatalf("the RCON port is in %s", text)
		}
	}
	if len(checks) != 3 {
		t.Fatalf("checks = %+v, want the game's three ports only", checks)
	}
}

func TestStartLiveWiresTheScreenAndKeepsRconOffWhenTheGuardFails(t *testing.T) {
	e := newLiveEnv(t, rconSecret)
	sup := hostdSupervisor(t)
	launch := &rconAdapter{Adapter: &fakeLaunchAdapter{}}
	var opts web.Options
	live, stop := startLive(t.Context(), config{liveControls: true}, nil, sup, launch, &opts, e.log)
	stop()
	if live != nil || opts.Live != nil {
		t.Fatal("wired without an applier")
	}
	cfg := config{liveControls: true, serverCfg: e.cfg, Config: process.Config{Path: filepath.Join(e.dir, "AssettoServer.exe")}}
	cfg.liveGuard = func(context.Context, int) reachability.RconVerdict {
		return reachability.RconVerdict{Reason: "Live controls off: RCON port 8083 cannot be proven closed"}
	}
	e.setRcon(8083)
	live, stop = startLive(t.Context(), cfg, e.applier, sup, launch, &opts, e.log)
	stop() // the background step has finished
	if live == nil || opts.Live == nil || launch.live.Load() != live || live.running == nil {
		t.Fatal("live controls were not wired")
	}
	if live.running() {
		t.Fatal("a stopped supervisor reads as running")
	}
	if got := opts.Live(); got.Available || got.Reason != liveClosedNotice {
		t.Fatalf("screen state = %+v, want the closed notice", got)
	}
	if port, _ := e.applier.RconPort(); port != 0 {
		t.Fatalf("RconPort = %d: RCON stayed on without proof the port is closed", port)
	}
	if real := newLiveControls(config{liveControls: true, serverCfg: e.cfg}, e.applier, e.log); real.guard == nil {
		t.Fatal("no default guard")
	}
}

func TestLaunchIsRefusedWhenAStaleRconPortCannotBeReplaced(t *testing.T) {
	// The file holds an old port, the guard proved a different one, and an
	// apply holds the files, so the write is busy.
	e := newLiveEnv(t, rconSecret)
	e.setRcon(9000)
	lc := e.controls(0) // proves 8083
	lc.store = busyStore{e.applier}
	err := lc.BeforeStart(t.Context())
	if err == nil || !strings.Contains(err.Error(), "refusing to start") || !strings.Contains(err.Error(), "9000") || !strings.Contains(err.Error(), "8083") {
		t.Fatalf("BeforeStart = %v, want a refusal naming both ports", err)
	}
	if !strings.Contains(e.logs.String(), "refusing to start") {
		t.Fatalf("no reason logged:\n%s", e.logs.String())
	}
	if strings.Contains(err.Error(), rconSecret) || strings.Contains(e.logs.String(), rconSecret) {
		t.Fatal("the password leaked")
	}
	// Not a launch: nothing at stake, no error; the next evaluation retries.
	if _, reason, err := lc.secure(t.Context(), false); err != nil || reason == "" {
		t.Fatalf("secure outside a launch = %q, %v", reason, err)
	}
	// Safe states: no port, the proven port, no extra_cfg.yml.
	for name, port := range map[string]int{"off": 0, "the proven port": 8083} {
		e2 := newLiveEnv(t, rconSecret)
		if port != 0 {
			e2.setRcon(port)
		}
		lc := e2.controls(0)
		lc.store = busyStore{e2.applier}
		if err := lc.BeforeStart(t.Context()); err != nil {
			t.Errorf("%s: BeforeStart = %v, want the launch to go ahead", name, err)
		}
	}
	e3 := newLiveEnv(t, rconSecret)
	_ = os.Remove(filepath.Join(e3.dir, "extra_cfg.yml"))
	lc3 := e3.controls(0)
	lc3.store = busyStore{e3.applier}
	if err := lc3.BeforeStart(t.Context()); err != nil {
		t.Errorf("no extra_cfg.yml: %v", err)
	}
	lc3.store = unreadableStore{e3.applier}
	if err := lc3.BeforeStart(t.Context()); err == nil {
		t.Error("an unreadable RconPort let the launch through")
	}
}

func TestWithoutTheFlagHostdResetsOnlyThePortItWroteItself(t *testing.T) {
	for _, tc := range []struct {
		name   string
		setup  func(e *liveEnv)
		reset  bool
		launch bool
	}{
		{"marker matches", func(e *liveEnv) { e.setRcon(8083) }, true, false},
		{"marker matches, at a launch", func(e *liveEnv) { e.setRcon(8083) }, true, true},
		{"no marker", func(e *liveEnv) { e.handSet(8083) }, false, false},
		{"marker names another port", func(e *liveEnv) {
			e.setRcon(8083)
			if err := os.WriteFile(filepath.Join(e.dir, ".hostd-rcon"), []byte("9999\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newLiveEnv(t, rconSecret)
			tc.setup(e)
			lc := e.controls(0)
			lc.enabled = false
			if tc.launch {
				if err := lc.BeforeStart(t.Context()); err != nil {
					t.Fatal(err)
				}
			} else {
				lc.Enable(t.Context())
			}
			port, _ := e.applier.RconPort()
			_, markerErr := os.Stat(filepath.Join(e.dir, ".hostd-rcon"))
			got := lc.Capability(t.Context())
			if tc.reset {
				if port != 0 || !errors.Is(markerErr, os.ErrNotExist) || got.Reason != liveOffNotice || !strings.Contains(e.logs.String(), "resetting RconPort") {
					t.Fatalf("port %d, marker err %v, reason %q, logs:\n%s", port, markerErr, got.Reason, e.logs.String())
				}
				return
			}
			if port != 8083 || !strings.Contains(got.Reason, "hostd is not managing it") || !strings.Contains(e.logs.String(), "not managing it") {
				t.Fatalf("port %d, reason %q: a hand-set port must be left and warned about", port, got.Reason)
			}
			if errors.Is(markerErr, os.ErrNotExist) && tc.name != "no marker" {
				t.Fatal("hostd removed a marker it did not match")
			}
		})
	}
}

func TestResetFailureWithoutTheFlagDoesNotBlockTheStart(t *testing.T) {
	e := newLiveEnv(t, rconSecret)
	e.setRcon(8083)
	lc := e.controls(0)
	lc.enabled = false
	lc.store = brokenStore{e.applier}
	if err := lc.BeforeStart(t.Context()); err != nil {
		t.Fatalf("BeforeStart = %v; without -live-controls the start must go ahead", err)
	}
	if got := lc.Capability(t.Context()); !strings.Contains(got.Reason, "not managing it") {
		t.Fatalf("capability = %+v, want the warning when the reset failed", got)
	}
}

func TestEvaluateRetriesAWriteThatWasBusy(t *testing.T) {
	e := newLiveEnv(t, rconSecret)
	lc := e.controls(0)
	if got := lc.Capability(t.Context()); got.Available || !strings.Contains(got.Reason, "not 8083") {
		t.Fatalf("capability = %+v", got)
	}
	if port, _ := e.applier.RconPort(); port != 8083 {
		t.Fatalf("RconPort = %d: evaluate did not retry the write", port)
	}
}
