package agent

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/configapply"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/tailnet"
)

// Controller is what the agent drives: the lifecycle supervisor, so a command
// from appd is serialized with local ones.
type Controller interface {
	Start(ctx context.Context) (lifecycle.Outcome, error)
	Stop(ctx context.Context) (lifecycle.Outcome, error)
	Status() lifecycle.Snapshot
}

// ConfigApplier applies a match through hostd's config application path.
type ConfigApplier interface {
	Apply(context.Context, servercfg.Match) ([]string, error)
}

// VersionedApplier is a ConfigApplier that can refuse a match whose base
// version is no longer the one on disk (configapply.ErrStale) or that would
// restart a running server it was told not to (configapply.ErrWouldRestart).
type VersionedApplier interface {
	ConfigApplier
	ApplyWith(ctx context.Context, m servercfg.Match, opts configapply.ApplyOptions) ([]string, error)
}

// RaceController is a ConfigApplier that moves the running server between
// sessions by restarting it: straight into the race, or back to practice.
type RaceController interface {
	RaceNow(ctx context.Context, noRestart bool) ([]string, error)
	BackToPractice(ctx context.Context, noRestart bool) ([]string, error)
}

const (
	defaultHeartbeat  = 15 * time.Second
	defaultStatusPoll = time.Second
	defaultMinBackoff = time.Second
	defaultMaxBackoff = time.Minute
	defaultJoinResend = 30 * time.Second
	commandTimeout    = 30 * time.Second
	writeTimeout      = 10 * time.Second
	commandQueue      = 8
	// silenceFactor heartbeats without any frame from appd mean the
	// connection is dead, even if the socket has not noticed.
	silenceFactor = 3
)

// Client is hostd's side of the channel: it dials appd, reports status and
// heartbeats, runs commands, and redials with backoff when the connection
// drops. Only URL, Credential and Controller are required.
type Client struct {
	URL        string // appd base URL; https, or http only for a loopback host
	Credential string // this VM's credential; never logged
	Hostname   string // pairing only: the name shown to whoever claims the code
	Controller Controller
	Applier    ConfigApplier
	Log        *slog.Logger
	// Inventory returns the installed cars and tracks once the scan has
	// finished, and false until then. Nil means hostd has no content to
	// report, and it sends nothing. The client sends the inventory on every
	// connection, as soon as it is ready.
	Inventory func() (Inventory, bool)
	// Config returns the server's current config, and false while hostd cannot
	// read it. Nil means hostd reports none. The client sends it on every
	// connection and again whenever it changes: another edit on the host, or
	// the outcome of an apply. It never carries a password.
	Config func() (Config, bool)
	// Join returns how to join the running server, and false while that is not
	// known or the server is not running. Nil means hostd reports no join info.
	// The client sends it on every connection once it is known, and again each
	// time it changes. It holds a password: it is never logged.
	Join func() (Join, bool)
	// Players returns how many players are connected and how many slots the
	// server has, and false while that is unknown or the server is not
	// Running. Nil means hostd reports no counts. They ride on the status frame,
	// which is sent again whenever they change.
	Players func() (online, slots int, ok bool)
	// Session returns the session the server is running, one of the Session
	// names, or "" while that is unknown. Nil means hostd reports none. It
	// rides on the status frame only while Running, which is sent again
	// whenever it changes.
	Session func() string
	// Roster returns the connected players, and false while they are unknown.
	// Nil means hostd reports no list. It rides on the status frame only while
	// Running, cleaned and bounded, which is sent again whenever it changes.
	Roster func() (Roster, bool)
	// AICopy copies one layout's AI lines from the game install into the
	// server's content folder, for a copy_ai command. Nil means hostd cannot.
	AICopy func(ctx context.Context, track, layout string) error
	// Live runs a live command, already checked with LiveCommand.RCON, on the
	// game server and returns its reply text. Nil means hostd offers no live
	// controls, and live commands are refused.
	Live func(ctx context.Context, cmd LiveCommand) (reply string, err error)
	// OnLink, if set, is told when the channel to appd comes up (true) and
	// goes down (false), for hostd's own screen.
	OnLink func(up bool)
	// OnHeartbeat, if set, is told each time a heartbeat reaches the
	// connection to appd, for hostd's own screen.
	OnHeartbeat func(at time.Time)
	// OnPortal, if set, is told appd's public URL when a welcome frame brings
	// a valid one (see PortalURL), for the link on hostd's own screen. An
	// older appd sends none, and then it is never called.
	OnPortal func(publicURL string)
	// JoinResend is how often unchanged join info is sent again. Default: 30s.
	JoinResend time.Duration
	HTTPClient *http.Client // default: HTTP/1.1 only, with dial and header timeouts

	Heartbeat  time.Duration
	StatusPoll time.Duration
	MinBackoff time.Duration
	MaxBackoff time.Duration
	// StableAfter is how long a connection must last before backoff starts
	// over. A server that accepts and then drops keeps backing off, which is
	// what stops two hostds sharing one credential from evicting each other
	// at the fastest retry rate. Default: twice MaxBackoff.
	StableAfter time.Duration

	rnd func(n int64) int64 // test hook; default math/rand/v2

	// resolve is a test hook for the name lookup behind plain-http dials;
	// default: the system resolver.
	resolve    func(ctx context.Context, host string) ([]netip.Addr, error)
	guardPlain bool // the default transport checks the real remote address
}

// ValidateURL accepts https URLs, and http only for a loopback host or a
// tailnet host (a Tailscale IP or a .ts.net name, whose traffic WireGuard
// already encrypts), so a credential never crosses a network in clear text.
func ValidateURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("agent URL is not a valid URL")
	}
	if u.Host == "" || u.User != nil {
		return fmt.Errorf("agent URL %q must be an absolute URL without credentials", u.Redacted())
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		if ip, err := netip.ParseAddr(u.Hostname()); (err == nil && ip.IsLoopback()) || u.Hostname() == "localhost" || tailnet.IsHost(u.Hostname()) {
			return nil
		}
		return fmt.Errorf("agent URL %q: http is only allowed for a loopback or tailnet host; use https", u.Redacted())
	}
	return fmt.Errorf("agent URL %q must be https", u.Redacted())
}

// Backoff returns how long to wait before attempt number attempt (from 0):
// lo doubling up to hi, with the upper half randomized so a fleet that lost
// appd together does not return together. rnd(n) returns a value in [0, n).
func Backoff(attempt int, lo, hi time.Duration, rnd func(int64) int64) time.Duration {
	d := hi
	if attempt < 30 {
		d = min(lo<<attempt, hi)
	}
	return d/2 + time.Duration(rnd(int64(d/2)+1))
}

// Run keeps the channel up until ctx ends. It returns ctx's error, or at once
// if the configuration is unusable.
func (c *Client) Run(ctx context.Context) error {
	if err := ValidateURL(c.URL); err != nil {
		return err
	}
	if c.Credential == "" || c.Controller == nil {
		return errors.New("agent: credential and controller are required")
	}
	c.setDefaults()
	for attempt := 0; ; attempt++ {
		connected, lived, err := c.session(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if connected && lived >= c.StableAfter {
			attempt = 0
		}
		wait := Backoff(attempt, c.MinBackoff, c.MaxBackoff, c.rnd)
		c.Log.Warn("agent channel down", "error", err, "retry_in", wait.String())
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
}

func (c *Client) setDefaults() {
	set := func(d *time.Duration, v time.Duration) {
		if *d <= 0 {
			*d = v
		}
	}
	set(&c.Heartbeat, defaultHeartbeat)
	set(&c.StatusPoll, defaultStatusPoll)
	set(&c.MinBackoff, defaultMinBackoff)
	set(&c.MaxBackoff, defaultMaxBackoff)
	set(&c.JoinResend, defaultJoinResend)
	set(&c.StableAfter, 2*c.MaxBackoff)
	if c.Log == nil {
		c.Log = slog.New(slog.DiscardHandler)
	}
	if c.HTTPClient == nil {
		dial := (&net.Dialer{Timeout: dialTimeout}).DialContext
		if u, err := url.Parse(c.URL); err == nil && u.Scheme == "http" {
			// Plain http is allowed by name (loopback, tailnet IP, .ts.net),
			// but a name can resolve anywhere. Check the address actually
			// dialled, and never route the credential through a proxy, which
			// would make the dialled address the proxy's.
			c.guardPlain = true
			dial = c.dialPlain
		}
		c.HTTPClient = &http.Client{Transport: &http.Transport{
			Proxy: func(r *http.Request) (*url.URL, error) {
				if r.URL.Scheme == "http" {
					return nil, nil
				}
				return http.ProxyFromEnvironment(r)
			},
			DialContext:           dial,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: 15 * time.Second,
			// An empty map turns HTTP/2 off: the upgrade needs HTTP/1.1.
			TLSNextProto: map[string]func(string, *tls.Conn) http.RoundTripper{},
		}}
	}
	if c.rnd == nil {
		c.rnd = rand.Int64N
	}
}

// session runs one connection. connected reports whether appd accepted it,
// and lived how long the connection lasted.
func (c *Client) session(ctx context.Context) (connected bool, lived time.Duration, err error) {
	rwc, err := c.dial(ctx)
	if err != nil {
		return false, 0, err
	}
	began := time.Now()
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer func() {
		cancel()
		_ = rwc.Close()
		wg.Wait()
		lived = time.Since(began)
	}()
	go func() { <-ctx.Done(); _ = rwc.Close() }()

	c.Log.Info("agent channel up", "url", c.URL)
	c.setLink(true)
	defer c.setLink(false)
	codec := NewCodec(rwc, timeoutWriter{w: rwc, c: rwc, d: writeTimeout})
	silence := time.AfterFunc(silenceFactor*c.Heartbeat, func() { _ = rwc.Close() })
	defer silence.Stop()

	cfgr := &configReporter{c: c, codec: codec}
	commands := make(chan Frame, commandQueue)
	readErr := make(chan error, 1)
	wg.Go(func() {
		defer close(commands)
		for {
			f, err := codec.Read()
			if err != nil {
				readErr <- err
				return
			}
			silence.Reset(silenceFactor * c.Heartbeat)
			if !c.isCommand(f) {
				continue
			}
			select {
			case commands <- f:
			default:
				_ = codec.Write(Frame{Type: TypeResult, ID: f.ID, Error: "agent busy"})
			}
		}
	})
	wg.Go(func() { c.runCommands(ctx, codec, cfgr, commands) })

	wg.Go(func() { c.reportInventory(ctx, codec) })
	wg.Go(func() { c.reportJoin(ctx, codec) })
	wg.Go(func() { c.reportConfig(ctx, cfgr) })

	reported := c.currentStatus()
	if err := codec.Write(reported.frame()); err != nil {
		return true, 0, err
	}
	beat, poll := time.NewTicker(c.Heartbeat), time.NewTicker(c.StatusPoll)
	defer beat.Stop()
	defer poll.Stop()
	for {
		var werr error
		select {
		case err := <-readErr:
			return true, 0, err
		case <-ctx.Done():
			return true, 0, ctx.Err()
		case <-beat.C:
			werr = c.heartbeat(codec)
		case <-poll.C:
			if now := c.currentStatus(); !now.same(reported) {
				reported = now
				werr = codec.Write(now.frame())
			}
		}
		if werr != nil {
			return true, 0, werr
		}
	}
}

// statusReport is what a status frame says: the lifecycle state and, only
// while Running and known, the players and the session.
type statusReport struct {
	state      lifecycle.State
	players    int
	slots      int
	hasPlayers bool
	session    string
	roster     *Roster
}

// same reports whether r and o say the same thing, so a status frame is sent
// only when something changed.
func (r statusReport) same(o statusReport) bool {
	if r.state != o.state || r.players != o.players || r.slots != o.slots || r.hasPlayers != o.hasPlayers || r.session != o.session {
		return false
	}
	if r.roster == nil || o.roster == nil {
		return r.roster == o.roster
	}
	return slices.Equal(r.roster.Players, o.roster.Players)
}

func (c *Client) currentStatus() statusReport {
	r := statusReport{state: c.Controller.Status().State}
	if c.Players != nil && r.state == lifecycle.Running {
		if online, slots, ok := c.Players(); ok {
			r.players, r.slots, r.hasPlayers = online, slots, true
		}
	}
	if c.Session != nil && r.state == lifecycle.Running {
		r.session = c.Session()
	}
	if c.Roster != nil && r.state == lifecycle.Running {
		if roster, ok := c.Roster(); ok {
			cleaned := roster.Cleaned()
			r.roster = &cleaned
		}
	}
	return r
}

func (r statusReport) frame() Frame {
	f := Frame{Type: TypeStatus, State: r.state.String(), Session: r.session}
	if r.hasPlayers {
		f.Players, f.MaxPlayers = &r.players, &r.slots
	}
	f.Roster = r.roster
	return f
}

// reportInventory sends the inventory once it is ready, polling at the status
// rate while a scan is still running. A failed write ends the attempt: the
// connection is going down and the next one starts over.
func (c *Client) reportInventory(ctx context.Context, codec *Codec) {
	if c.Inventory == nil {
		return
	}
	t := time.NewTicker(c.StatusPoll)
	defer t.Stop()
	for {
		if inv, ok := c.Inventory(); ok {
			for _, f := range InventoryFrames(inv) {
				if err := codec.Write(f); err != nil {
					c.Log.Warn("agent inventory not sent", "error", err)
					return
				}
			}
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// heartbeat sends one heartbeat and tells OnHeartbeat once it is written.
func (c *Client) heartbeat(codec *Codec) error {
	if err := codec.Write(Frame{Type: TypeHeartbeat}); err != nil {
		return err
	}
	if c.OnHeartbeat != nil {
		c.OnHeartbeat(time.Now())
	}
	return nil
}

// isCommand reports whether f is a command to run. It handles a welcome itself;
// any other frame from appd (an ack) needs nothing.
func (c *Client) isCommand(f Frame) bool {
	if f.Type == TypeWelcome {
		c.welcome(f)
	}
	return f.Type == TypeCommand
}

// welcome hands a valid public URL from appd to OnPortal; an invalid one is
// logged and dropped, so the screen keeps linking to the agent URL.
func (c *Client) welcome(f Frame) {
	if f.PublicURL == "" || c.OnPortal == nil {
		return
	}
	u, ok := PortalURL(f.PublicURL)
	if !ok {
		c.Log.Warn("appd sent an unusable public URL; ignoring it", "length", len(f.PublicURL))
		return
	}
	c.OnPortal(u)
}

func (c *Client) setLink(up bool) {
	if c.OnLink != nil {
		c.OnLink(up)
	}
}

// reportJoin sends the join info once it is known, again whenever it changes,
// and again every JoinResend even when it has not: appd drops the info when the
// server leaves Running, and a stop and start between two polls would leave
// hostd believing appd still has it. It polls at the status rate. When the
// info goes away (the server stopped) it forgets what it sent. A failed write
// ends the attempt: the connection is going down and the next one starts over.
func (c *Client) reportJoin(ctx context.Context, codec *Codec) {
	if c.Join == nil {
		return
	}
	t := time.NewTicker(c.StatusPoll)
	defer t.Stop()
	var sent joinSent
	for {
		var ok bool
		if sent, ok = c.sendJoin(codec, sent); !ok {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// joinSent is the last join frame written: what it said and when.
type joinSent struct {
	join *Join
	at   time.Time
}

// sendJoin writes the join info if it is new or due for a resend, and returns
// what was last sent. It reports false when the connection failed.
func (c *Client) sendJoin(codec *Codec, last joinSent) (joinSent, bool) {
	j, ok := c.Join()
	if !ok {
		return joinSent{}, true
	}
	if j = j.Bounded().Fit(); last.join != nil && reflect.DeepEqual(*last.join, j) && time.Since(last.at) < c.JoinResend {
		return last, true
	}
	switch err := codec.Write(Frame{Type: TypeJoin, Join: &j}); {
	case errors.Is(err, ErrFrameTooLarge):
		// Not a connection failure: this frame cannot be sent, later ones can.
		c.Log.Warn("agent join info too large; not sent")
	case err != nil:
		c.Log.Warn("agent join info not sent", "error", err)
		return joinSent{}, false
	}
	return joinSent{join: &j, at: time.Now()}, true
}

// runCommands executes each command in turn and answers it.
func (c *Client) runCommands(ctx context.Context, codec *Codec, cfgr *configReporter, commands <-chan Frame) {
	for f := range commands {
		res := c.execute(ctx, f)
		if changesConfig(f.Action) {
			// The new config goes ahead of the result, so by the time appd
			// tells the caller the apply was accepted it already knows the
			// restart began.
			cfgr.send()
		}
		_ = codec.Write(res)
	}
}

// changesConfig reports whether action may change the config hostd reports.
func changesConfig(action string) bool {
	switch action {
	case ActionApply, ActionCopyAI, ActionRaceNow, ActionPractice:
		return true
	}
	return false
}

// configReporter writes config frames, each only when it differs from the last
// one written. The poll loop and the apply path share it, so a change is sent
// once whichever notices first.
type configReporter struct {
	c     *Client
	codec *Codec
	mu    sync.Mutex
	sent  *Config
}

// send writes the config if it is known and new. It reports false when the
// connection failed.
func (r *configReporter) send() bool {
	if r.c.Config == nil {
		return true
	}
	cfg, ok := r.c.Config()
	if !ok {
		return true
	}
	cfg = cfg.Bounded()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sent != nil && reflect.DeepEqual(*r.sent, cfg) {
		return true
	}
	switch err := r.codec.Write(Frame{Type: TypeConfig, Config: &cfg}); {
	case errors.Is(err, ErrFrameTooLarge):
		// Not a connection failure: this frame cannot be sent, later ones can.
		r.c.Log.Warn("agent config too large; not sent")
	case err != nil:
		r.c.Log.Warn("agent config not sent", "error", err)
		return false
	}
	r.sent = &cfg
	return true
}

// reportConfig sends the config when it is first known and whenever it
// differs from what was last sent, polling at the status rate (two small files
// and a hash). A failed write ends the attempt: the connection is going down
// and the next one starts over.
func (c *Client) reportConfig(ctx context.Context, r *configReporter) {
	if c.Config == nil {
		return
	}
	t := time.NewTicker(c.StatusPoll)
	defer t.Stop()
	for r.send() {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

const dialTimeout = 10 * time.Second

// plainAllowed reports whether an address may carry the credential without
// TLS: this host, or a tailnet peer (WireGuard encrypts it).
func plainAllowed(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsLoopback() || tailnet.Contains(ip)
}

// dialPlain resolves addr itself and refuses unless every address it names is
// loopback or tailnet, so no byte is sent to a name that MagicDNS-less
// resolution or a DNS hijack pointed at the internet.
func (c *Client) dialPlain(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	var ips []netip.Addr
	if ip, perr := netip.ParseAddr(host); perr == nil {
		ips = []netip.Addr{ip}
	} else if c.resolve != nil {
		ips, err = c.resolve(ctx, host)
	} else {
		ips, err = net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	}
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("agent: %q resolved to no address", host)
	}
	for _, ip := range ips {
		if !plainAllowed(ip) {
			return nil, fmt.Errorf("agent: refusing plain http to %q: it resolves to %s, which is neither loopback nor a tailnet address", host, ip.Unmap())
		}
	}
	d := net.Dialer{Timeout: dialTimeout}
	var lastErr error
	for _, ip := range ips {
		conn, derr := d.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
		if derr == nil {
			return conn, nil
		}
		lastErr = derr
	}
	return nil, lastErr
}

func (c *Client) dial(ctx context.Context) (io.ReadWriteCloser, error) {
	return c.upgrade(ctx, Path, Protocol, http.Header{"Authorization": {"Bearer " + c.Credential}})
}

// upgrade opens a connection to path and switches it to protocol. A redirect
// would resend anything in extra, and the connection's purpose, to wherever it
// points, possibly over plain http, so it is surfaced as a refusal instead.
func (c *Client) upgrade(ctx context.Context, path, protocol string, extra http.Header) (io.ReadWriteCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.URL+path, nil)
	if err != nil {
		return nil, err
	}
	for k, v := range extra {
		req.Header[k] = v
	}
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", protocol)
	hc := *c.HTTPClient
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	rwc, ok := resp.Body.(io.ReadWriteCloser)
	if resp.StatusCode != http.StatusSwitchingProtocols || !ok {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("appd refused the connection: %s", resp.Status)
	}
	return rwc, nil
}

// execute runs one command through the supervisor and describes the outcome.
func (c *Client) execute(ctx context.Context, f Frame) Frame {
	res := Frame{Type: TypeResult, ID: f.ID}
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	var out lifecycle.Outcome
	var err error
	switch f.Action {
	case ActionStart:
		out, err = c.Controller.Start(ctx)
	case ActionStop:
		out, err = c.Controller.Stop(ctx)
	case ActionApply:
		return c.logCommand(f, c.executeApply(ctx, f, res))
	case ActionCopyAI:
		return c.logCommand(f, c.executeCopyAI(ctx, f, res))
	case ActionRaceNow, ActionPractice:
		return c.logCommand(f, c.executeRace(ctx, f, res))
	case ActionLive:
		return c.logCommand(f, c.executeLive(ctx, f, res))
	default:
		res.Error = "unsupported action"
		return res
	}
	switch {
	case err != nil:
		res.Error = err.Error()
	case out.Kind == lifecycle.Rejected:
		res.Outcome, res.Error = out.Kind.String(), out.Reason.Error()
	default:
		res.OK, res.Outcome = true, out.Kind.String()
	}
	return res
}

// logCommand writes one INFO line for a config command and returns res
// unchanged. It names only the action, the outcome, the reason the user is
// shown, the track and layout and whether AI was asked for: never the
// credential, the join info or any other part of the match.
func (c *Client) logCommand(f Frame, res Frame) Frame {
	if c.Log == nil {
		return res
	}
	outcome, reason := "applied", ""
	switch {
	case res.OK && res.Outcome == OutcomeNoChange:
		outcome = "unchanged"
	case res.OK:
	case len(res.Problems) > 0 || res.Error == ConfigBusyProblem:
		outcome, reason = "refused", strings.Join(res.Problems, "; ")
		if reason == "" {
			reason = res.Error
		}
	default:
		outcome, reason = "failed", res.Error
	}
	attrs := []any{"action", f.Action, "outcome", outcome}
	if reason != "" {
		attrs = append(attrs, "reason", clipTo(reason, MaxAIReasonBytes))
	}
	track, layout := f.Track, f.Layout
	if f.Match != nil {
		track, layout = f.Match.Track, f.Match.TrackLayout
		attrs = append(attrs, "ai", f.Match.AI != nil)
	}
	if track != "" {
		attrs = append(attrs, "track", track, "layout", layout)
	}
	if f.Live != nil {
		attrs = append(attrs, "command", ClipString(f.Live.Command)) // never the broadcast text
	}
	c.Log.Info("agent command", attrs...)
	return res
}

// ConfigBusyProblem is the error a command carries when an apply or restart
// is running and the command must wait.
const ConfigBusyProblem = "a match config change is in progress; wait for it to finish"

// executeCopyAI runs a copy_ai command and fills res with how it went.
func (c *Client) executeCopyAI(ctx context.Context, f Frame, res Frame) Frame {
	if c.AICopy == nil {
		res.Error = "AI line copy is unavailable on this host"
		return res
	}
	if !PlainName(f.Track) || (f.Layout != "" && !PlainName(f.Layout)) {
		res.Error = "invalid track or layout name"
		return res
	}
	if Busy(c.Applier) {
		res.Error = ConfigBusyProblem
		return res
	}
	if err := c.AICopy(ctx, f.Track, f.Layout); err != nil {
		res.Error = clipTo(err.Error(), MaxAIReasonBytes)
		return res
	}
	res.OK, res.Outcome = true, "Copied"
	return res
}

// executeApply runs an apply command and fills res with how it went.
func (c *Client) executeApply(ctx context.Context, f Frame, res Frame) Frame {
	if c.Applier == nil {
		res.Error = "match apply is unavailable; start hostd with -server-cfg"
		return res
	}
	if f.Match == nil {
		res.Error = "apply command has no match payload"
		return res
	}
	problems, err := c.apply(ctx, *f.Match, configapply.ApplyOptions{
		BaseVersion: f.BaseVersion, NoRestart: f.AllowRestart != nil && !*f.AllowRestart,
	})
	return applyResult(res, problems, err)
}

// executeRace runs a race_now or practice command. Both restart the running
// server, so they are refused when the frame forbids a restart.
func (c *Client) executeRace(ctx context.Context, f Frame, res Frame) Frame {
	rc, ok := c.Applier.(RaceController)
	if !ok {
		res.Error = "race controls are unavailable on this host"
		return res
	}
	run := rc.RaceNow
	if f.Action == ActionPractice {
		run = rc.BackToPractice
	}
	problems, err := run(ctx, f.AllowRestart != nil && !*f.AllowRestart)
	if errors.Is(err, configapply.ErrNotRunning) {
		res.Error = "the server is not running"
		return res
	}
	if res = applyResult(res, problems, err); res.OK {
		res.Outcome = OutcomeRestarting
	}
	return res
}

// OutcomeSent is the result outcome of a live command the game server
// answered without confirming it; its Reply says what the server made of it.
// OutcomeConfirmed is the outcome when the reply is the server's success
// text. A reply that is the server's error text is not OK, with Outcome
// OutcomeRejected and the reply as Error.
const (
	OutcomeSent      = "Sent"
	OutcomeConfirmed = "Confirmed"
	OutcomeRejected  = "Rejected"
)

// executeLive runs a live command and fills res with the server's reply.
func (c *Client) executeLive(ctx context.Context, f Frame, res Frame) Frame {
	if c.Live == nil {
		res.Error = "live controls are unavailable on this host"
		return res
	}
	if f.Live == nil {
		res.Error = "live command has no command"
		return res
	}
	if _, err := f.Live.RCON(); err != nil {
		res.Error = clipTo(err.Error(), MaxLiveReplyBytes)
		return res
	}
	reply, err := c.Live(ctx, *f.Live)
	if err != nil {
		res.Error = clipTo(err.Error(), MaxLiveReplyBytes)
		return res
	}
	if f.Live.Command == LiveKick || f.Live.Command == LiveBan {
		reply = KickReply(f.Live.Command, reply) // the server's reply names the Steam ID
	}
	res.Reply = clipTo(strings.TrimSpace(reply), MaxLiveReplyBytes)
	switch LiveVerdict(f.Live.Command, res.Reply) {
	case LiveConfirmed:
		res.OK, res.Outcome = true, OutcomeConfirmed
	case LiveRejected:
		res.Outcome, res.Error = OutcomeRejected, res.Reply
	default:
		res.OK, res.Outcome = true, OutcomeSent
	}
	return res
}

// OutcomeRestarting is the result outcome of a race control hostd accepted:
// the server is restarting into the session asked for.
const OutcomeRestarting = "Restarting"

// applyResult fills res with how an apply ended.
func applyResult(res Frame, problems []string, err error) Frame {
	switch {
	case errors.Is(err, configapply.ErrNoChanges):
		res.OK, res.Outcome = true, OutcomeNoChange
	case errors.Is(err, configapply.ErrWouldRestart):
		res.Outcome, res.Problems = "Rejected", []string{RestartRefusedProblem}
	case errors.Is(err, configapply.ErrStale):
		res.Outcome, res.Problems = "Rejected", []string{StaleProblem}
	case err != nil:
		res.Error = err.Error()
	case len(problems) > 0:
		res.Outcome, res.Problems = "Rejected", problems
	default:
		res.OK, res.Outcome = true, "Applied"
	}
	return res
}

// apply runs the match through the applier under opts. An applier that cannot
// check them refuses: applying unchecked is what they exist to prevent.
func (c *Client) apply(ctx context.Context, m servercfg.Match, opts configapply.ApplyOptions) ([]string, error) {
	if opts == (configapply.ApplyOptions{}) {
		return c.Applier.Apply(ctx, m)
	}
	v, ok := c.Applier.(VersionedApplier)
	if !ok {
		return nil, errors.New("this hostd cannot check the config version; update hostd")
	}
	return v.ApplyWith(ctx, m, opts)
}

// timeoutWriter bounds a write on a stream that has no deadlines: if the write
// is still blocked after d, the stream is closed, which unblocks it.
type timeoutWriter struct {
	w io.Writer
	c io.Closer
	d time.Duration
}

func (t timeoutWriter) Write(p []byte) (int, error) {
	timer := time.AfterFunc(t.d, func() { _ = t.c.Close() })
	defer timer.Stop()
	return t.w.Write(p)
}
