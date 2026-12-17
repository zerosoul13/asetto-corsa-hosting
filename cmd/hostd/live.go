package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/configapply"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/players"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/rcon"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/reachability"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/web"
)

// liveTTL is how long hostd reuses its answer about live controls. The guard
// reads the firewall, which costs a process start on Windows.
const liveTTL = time.Minute

// liveRetryTTL is how long hostd reuses an answer that live controls are off
// while the game server runs: RCON opens a few seconds after the server
// starts, and the portal should not wait a minute to offer the controls.
const liveRetryTTL = 5 * time.Second

// playersCheckTimeout bounds the read of the player list before a kick or ban.
const playersCheckTimeout = 3 * time.Second

// rconStore is the part of configapply.Applier that reads and writes RconPort.
type rconStore interface {
	RconPort() (int, error)
	SetRconPort(port int) (bool, error)
	CloseRconPort() (bool, error)
	CloseRconPortAtLaunch() (bool, error)
	RconOwned() int
}

// liveClosedNotice is shown, logged and sent when hostd found RCON switched on
// in extra_cfg.yml without proof that its port is closed, and turned it off.
const liveClosedNotice = "Live controls turned off: RCON was enabled but the port is not proven closed; RconPort reset to 0, takes effect on the next restart."

// liveRunningNotice is added when the server was already running: it may have
// loaded the open RconPort, and only a restart closes it. hostd never restarts
// the server on its own.
// unmanagedNotice is shown when RCON is on in extra_cfg.yml and hostd was not
// asked to manage it (-live-controls): the setting is the owner's, so hostd
// leaves it and says so.
const unmanagedNotice = "RCON is enabled in extra_cfg.yml (port %d) and hostd is not managing it. AssettoServer's RCON listens on every network interface with the admin password. Set RconPort: 0 or run hostd with -live-controls so it can check the port is blocked."

// liveOffNotice is shown when hostd closed a RconPort it had opened earlier and
// was started without -live-controls.
const liveOffNotice = "hostd was started without -live-controls, so it reset the RconPort it had set to 0; takes effect on the next restart."

const liveRunningNotice = " The running server may still have RCON open on port %d: restart it to close it."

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
	enabled   bool        // -live-controls; without it hostd owns nothing and only warns about RconPort
	port      int         // -rcon-port; 0 means HTTP_PORT+1
	running   func() bool // whether the game server is starting or running; nil reads as no
	store     rconStore
	log       *slog.Logger
	guard     func(ctx context.Context, port int) reachability.RconVerdict
	dial      func(ctx context.Context, port int, password string) (io.Closer, error)
	// run sends one command over RCON and returns the reply; nil means rconRun.
	run func(ctx context.Context, port int, password string, cmd rcon.Command) (string, error)
	// players reads the connected drivers from the server now, for the check
	// before a kick or ban; nil refuses both.
	players func(ctx context.Context) ([]players.Entry, error)
	now     func() time.Time

	mu       sync.Mutex
	at       time.Time
	cached   agent.LiveControls
	notice   string // set once hostd closed RCON; cleared when live controls come on
	warnedAt int    // the unmanaged RconPort already warned about
	warned   map[string]bool
	guardAt  time.Time
	guardFor int
	verdict  reachability.RconVerdict
}

// newLiveControls returns the RCON controller for cfg, or nil without
// server_cfg.ini or the applier that edits extra_cfg.yml. Without
// -live-controls it still exists, to keep RCON closed: it never connects and
// never turns RCON on, and it shows nothing unless it had to close RCON.
func newLiveControls(cfg config, applier *configapply.Applier, log *slog.Logger) *liveControls {
	if cfg.serverCfg == "" || applier == nil {
		return nil
	}
	guard := cfg.liveGuard
	if guard == nil {
		guard = reachability.NewRconGuard(cfg.Path).Check
	}
	return &liveControls{
		serverCfg: cfg.serverCfg, enabled: cfg.liveControls, port: cfg.rconPort, store: applier, log: log,
		guard: guard, dial: rconDial, now: time.Now,
	}
}

// startLive wires the RCON controller into the screen options, hooks it into
// every server launch and starts securing RCON in the background, which can
// take a firewall read. It also evaluates live controls again each time the
// server enters Running, so the portal offers them as soon as RCON answers.
// It returns nil and a no-op stop when there is no controller. stop ends the
// re-checks and waits for the background step, which ctx's cancellation cuts
// short.
func startLive(ctx context.Context, cfg config, applier *configapply.Applier, sup interface{ Status() lifecycle.Snapshot }, launch *rconAdapter, opts *web.Options, log *slog.Logger) (*liveControls, func()) {
	live := newLiveControls(cfg, applier, log)
	if live == nil {
		return nil, func() {}
	}
	live.running = func() bool {
		s := sup.Status().State
		return s == lifecycle.Running || s == lifecycle.Starting
	}
	live.players = func(ctx context.Context) ([]players.Entry, error) {
		port, ok := runningHTTPPort(cfg.serverCfg, sup)
		if !ok {
			return nil, errors.New("the server is not running")
		}
		return players.FetchEntryList(ctx, players.NewClient(playersCheckTimeout), players.EntryListURL(port))
	}
	launch.live.Store(live)
	opts.Live = func() agent.LiveControls { return live.Capability(ctx) }
	recheck, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Go(func() { live.Enable(ctx) })
	wg.Go(func() { recheckOnRun(recheck, sup.Status, live.Refresh, runPoll) })
	return live, func() { cancel(); wg.Wait() }
}

// rconAdapter secures RCON before every launch of the game server, because
// AssettoServer reads RconPort only at startup.
type rconAdapter struct {
	lifecycle.Adapter
	live atomic.Pointer[liveControls]
}

func (a *rconAdapter) Launch(ctx context.Context) (lifecycle.Handle, error) {
	if l := a.live.Load(); l != nil {
		if err := l.BeforeStart(ctx); err != nil {
			return nil, err
		}
	}
	return a.Adapter.Launch(ctx)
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
func (l *liveControls) prepare(ctx context.Context, fresh bool) (prepared, string) {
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
	if v := l.verdictFor(ctx, port, fresh); !v.OK {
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
func (l *liveControls) verdictFor(ctx context.Context, port int, fresh bool) reachability.RconVerdict {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !fresh && l.guardFor == port && l.now().Sub(l.guardAt) < liveTTL && !l.guardAt.IsZero() {
		return l.verdict
	}
	v := l.guard(ctx, port)
	if ctx.Err() != nil {
		return reachability.RconVerdict{Reason: off("RCON port %d cannot be proven closed: hostd is stopping", port).Reason}
	}
	l.guardAt, l.guardFor, l.verdict = l.now(), port, v
	l.warnOnce(v.Warnings)
	return v
}

// warnOnce logs each guard warning the first time only. The caller holds mu.
func (l *liveControls) warnOnce(warnings []string) {
	for _, w := range warnings {
		if l.warned[w] {
			continue
		}
		if l.warned == nil {
			l.warned = map[string]bool{}
		}
		l.warned[w] = true
		l.log.Warn("rcon exposure guard", "warning", w)
	}
}

// Enable makes extra_cfg.yml match what is proven. When live controls are on
// and the guard passes it sets RconPort (taking effect at the next restart);
// when anything is unproven it sets RconPort to 0 if it was not. With live
// controls off it changes nothing and only warns about a RconPort the owner
// set. It reports whether it turned RCON on, and the reason when it is
// not on.
func (l *liveControls) Enable(ctx context.Context) (changed bool, reason string) {
	changed, reason, _ = l.secure(ctx, false)
	return changed, reason
}

// BeforeStart runs before the game server launches. With live controls on it
// rechecks the guard and returns an error, which stops the launch, when RCON
// could not be proven closed or turned off. With them off it only warns.
func (l *liveControls) BeforeStart(ctx context.Context) error {
	_, _, err := l.secure(ctx, true)
	return err
}

// secure is the one decision about RconPort. err is set only when RCON may be
// open and hostd could not close it.
func (l *liveControls) secure(ctx context.Context, starting bool) (changed bool, reason string, err error) {
	if !l.enabled {
		l.unmanaged(starting)
		return false, "", nil
	}
	p, reason := l.prepare(ctx, true)
	if reason != "" {
		l.log.Warn("live controls off", "reason", reason)
		return false, reason, l.closeRcon(reason, liveClosedNotice, starting)
	}
	changed, err = l.store.SetRconPort(p.port)
	if err != nil {
		reason = off("%s", extraProblem(err)).Reason
		l.log.Warn("live controls off", "reason", reason, "error", err)
		return false, reason, l.safeToStart(starting, p.port, err)
	}
	if changed {
		l.reset()
		l.log.Info("RconPort set in extra_cfg.yml; live controls turn on after the next server restart", "port", p.port)
	}
	return changed, "", nil
}

// safeToStart is the last check before a launch when hostd could not write the
// port the guard just proved closed (an apply holds the files): the server may
// start only if extra_cfg.yml holds no RCON port, or that very port. Outside a
// launch nothing is at stake, and the next evaluation tries again.
func (l *liveControls) safeToStart(starting bool, proven int, cause error) error {
	if !starting {
		return nil
	}
	cur, err := l.store.RconPort()
	switch {
	case errors.Is(err, configapply.ErrNoExtra):
		return nil
	case err != nil:
		l.log.Error("refusing to start: RconPort cannot be read", "error", err)
		return fmt.Errorf("refusing to start: RconPort in extra_cfg.yml cannot be read: %w", err)
	case cur == 0 || cur == proven:
		return nil
	}
	err = fmt.Errorf("refusing to start: RconPort in extra_cfg.yml is %d, not the port %d proven closed, and hostd could not update it: %w", cur, proven, cause)
	l.log.Error("refusing to start", "rcon_port", cur, "proven_port", proven, "error", cause)
	return err
}

// unmanaged handles RconPort when live controls are off. A port that matches
// the marker hostd left when it wrote it is hostd's own earlier work, so it is
// reset to 0. Any other is the owner's: it is never written, only warned about
// once per change of the port and returned as the text to show. It returns ""
// when RCON is off, there is no extra_cfg.yml to read, or hostd closed it.
func (l *liveControls) unmanaged(starting bool) string {
	port, err := l.store.RconPort()
	if err == nil && port != 0 && l.store.RconOwned() == port {
		l.log.Warn("live controls are off but hostd had enabled RCON; resetting RconPort", "port", port)
		if l.closeRcon("hostd was started without -live-controls", liveOffNotice, starting) == nil {
			return l.noticeOr("")
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if err != nil || port == 0 {
		l.warnedAt = 0
		return l.notice // what hostd closed, if it did; else nothing
	}
	if l.warnedAt != port {
		l.warnedAt = port
		l.log.Warn("RCON is enabled in extra_cfg.yml but hostd is not managing it", "port", port)
	}
	return fmt.Sprintf(unmanagedNotice, port)
}

// closeRcon sets RconPort to 0 when it is not, and remembers to say so. No
// extra_cfg.yml means no RCON to close. An error means RCON may be open.
func (l *liveControls) closeRcon(why, base string, starting bool) error {
	was, err := l.store.RconPort()
	switch {
	case errors.Is(err, configapply.ErrNoExtra):
		return nil
	case err != nil:
		l.log.Error("cannot read RconPort, so RCON cannot be proven closed", "error", err)
		return err
	case was == 0:
		return nil
	}
	if err := l.resetPort(starting); err != nil {
		l.log.Error("cannot reset RconPort to 0; RCON may open at the next restart", "error", err, "port", was)
		return err
	}
	notice := base
	if !starting && l.running != nil && l.running() {
		notice += fmt.Sprintf(liveRunningNotice, was)
	}
	l.mu.Lock()
	l.notice, l.at = notice, time.Time{}
	l.mu.Unlock()
	l.log.Warn("live controls turned off: RconPort reset to 0", "reason", why, "port", was)
	return nil
}

// resetPort writes RconPort 0. At a launch it may go through an apply's lock;
// anywhere else a busy apply makes it fail and the caller tries again later.
func (l *liveControls) resetPort(starting bool) error {
	closeFn := l.store.CloseRconPort
	if starting {
		closeFn = l.store.CloseRconPortAtLaunch
	}
	_, err := closeFn()
	return err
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
	ttl := liveTTL
	if !l.cached.Available && l.enabled && l.running != nil && l.running() {
		ttl = liveRetryTTL
	}
	if !l.at.IsZero() && l.now().Sub(l.at) < ttl {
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

// Refresh drops the cached answer and evaluates live controls again. hostd
// calls it each time the game server enters Running, so the portal learns
// within a status poll that RCON came up with the new run.
func (l *liveControls) Refresh(ctx context.Context) error {
	l.reset()
	l.Capability(ctx)
	return ctx.Err()
}

func (l *liveControls) evaluate(ctx context.Context) agent.LiveControls {
	if !l.enabled {
		return agent.LiveControls{Reason: l.unmanaged(false)}
	}
	p, reason := l.prepare(ctx, false)
	if reason != "" {
		_ = l.closeRcon(reason, liveClosedNotice, false)
		return agent.LiveControls{Reason: l.noticeOr(reason)}
	}
	set, err := l.store.RconPort()
	switch {
	case err != nil:
		return off("%s", extraProblem(err))
	case set != p.port:
		// An apply may have held the files when hostd tried; try again now.
		if _, setErr := l.store.SetRconPort(p.port); setErr != nil {
			l.log.Debug("RconPort not set yet", "error", setErr)
		}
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
	l.mu.Lock()
	l.notice = ""
	l.mu.Unlock()
	weathers, _ := weathersOf(l.serverCfg)
	return agent.LiveControls{Available: true, Actions: slices.Clone(rcon.Actions), Weathers: weathers, Commands: slices.Clone(agent.LiveCommands)}
}

// weathersOf lists the weathers of server_cfg.ini the way AssettoServer
// 0.0.54 loads them (IniDataExtensions.Deserialize): [WEATHER_0],
// [WEATHER_1] and so on, names matched exactly, stopping at the first id with
// no section. A section after a gap is never loaded, so it is not listed, and
// setweather <id> picks the id-th entry of this list. Each comes with its
// GRAPHICS value, the name AssettoServer and Content Manager show.
func weathersOf(path string) ([]agent.LiveWeather, error) {
	data, err := os.ReadFile(path) //nolint:gosec // G304: the operator's own server_cfg.ini.
	if err != nil {
		return nil, err
	}
	sections := map[string]bool{}
	for line := range strings.Lines(strings.TrimPrefix(string(data), "\ufeff")) {
		line = strings.TrimSpace(line)
		if len(line) > 2 && line[0] == '[' && line[len(line)-1] == ']' {
			sections[strings.TrimSpace(line[1:len(line)-1])] = true
		}
	}
	doc := servercfg.Parse(data)
	var out []agent.LiveWeather
	for id := 0; id <= agent.MaxLiveWeatherID; id++ {
		section := "WEATHER_" + strconv.Itoa(id)
		if !sections[section] {
			break
		}
		name, _ := doc.Get(section, "GRAPHICS")
		if name == "" {
			name = strings.ToLower(section)
		}
		out = append(out, agent.LiveWeather{ID: id, Name: name})
	}
	return out, nil
}

// errLiveOff is the error of a live command that arrives while live controls
// are off: the reason says which step is missing.
type errLiveOff string

func (e errLiveOff) Error() string { return string(e) }

// Run sends one live command from the portal to the game server over loopback
// RCON and returns the server's reply. It runs only while live controls are
// on, checks the command again, and refuses a weather id that has no
// [WEATHER_n] section. ADMIN_PASSWORD is read for this one login and dropped;
// an error never carries it, nor any text the handshake handled.
func (l *liveControls) Run(ctx context.Context, c agent.LiveCommand) (string, error) {
	if !l.enabled {
		return "", errLiveOff("live controls are off: hostd was started without -live-controls")
	}
	cmd, err := c.RCON()
	if err != nil {
		return "", err
	}
	if c.Command == agent.LiveSetWeather {
		if werr := l.checkWeather(*c.Weather); werr != nil {
			return "", werr
		}
	}
	if capab := l.Capability(ctx); !capab.Available {
		return "", errLiveOff(capab.Reason)
	}
	p, reason := l.prepare(ctx, false)
	if reason != "" {
		return "", errLiveOff(reason)
	}
	if c.Command == agent.LiveKick || c.Command == agent.LiveBan {
		if perr := l.checkPlayer(ctx, c); perr != nil {
			l.log.Info("live command not sent: the player check failed", "command", cmd.Name())
			return "", perr
		}
	}
	run := l.run
	if run == nil {
		run = rconRun
	}
	reply, err := run(ctx, p.port, p.password, cmd)
	if err != nil {
		l.log.Warn("live command failed", "command", cmd.Name(), "error_class", rconErrorClass(err))
		return "", errors.New(rconProblem(err))
	}
	l.log.Info("live command sent", "command", cmd.Name())
	return strings.TrimSpace(reply), nil
}

// errPlayerChanged is the error of a kick or ban whose slot no longer holds
// the player the person confirmed: they left, or someone else took the car.
var errPlayerChanged = errors.New("nothing was sent: that car slot no longer holds the player you confirmed; the player list changed")

// checkPlayer reads the drivers from the server right before a kick or ban
// and refuses unless c's slot still holds a player whose name, cleaned the
// way the roster shows it, is the one confirmed. AssettoServer 0.0.54's whois
// reply has no name, only the IP and Steam profile, so the list is the check.
func (l *liveControls) checkPlayer(ctx context.Context, c agent.LiveCommand) error {
	if l.players == nil {
		return errLiveOff("the player list cannot be read, so hostd cannot check who is in that car slot")
	}
	entries, err := l.players(ctx)
	if err != nil {
		return errLiveOff("the player list cannot be read, so hostd cannot check who is in that car slot")
	}
	for _, e := range entries {
		if e.Slot == *c.Slot {
			if agent.CleanPlayerText(e.Name, agent.MaxPlayerNameRunes) == c.Name {
				return nil
			}
			break
		}
	}
	return errPlayerChanged
}

// checkWeather refuses a weather id with no [WEATHER_n] section.
func (l *liveControls) checkWeather(id int) error {
	weathers, err := weathersOf(l.serverCfg)
	if err != nil {
		return errLiveOff("server_cfg.ini could not be read")
	}
	if !slices.ContainsFunc(weathers, func(w agent.LiveWeather) bool { return w.ID == id }) {
		return fmt.Errorf("%w: weather %d is not configured in server_cfg.ini", agent.ErrLiveCommand, id)
	}
	return nil
}

// rconRun logs in to RCON on loopback, sends cmd and closes the connection.
func rconRun(ctx context.Context, port int, password string, cmd rcon.Command) (string, error) {
	c, err := rcon.Dial(ctx, port, password)
	if err != nil {
		return "", err
	}
	defer func() { _ = c.Close() }()
	return c.Run(ctx, cmd)
}

// rconErrorClass names the kind of an RCON failure for the log, never its text.
func rconErrorClass(err error) string {
	switch {
	case errors.Is(err, rcon.ErrAuth):
		return "auth"
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return "timeout"
	case errors.Is(err, rcon.ErrReplyTooLarge):
		return "reply_too_large"
	case errors.Is(err, rcon.ErrProtocol):
		return "protocol"
	}
	return "connect"
}

// rconProblem is an RCON failure as one sentence for the portal.
func rconProblem(err error) string {
	switch rconErrorClass(err) {
	case "auth":
		return "the server rejected the RCON password; restart it so RCON picks up ADMIN_PASSWORD"
	case "timeout":
		return "the server did not answer over RCON in time"
	case "reply_too_large", "protocol":
		return "the server's RCON answer could not be read"
	}
	return "cannot reach RCON; is the server running?"
}

// noticeOr is the notice that RCON was closed, when there is one, else reason.
func (l *liveControls) noticeOr(reason string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.notice != "" {
		return l.notice
	}
	return reason
}

// withLive adds the live-controls capability to what src reports. A nil src
// stays nil, and a nil live, or one that is off with nothing to report, leaves
// the frame as an older hostd sends it.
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
		if !live.enabled && c.Reason == "" {
			return cfg, ok // not asked for and nothing to report: an older hostd's frame
		}
		cfg.Live = &c
		cfg = cfg.Bounded()
		return cfg, cfg.Validate() == nil
	}
}
