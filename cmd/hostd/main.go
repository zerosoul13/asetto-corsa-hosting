// Command hostd supervises one Assetto Corsa server process and serves its
// local admin screen.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/aidetect"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/cmcontent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/configapply"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/process"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/reachability"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/web"
)

var version = "dev"

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err := dispatch(ctx, log, os.Args[1:], os.Stdout)
	stop()
	switch {
	case errors.Is(err, flag.ErrHelp):
		os.Exit(2)
	case err != nil:
		log.Error("hostd stopped", "error", err)
		os.Exit(1)
	}
}

type config struct {
	process.Config
	listen              string
	showVersion         bool
	allowTailnet        bool
	adminPassword       string // read from adminPasswordFile; required off loopback
	autoStart           bool
	tailnetHost         string
	adminPasswordFile   string
	serverCfg           string // server_cfg.ini, for the game ports; empty turns reachability off
	tailscale           string // tailscale CLI; empty searches the usual places
	tailscaleSocket     string // tailscaled socket passed to the CLI as --socket; empty uses its default
	contentDir          string // the game's "content" folder, for the car and track inventory; empty skips the scan
	liveControls        bool   // -live-controls: enable RCON and offer live admin commands
	rconPort            int    // -rcon-port; 0 means HTTP_PORT+1
	rconSet             bool   // -rcon-port was given
	discordVoice        string // Discord voice-channel invite added to the ready message
	agentURL            string // appd base URL; empty turns the agent channel off
	agentCredentialFile string
	agentCredential     string                                                       // read from agentCredentialFile or the state file; never logged
	agentStateDir       string                                                       // where hostd keeps the credential it received by pairing
	agentStatePath      string                                                       // the credential file inside the state dir
	agentPairing        bool                                                         // no credential yet: pair with appd first
	out                 io.Writer                                                    // where the pairing prompt goes (default: stdout)
	liveGuard           func(ctx context.Context, port int) reachability.RconVerdict // nil uses the host's own guard
	tailnetStatus       func(context.Context) (reachability.Tailnet, error)
	join                func() (agent.Join, bool)                                        // join info for the agent channel; nil reports none
	players             func() (online, slots int, ok bool)                              // player count for the agent channel; nil reports none
	session             func() string                                                    // current session for the agent channel; nil reports none
	roster              func() (agent.Roster, bool)                                      // connected players for the agent channel; nil reports none
	config              func() (agent.Config, bool)                                      // server config for the agent channel; nil reports none
	aiCopy              func(ctx context.Context, track, layout string) error            // copies a layout's AI lines for the agent channel; nil refuses
	liveRun             func(ctx context.Context, cmd agent.LiveCommand) (string, error) // runs a live command for the agent channel; nil refuses
	platform            *platformStatus                                                  // the agent channel as the screen shows it; nil when off
}

// tailscaleCLI is the CLI hostd shells out to for the tailnet state, the
// reachability checks and the tailnet invite link.
func (c config) tailscaleCLI() reachability.TailscaleCLI {
	return reachability.TailscaleCLI{Path: c.tailscale, Socket: c.tailscaleSocket}
}

type stringsFlag []string

func (f *stringsFlag) String() string     { return strings.Join(*f, " ") }
func (f *stringsFlag) Set(v string) error { *f = append(*f, v); return nil }

func parseConfig(args []string, usage io.Writer) (config, error) {
	var c config
	var serverArgs stringsFlag
	fs := flag.NewFlagSet("hostd", flag.ContinueOnError)
	fs.SetOutput(usage)
	fs.BoolVar(&c.showVersion, "version", false, "print the hostd version")
	fs.StringVar(&c.Path, "server-path", "", "absolute path of the server executable (required)")
	fs.StringVar(&c.Dir, "server-dir", "", "working directory of the server (default: the executable's directory)")
	fs.Var(&serverArgs, "server-arg", "argument for the server; repeat for more")
	fs.StringVar(&c.listen, "listen", "127.0.0.1:8080", "address of the admin screen (loopback by default; tailnet:PORT uses this host's Tailscale IPv4)")
	fs.BoolVar(&c.allowTailnet, "allow-tailnet", false, "allow binding to a Tailscale IP; requires -admin-password-file, because otherwise the screen has no login and anyone on your tailnet can control the server")
	fs.StringVar(&c.adminPasswordFile, "admin-password-file", "", "file holding the admin screen password (at least 12 characters, mode 600), required off loopback; sign in over HTTP Basic auth with any username, e.g. admin")
	fs.BoolVar(&c.autoStart, "auto-start", false, "start the game server when hostd starts")
	fs.DurationVar(&c.StopGrace, "stop-grace", process.DefaultStopGrace, "how long Stop waits for a graceful exit before killing the server")
	// AssettoServer logs this line once its TCP and UDP listeners are up, when
	// it starts the main update loop (v0.0.54):
	// https://github.com/compujuckel/AssettoServer/blob/v0.0.54/AssettoServer/Server/ACServer.cs#L189
	// It is not the default because nothing here has run AssettoServer to
	// confirm it.
	fs.Func("ready-log", "regular expression for the server log line (stdout or stderr) that means it is ready; "+
		"Starting holds until a line matches (default: none, Running as soon as the process starts). "+
		"For AssettoServer use 'Starting update loop with an update rate of'", func(v string) error {
		if v == "" {
			return errors.New("must not be empty")
		}
		re, err := regexp.Compile(v)
		c.ReadyPattern = re
		return err
	})
	fs.DurationVar(&c.ReadyTimeout, "ready-timeout", process.DefaultReadyTimeout, "with -ready-log, how long Starting waits for the ready line before killing the server")
	fs.StringVar(&c.serverCfg, "server-cfg", "", "server_cfg.ini that names the game ports for reachability checks; its folder also holds "+cmcontent.LinksFile+" for Content Manager downloads (default: <-server-dir>/cfg/server_cfg.ini when -server-dir is set)")
	fs.StringVar(&c.contentDir, "content-dir", "", "the Assetto Corsa \"content\" folder, for listing installed cars and tracks (default: none, no scan)")
	fs.StringVar(&c.tailscale, "tailscale", "", "path of the tailscale CLI (default: PATH, then the usual install locations)")
	fs.StringVar(&c.tailscaleSocket, "tailscale-socket", "", "path of the tailscaled socket, passed to the tailscale CLI as --socket (default: the CLI's own; set it when tailscaled runs in another container)")
	fs.BoolVar(&c.liveControls, "live-controls", false, "let hostd send a fixed set of admin commands to the game server over loopback RCON: it sets RconPort in extra_cfg.yml (taking effect at the next server restart) only when ADMIN_PASSWORD is set and the host firewall provably closes the RCON port (Windows: run deploy/windows/firewall.ps1 -Rcon <port>; Linux: UFW active with default deny incoming), and says why on its screen when it cannot (default: off)")
	fs.Func("rcon-port", "with -live-controls, the TCP port for RCON, never a game port (default: HTTP_PORT from server_cfg.ini plus 1)", func(v string) error {
		n, err := strconv.Atoi(v)
		c.rconPort, c.rconSet = n, true
		return err
	})
	fs.StringVar(&c.discordVoice, "discord-voice", "", "optional Discord voice-channel invite to include in the ready message")
	fs.StringVar(&c.agentURL, "agent", "", "appd base URL to dial out to, e.g. https://appd.example.com; hostd keeps one authenticated connection there, reports status and heartbeats, and runs start and stop commands (default: off). Plain http is accepted only for a loopback or tailnet host (Tailscale IP or .ts.net name)")
	fs.StringVar(&c.agentCredentialFile, "agent-credential-file", "", "file holding this VM's credential from `appd agent mint` (mode 600); without it, -agent pairs: hostd prints a code to enter in the portal and keeps the credential it receives in -agent-state-dir")
	fs.StringVar(&c.agentStateDir, "agent-state-dir", "", "with -agent and no -agent-credential-file, the directory that keeps the paired credential (mode 600 file in a 700 directory; default: $STATE_DIRECTORY, else <server-dir>/.hostd)")
	if err := fs.Parse(args); err != nil {
		return c, err
	}
	if c.showVersion {
		return c, nil
	}
	if c.discordVoice != "" && validateDiscordVoiceInvite(c.discordVoice) != nil {
		return c, errors.New("-discord-voice must be an HTTPS Discord invite URL")
	}
	if c.serverCfg == "" && c.Dir != "" {
		c.serverCfg = filepath.Join(c.Dir, "cfg", "server_cfg.ini")
	}
	switch {
	case fs.NArg() > 0:
		return c, fmt.Errorf("unexpected argument %q; pass server arguments with -server-arg", fs.Arg(0))
	case c.Path == "":
		return c, errors.New("-server-path is required")
	case !filepath.IsAbs(c.Path):
		return c, fmt.Errorf("-server-path must be absolute, got %q", c.Path)
	}
	if c.Dir == "" {
		c.Dir = filepath.Dir(c.Path)
	}
	c.Args = serverArgs
	if isTailnetListen(c.listen) {
		if !c.allowTailnet {
			return c, errors.New("-listen tailnet requires -allow-tailnet")
		}
		_, port, err := net.SplitHostPort(c.listen)
		if err != nil {
			return c, err
		}
		if err := web.ValidateListenAddr(net.JoinHostPort("100.64.0.1", port), true); err != nil {
			return c, err
		}
	} else {
		if err := web.ValidateListenAddr(c.listen, c.allowTailnet); err != nil {
			return c, err
		}
	}
	if c.allowTailnet && !isTailnetListen(c.listen) {
		host, _, _ := net.SplitHostPort(c.listen)
		if ip, err := netip.ParseAddr(host); err == nil && !ip.Unmap().IsLoopback() {
			c.tailnetHost = ip.Unmap().String()
		}
	}
	return c, c.finish()
}

// validateRconFlags checks -rcon-port, which only means something with
// -live-controls and must be a real port when given.
func (c *config) validateRconFlags() error {
	switch {
	case !c.rconSet:
		return nil
	case !c.liveControls:
		return errors.New("-rcon-port requires -live-controls")
	case c.rconPort < 1 || c.rconPort > 65535:
		return fmt.Errorf("-rcon-port %d must be a port from 1 to 65535", c.rconPort)
	}
	return nil
}

// finish runs the checks that need files or several flags at once, after
// every flag is parsed.
func (c *config) finish() error {
	if err := c.validateAgentFlags(); err != nil {
		return err
	}
	if err := c.validateRconFlags(); err != nil {
		return err
	}
	return c.loadAdminPassword()
}

func run(ctx context.Context, log *slog.Logger, args []string, stdout io.Writer) error {
	cfg, err := parseConfig(args, os.Stderr)
	if err != nil {
		return err
	}
	if cfg.showVersion {
		_, writeErr := fmt.Fprintln(stdout, version)
		return writeErr
	}
	cfg.out = stdout
	webhookURL := os.Getenv("HOSTD_DISCORD_WEBHOOK")
	if webhookURL != "" && validateDiscordWebhook(webhookURL) != nil {
		return errors.New("HOSTD_DISCORD_WEBHOOK must be an HTTPS Discord webhook URL")
	}
	err = resolveTailnetListen(ctx, &cfg, log)
	if err != nil {
		return err
	}
	invites := &inviteHolder{}
	installDiscordNotifier(context.WithoutCancel(ctx), invites, webhookURL, cfg.serverCfg, cfg.tailnetHost, cfg.discordVoice, nil, log)
	serverErrs := newServerErrors()
	cfg.Stdout = newInviteWriter(serverErrs.writer(newPrefixer(os.Stderr, "server stdout | "), false), invites)
	cfg.Stderr = newInviteWriter(serverErrs.writer(newPrefixer(os.Stderr, "server stderr | "), true), invites)
	adapter, err := process.New(cfg.Config)
	if err != nil {
		return err
	}
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", cfg.listen)
	if err != nil {
		return err
	}
	if cfg.tailnetHost != "" {
		log.Warn("admin screen reachable from the tailnet; it asks for the admin password", "listen", cfg.listen)
	}

	var contentState *contentHolder
	var scanned <-chan struct{}
	if cfg.contentDir != "" {
		contentState = newContentHolder()
		scanned = contentState.startScan(func() contentScanResult {
			return scanContentDir(cfg.contentDir)
		}, log)
	}

	ai := newAIDetector(cfg, contentState)
	rconLaunch := &rconAdapter{Adapter: inviteAdapter{Adapter: adapter, holder: invites}}
	var launcher lifecycle.Adapter = rconLaunch
	var offered *downloads
	if cfg.serverCfg != "" {
		offered = &downloads{cfgDir: filepath.Dir(cfg.serverCfg), inventory: scannedInventory(contentState, scanned), log: log}
		launcher = downloadsAdapter{Adapter: launcher, refresh: offered.refresh}
		refreshed := make(chan struct{})
		go func() { offered.refresh(ctx); close(refreshed) }()
		defer func() { <-refreshed }()
	}

	sup := lifecycle.New(launcher, log, time.Now)
	// The supervisor outlives ctx so shutdown can still stop the server.
	supCtx, endSup := context.WithCancel(context.WithoutCancel(ctx))
	supDone := make(chan struct{})
	go func() { sup.Run(supCtx); close(supDone) }()
	defer func() { endSup(); <-supDone }()

	applier := newConfigApplier(ctx, cfg, sup, ai, log)
	cfg.platform = newPlatformStatus(cfg.agentURL)
	opts := adminScreenOptions(&cfg, log, invites, contentState, applier, offered)
	opts.AI = ai
	checker, off := newChecker(cfg.serverCfg, cfg.Path, cfg.tailscaleCLI())
	if checker == nil {
		log.Warn("reachability checks off", "reason", off)
		opts.ReachabilityOff = off
	} else {
		reach := newReachRunner(checker.Run, reachEvery)
		defer startReach(ctx, reach, sup.Status)()
		opts.Reachability = reach
	}
	cfg.join = newJoinSource(cfg.serverCfg, cfg.tailnetHost, sup, invites, opts.Reachability)
	sources, stopPlayers := startPlayers(ctx, cfg.serverCfg, sup)
	defer stopPlayers()
	cfg.players, cfg.session, cfg.roster = sources.count, sources.session, sources.roster
	opts.Players, opts.Session, opts.ServerErrors = cfg.players, cfg.session, serverErrs.Recent
	live, stopLive := startLive(ctx, cfg, applier, sup, rconLaunch, &opts, log)
	defer stopLive()
	cfg.config = withLive(ctx, withAI(newConfigSource(cfg.serverCfg, applier), ai), live)
	cfg.aiCopy = ai.Copy
	if live != nil {
		cfg.liveRun = live.Run
	}
	defer startAgent(ctx, cfg, sup, applier, contentState.agentInventory(), log)()

	if cfg.autoStart {
		log.Info("auto-start requested")
	}
	if err := autoStartServer(ctx, cfg.autoStart, sup); err != nil && !errors.Is(err, context.Canceled) {
		return fmt.Errorf("auto-start game server: %w", err)
	}

	srv := &http.Server{
		Handler:           web.NewHandler(sup, opts),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	log.Info("hostd listening", "version", version, "url", "http://"+ln.Addr().String()+"/", "server_path", cfg.Path)

	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}
	log.Info("hostd shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cfg.StopGrace+10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Warn("http shutdown", "error", err)
	}
	if applier != nil {
		applier.Wait() // a restart in flight gives up when ctx ends; it must not start the server after the Stop below
	}
	return stopServer(shutdownCtx, log, sup)
}

// adminScreenOptions wires the admin screen to the parts of hostd this run
// enabled. Each nil part leaves its screen section off.
func adminScreenOptions(cfg *config, log *slog.Logger, invites *inviteHolder, contentState *contentHolder, applier *configapply.Applier, offered *downloads) web.Options {
	opts := web.Options{Name: filepath.Base(cfg.Path), Executable: cfg.Path, Version: version, Log: log, TailnetHost: cfg.tailnetHost, AdminPassword: cfg.adminPassword, Platform: cfg.platform.View}
	opts.Invite = func() (string, bool) {
		invite, ok := invites.Get()
		return invite.URL, ok
	}
	if contentState != nil {
		opts.Content = contentState.Snapshot
	}
	// Assign only a non-nil applier: a nil *Applier in the interface would not
	// compare equal to nil, and the screen would offer match setup.
	if applier != nil {
		opts.Setup = applier
	}
	if offered != nil {
		opts.Downloads = offered.Snapshot
	}
	return opts
}

func isTailnetListen(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	return err == nil && host == "tailnet"
}

func resolveTailnetListen(ctx context.Context, cfg *config, log *slog.Logger) error {
	if !isTailnetListen(cfg.listen) {
		return nil
	}

	status := cfg.tailnetStatus
	if status == nil {
		status = cfg.tailscaleCLI().Status
	}
	statusCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tailnet, err := status(statusCtx)
	if err != nil {
		return fmt.Errorf("resolve -listen tailnet status: %w", err)
	}
	if !tailnet.Up {
		reason := tailnet.Reason
		if reason == "" {
			reason = "unknown reason"
		}
		return fmt.Errorf("-listen tailnet: Tailscale is not available: %s", reason)
	}
	ip, err := netip.ParseAddr(tailnet.IPv4)
	if err != nil || !ip.Is4() {
		return fmt.Errorf("-listen tailnet: invalid Tailscale IPv4 address %q", tailnet.IPv4)
	}
	_, port, err := net.SplitHostPort(cfg.listen)
	if err != nil {
		return err
	}
	addr := net.JoinHostPort(ip.String(), port)
	if err := web.ValidateListenAddr(addr, true); err != nil {
		return err
	}
	cfg.listen = addr
	cfg.tailnetHost = ip.String()
	log.Info("resolved -listen tailnet", "address", addr)
	return nil
}

func autoStartServer(ctx context.Context, enabled bool, sup *lifecycle.Supervisor) error {
	if !enabled {
		return nil
	}
	_, err := sup.Start(ctx)
	return err
}

func newConfigApplier(ctx context.Context, cfg config, sup *lifecycle.Supervisor, ai *aidetect.Detector, log *slog.Logger) *configapply.Applier {
	if cfg.serverCfg == "" {
		return nil
	}
	return configapply.New(ctx, sup, configapply.Options{
		Dir:        filepath.Dir(cfg.serverCfg),
		Skin:       func(model string) string { return firstSkin(cfg.contentDir, model) },
		StopWait:   cfg.StopGrace + 10*time.Second,
		StartWait:  cfg.ReadyTimeout + 10*time.Second,
		Log:        log,
		ParseExtra: configapply.ParseExtraFile,
		AICheck:    aiCheck(ai.Capability),
	})
}

// stopServer stops the game server before hostd exits. Nothing adopts an
// orphaned server on the next start, so leaving it running would hide it.
func stopServer(ctx context.Context, log *slog.Logger, sup *lifecycle.Supervisor) error {
	if _, err := sup.Stop(ctx); err != nil {
		return err
	}
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		switch s := sup.Status(); s.State {
		case lifecycle.Stopped, lifecycle.Failed:
			log.Info("game server stopped", "state", s.State.String())
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("game server still %v: %w", sup.Status().State, ctx.Err())
		case <-tick.C:
		}
	}
}

// prefixer writes each complete line with a prefix. It holds back a partial
// line until its newline arrives, or until it grows past maxLine.
type prefixer struct {
	w      io.Writer
	prefix []byte
	buf    []byte
}

const maxLine = 64 << 10

// stderrMu keeps lines from the server's two streams whole.
var stderrMu sync.Mutex

func newPrefixer(w io.Writer, prefix string) *prefixer {
	return &prefixer{w: w, prefix: []byte(prefix)}
}

// Write never fails: a lost log line must not block the server's output pipe.
func (p *prefixer) Write(b []byte) (int, error) {
	p.buf = append(p.buf, b...)
	for {
		i := bytes.IndexByte(p.buf, '\n')
		if i < 0 && len(p.buf) < maxLine {
			break
		}
		if i < 0 {
			i = len(p.buf) - 1
		}
		line := append(append([]byte{}, p.prefix...), p.buf[:i+1]...)
		if line[len(line)-1] != '\n' {
			line = append(line, '\n')
		}
		stderrMu.Lock()
		_, _ = p.w.Write(line)
		stderrMu.Unlock()
		p.buf = p.buf[i+1:]
	}
	return len(b), nil
}
