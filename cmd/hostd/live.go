package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/configapply"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/rcon"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/reachability"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/web"
)

// liveTTL is how long hostd reuses its answer about live controls. The guard
// reads the firewall, which costs a process start on Windows.
const liveTTL = time.Minute

// rconStore is the part of configapply.Applier that reads and writes RconPort.
type rconStore interface {
	RconPort() (int, error)
	SetRconPort(port int) (bool, error)
}

// liveControls decides whether hostd may send admin commands to the game
// server over loopback RCON, and enables RCON only when it may.
//
// RCON is on only when all of these hold: hostd was started with
// -live-controls, ADMIN_PASSWORD is set, the exposure guard proves the RCON
// port is closed to everything but this machine, extra_cfg.yml has RconPort
// set (which takes a server restart to apply) and a test login succeeds. Until
// then it reports one sentence saying which step is missing, and it never
// connects before the guard has passed.
//
// ADMIN_PASSWORD is read from server_cfg.ini for each check, handed to the
// RCON handshake and dropped. It is never logged, stored, or put in a reason.
type liveControls struct {
	serverCfg string
	port      int // -rcon-port; 0 means HTTP_PORT+1
	store     rconStore
	log       *slog.Logger
	guard     func(ctx context.Context, port int) reachability.RconVerdict
	dial      func(ctx context.Context, port int, password string) (io.Closer, error)
	now       func() time.Time

	mu       sync.Mutex
	at       time.Time
	cached   agent.LiveControls
	warned   map[string]bool
	guardAt  time.Time
	guardFor int
	verdict  reachability.RconVerdict
}

// newLiveControls returns live controls for cfg, or nil when they are off:
// without -live-controls, without server_cfg.ini or without the applier that
// edits extra_cfg.yml. nil changes nothing for an existing install.
func newLiveControls(cfg config, applier *configapply.Applier, log *slog.Logger) *liveControls {
	if !cfg.liveControls || cfg.serverCfg == "" || applier == nil {
		return nil
	}
	guard := cfg.liveGuard
	if guard == nil {
		guard = reachability.NewRconGuard(cfg.Path).Check
	}
	return &liveControls{
		serverCfg: cfg.serverCfg, port: cfg.rconPort, store: applier, log: log,
		guard: guard, dial: rconDial, now: time.Now,
	}
}

// startLive wires live controls into the screen options and starts enabling
// them in the background, which can take a firewall read. It returns nil live
// controls and a no-op stop when they are off. stop waits for the enabling to
// end, which ctx's cancellation cuts short.
func startLive(ctx context.Context, cfg config, applier *configapply.Applier, opts *web.Options, log *slog.Logger) (*liveControls, func()) {
	live := newLiveControls(cfg, applier, log)
	if live == nil {
		return nil, func() {}
	}
	opts.Live = func() agent.LiveControls { return live.Capability(ctx) }
	enabled := make(chan struct{})
	go func() { live.Enable(ctx); close(enabled) }()
	return live, func() { <-enabled }
}

// rconDial logs in to RCON on loopback.
func rconDial(ctx context.Context, port int, password string) (io.Closer, error) {
	c, err := rcon.Dial(ctx, port, password)
	if err != nil {
		return nil, err
	}
	return c, nil
}

// chooseRconPort returns the port RCON will use: flag when set, else
// HTTP_PORT+1. It is never one of the game's own ports.
func chooseRconPort(flag int, ports reachability.Ports) (int, error) {
	port := flag
	if port == 0 {
		port = ports.HTTP + 1
	}
	switch {
	case port < 1 || port > 65535:
		return 0, fmt.Errorf("RCON port %d is not a valid port; pass -rcon-port", port)
	case port == ports.TCP || port == ports.UDP || port == ports.HTTP:
		return 0, fmt.Errorf("RCON port %d is a game port; pass -rcon-port with another port", port)
	}
	return port, nil
}

// off is a live-controls answer for when they are not on.
func off(format string, args ...any) agent.LiveControls {
	return agent.LiveControls{Reason: "Live controls off: " + fmt.Sprintf(format, args...)}
}

// prepared is what the steps before the extra_cfg.yml check settle.
type prepared struct {
	port     int
	password string
}

// prepare runs the steps that need no change on disk: the password, the port
// and the guard. A non-empty reason says why live controls cannot be on.
func (l *liveControls) prepare(ctx context.Context) (prepared, string) {
	ports, err := reachability.LoadServerConfig(l.serverCfg)
	if err != nil {
		return prepared{}, off("server_cfg.ini could not be read").Reason
	}
	password, err := adminPasswordOf(l.serverCfg)
	switch {
	case err != nil:
		return prepared{}, off("server_cfg.ini could not be read").Reason
	case password == "":
		return prepared{}, off("ADMIN_PASSWORD is empty in server_cfg.ini; RCON signs in with it, so set one").Reason
	}
	port, err := chooseRconPort(l.port, ports)
	if err != nil {
		return prepared{}, off("%s", err).Reason
	}
	if v := l.verdictFor(ctx, port); !v.OK {
		return prepared{}, v.Reason
	}
	return prepared{port: port, password: password}, ""
}

// adminPasswordOf reads ADMIN_PASSWORD from the server config.
func adminPasswordOf(path string) (string, error) {
	data, err := os.ReadFile(path) //nolint:gosec // G304: the operator's own server_cfg.ini.
	if err != nil {
		return "", err
	}
	v, _ := servercfg.Parse(data).Get("SERVER", "ADMIN_PASSWORD")
	return v, nil
}

// verdictFor is the guard's answer for port, reused for liveTTL.
func (l *liveControls) verdictFor(ctx context.Context, port int) reachability.RconVerdict {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.guardFor == port && l.now().Sub(l.guardAt) < liveTTL && !l.guardAt.IsZero() {
		return l.verdict
	}
	v := l.guard(ctx, port)
	if ctx.Err() != nil {
		return reachability.RconVerdict{Reason: off("RCON port %d cannot be proven closed: hostd is stopping", port).Reason}
	}
	l.guardAt, l.guardFor, l.verdict = l.now(), port, v
	for _, w := range v.Warnings {
		if !l.warned[w] {
			if l.warned == nil {
				l.warned = map[string]bool{}
			}
			l.warned[w] = true
			l.log.Warn("rcon exposure guard", "warning", w)
		}
	}
	return v
}

// Enable sets RconPort in extra_cfg.yml when the guard passes and the password
// is set, and reports whether it changed the file. A non-empty reason says why
// it did not. The server picks the change up at its next restart.
func (l *liveControls) Enable(ctx context.Context) (changed bool, reason string) {
	p, reason := l.prepare(ctx)
	if reason != "" {
		l.log.Warn("live controls off", "reason", reason)
		return false, reason
	}
	changed, err := l.store.SetRconPort(p.port)
	if err != nil {
		reason = off("%s", extraProblem(err)).Reason
		l.log.Warn("live controls off", "reason", reason)
		return false, reason
	}
	if changed {
		l.reset()
		l.log.Info("RconPort set in extra_cfg.yml; live controls turn on after the next server restart", "port", p.port)
	}
	return changed, ""
}

func (l *liveControls) reset() {
	l.mu.Lock()
	l.at = time.Time{}
	l.mu.Unlock()
}

// extraProblem is err as one plain sentence for the owner.
func extraProblem(err error) string {
	if errors.Is(err, configapply.ErrNoExtra) {
		return "extra_cfg.yml was not found next to server_cfg.ini; start AssettoServer once so it creates it"
	}
	return "extra_cfg.yml could not be edited"
}

// Capability is the live-controls state for the agent frame and the screen.
func (l *liveControls) Capability(ctx context.Context) agent.LiveControls {
	l.mu.Lock()
	if !l.at.IsZero() && l.now().Sub(l.at) < liveTTL {
		c := l.cached
		l.mu.Unlock()
		return c
	}
	l.mu.Unlock()
	c := l.evaluate(ctx)
	if ctx.Err() == nil {
		l.mu.Lock()
		l.at, l.cached = l.now(), c
		l.mu.Unlock()
	}
	return c
}

func (l *liveControls) evaluate(ctx context.Context) agent.LiveControls {
	p, reason := l.prepare(ctx)
	if reason != "" {
		return agent.LiveControls{Reason: reason}
	}
	set, err := l.store.RconPort()
	switch {
	case err != nil:
		return off("%s", extraProblem(err))
	case set != p.port:
		return off("RconPort in extra_cfg.yml is %d, not %d; restart the server after hostd sets it", set, p.port)
	}
	conn, err := l.dial(ctx, p.port, p.password)
	if err != nil {
		// The error text is never shown: only its class, so nothing the
		// handshake handled can reach a log or a frame.
		if errors.Is(err, rcon.ErrAuth) {
			return off("the server rejected the RCON password; restart it so RCON picks up ADMIN_PASSWORD")
		}
		return off("cannot connect to RCON on port %d; restart the server so it picks up RconPort", p.port)
	}
	_ = conn.Close()
	return agent.LiveControls{Available: true, Actions: slices.Clone(rcon.Actions)}
}

// withLive adds the live-controls capability to what src reports. A nil src
// stays nil, and a nil live leaves the frame as an older hostd sends it.
func withLive(ctx context.Context, src func() (agent.Config, bool), live *liveControls) func() (agent.Config, bool) {
	if src == nil {
		return nil
	}
	return func() (agent.Config, bool) {
		cfg, ok := src()
		if !ok || live == nil {
			return cfg, ok
		}
		c := live.Capability(ctx)
		cfg.Live = &c
		cfg = cfg.Bounded()
		return cfg, cfg.Validate() == nil
	}
}
