// Package agents is appd's side of the agent channel: it mints and verifies
// per-VM credentials, accepts the connections hostd opens, tracks each VM's
// last reported state, and sends commands down. appd never connects out.
//
// Transport: the credential is a bearer secret, so the endpoint accepts a
// connection only when it is protected. That means TLS terminated by appd
// (-tls-cert and -tls-key), a proxy listed in Options.TrustedProxies that
// sends X-Forwarded-Proto: https, or plain HTTP whose local and remote
// addresses are both tailnet addresses (WireGuard encrypts it).
// Options.AllowInsecure accepts anything, for local development.
package agents

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/tailnet"
)

// Unknown is the state shown for a VM that is not reporting.
const Unknown = "Unknown"

const (
	defaultHeartbeat  = 15 * time.Second
	defaultRevalidate = 30 * time.Second
	writeTimeout      = 10 * time.Second
	maxPending        = 16
)

var (
	// ErrNotConnected means the VM has no live channel, so there is nobody to command.
	ErrNotConnected = errors.New("agents: vm is not connected")
	// ErrOutcomeUnknown means a command was sent but no result came back; it may have run.
	ErrOutcomeUnknown = errors.New("agents: command sent but no result; it may have run")
	// ErrBadAction means the action is not one the protocol carries.
	ErrBadAction = errors.New("agents: unknown action")
	// ErrBadMatch means the match is outside the bounds the channel carries.
	ErrBadMatch = errors.New("agents: match outside channel bounds")
	// ErrBusy means too many commands are already waiting on that VM.
	ErrBusy = errors.New("agents: too many commands in flight")
	// ErrRevoked means the VM's credential was revoked or removed; appd
	// refused the command and closed the VM's channel.
	ErrRevoked = errors.New("agents: vm credential is revoked")
	// ErrLiveOff means the VM's hostd does not offer live controls, or not
	// the command asked for: it reported none, or said why they are off.
	ErrLiveOff = errors.New("agents: live controls are not offered")
	// ErrPlayerChanged means a kick or ban named a player the server's last
	// player list does not have in that car slot: they left, or the slot
	// changed hands since the person confirmed.
	ErrPlayerChanged = errors.New("agents: the car slot no longer holds that player")
)

// Store is the credential storage the service needs; *store.Store satisfies it.
type Store interface {
	CreateAgent(ctx context.Context, a store.Agent) error
	AgentByID(ctx context.Context, id string) (store.Agent, error)
	RevokeAgent(ctx context.Context, id string, at time.Time) error
}

// Options tunes a Service. Zero values pick the defaults.
type Options struct {
	// AllowInsecure accepts connections that did not arrive over TLS. For
	// local development and tests only.
	AllowInsecure bool
	// TrustedProxies are the peers allowed to terminate TLS for appd. A plain
	// request is accepted when its direct peer (never X-Forwarded-For) is in
	// one of these prefixes and it carries X-Forwarded-Proto: https.
	TrustedProxies []netip.Prefix
	// Heartbeat is how often hostd is expected to report. A VM silent for
	// StaleAfter is Unknown and its connection is closed.
	Heartbeat  time.Duration
	StaleAfter time.Duration // default: three heartbeats
	// Revalidate is how often a live connection's credential is checked
	// again, so a revoked VM is cut off without waiting for a reconnect.
	Revalidate time.Duration
	// PairTTL is how long a pairing code is valid (default 10 minutes).
	PairTTL time.Duration
	// PairPerIP and PairGlobal cap concurrent pending pairings per source
	// address and in total (defaults 4 and 64).
	PairPerIP, PairGlobal int
	Now                   func() time.Time
	Log                   *slog.Logger
	// OnConfig, when set, is called with every config the VM reports that
	// passed validation, on the connection's own goroutine. It must be quick
	// and must not keep cfg's slices.
	OnConfig func(agentID string, cfg agent.Config)
	// PublicURL is appd's -public-url. When set, every new connection gets a
	// welcome frame carrying it, so hostd links people to the address the
	// portal accepts sign-ins on rather than the one hostd dials.
	PublicURL string
}

// View is what appd knows about one VM right now.
type View struct {
	State    string // a lifecycle state name, or Unknown
	LastSeen time.Time
}

// Result is hostd's answer to a command.
type Result struct {
	OK       bool
	Outcome  string
	Error    string
	Problems []string
	// Reply is the game server's answer to a live command, such as "Time has
	// been set.". It may be empty: say answers nothing.
	Reply string
}

// Service accepts agent connections.
type Service struct {
	st  Store
	opt Options

	mu          sync.Mutex
	sessions    map[string]*session
	inventories map[string]Inventory
	pairs       *pairRegistry
}

// New returns a Service.
func New(st Store, o Options) *Service {
	if o.Heartbeat <= 0 {
		o.Heartbeat = defaultHeartbeat
	}
	if o.StaleAfter <= 0 {
		o.StaleAfter = 3 * o.Heartbeat
	}
	if o.Revalidate <= 0 {
		o.Revalidate = defaultRevalidate
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	return &Service{st: st, opt: o, sessions: map[string]*session{}, inventories: map[string]Inventory{}, pairs: newPairRegistry(o)}
}

// Transports names the ways the agent channel accepts a connection, for the
// startup log. Plain HTTP between two tailnet addresses is always among them.
func (s *Service) Transports() []string {
	t := []string{"tls", "tailnet"}
	if len(s.opt.TrustedProxies) > 0 {
		t = append(t, "trusted-proxy")
	}
	if s.opt.AllowInsecure {
		t = append(t, "insecure-http")
	}
	return t
}

// transportAllowed reports whether the credential may cross this connection.
// It accepts, in turn: TLS terminated by appd, a trusted proxy that says it
// terminated TLS, a connection whose both ends are tailnet addresses (which
// WireGuard encrypts), and -agent-insecure-http.
func (s *Service) transportAllowed(r *http.Request) bool {
	if r.TLS != nil || s.opt.AllowInsecure {
		return true
	}
	remote, ok := peerAddr(r.RemoteAddr)
	if !ok {
		return false
	}
	if s.viaTrustedProxy(r, remote) {
		return true
	}
	local, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if !ok || local == nil {
		return false
	}
	la, ok := peerAddr(local.String())
	return ok && tailnet.Contains(la) && tailnet.Contains(remote)
}

// viaTrustedProxy trusts X-Forwarded-Proto only from a configured peer. The
// peer is the TCP remote address, so X-Forwarded-For cannot influence it.
func (s *Service) viaTrustedProxy(r *http.Request, remote netip.Addr) bool {
	if !strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https") {
		return false
	}
	for _, p := range s.opt.TrustedProxies {
		if p.Contains(remote) {
			return true
		}
	}
	return false
}

// peerAddr parses "host:port" into an address, IPv4-mapped IPv6 unmapped.
func peerAddr(hostport string) (netip.Addr, bool) {
	ap, err := netip.ParseAddrPort(hostport)
	if err != nil {
		return netip.Addr{}, false
	}
	return ap.Addr().Unmap().WithZone(""), true
}

// Handler serves the agent endpoint at agent.Path.
func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+agent.Path, s.connect)
	mux.HandleFunc("GET "+agent.PairPath, s.pair)
	return mux
}

// Close ends every live connection and every waiting pairing.
func (s *Service) Close() {
	s.pairs.closeAll()
	s.mu.Lock()
	live := make([]*session, 0, len(s.sessions))
	for _, sess := range s.sessions {
		live = append(live, sess)
	}
	s.mu.Unlock()
	for _, sess := range live {
		sess.close()
	}
}

// View reports the VM's last status, or Unknown if it is not connected or its
// heartbeats stopped. It never returns the last known state of a silent VM.
func (s *Service) View(id string) View {
	s.mu.Lock()
	sess := s.sessions[id]
	s.mu.Unlock()
	if sess == nil {
		return View{State: Unknown}
	}
	state, seen := sess.snapshot()
	if state == "" || s.opt.Now().Sub(seen) > s.opt.StaleAfter {
		return View{State: Unknown, LastSeen: seen}
	}
	return View{State: state, LastSeen: seen}
}

// Connected reports whether the VM holds a live channel right now.
func (s *Service) Connected(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessions[id] != nil
}

// Send runs an action on the VM's hostd and waits for its answer. hostd puts
// the command through its lifecycle supervisor like a local one.
func (s *Service) Send(ctx context.Context, id, action string) (Result, error) {
	if action != agent.ActionStart && action != agent.ActionStop {
		return Result{}, ErrBadAction
	}
	return s.command(ctx, id, agent.Frame{Action: action})
}

// RaceControl asks the VM's hostd to restart its running server into another
// session: agent.ActionRaceNow (straight into the race, or the race again) or
// agent.ActionPractice (back to the first session). Both restart, so the caller
// must have passed RestartCheck; the frame says the restart is allowed.
func (s *Service) RaceControl(ctx context.Context, id, action string) (Result, error) {
	if action != agent.ActionRaceNow && action != agent.ActionPractice {
		return Result{}, ErrBadAction
	}
	allow := true
	return s.command(ctx, id, agent.Frame{Action: action, AllowRestart: &allow})
}

// CopyAI asks the VM's hostd to copy the AI line of one layout from the game
// install into the server's content folder. Track and Layout name it; an empty
// layout means a single-layout track.
func (s *Service) CopyAI(ctx context.Context, id, track, layout string) (Result, error) {
	if !agent.PlainName(track) || (layout != "" && !agent.PlainName(layout)) {
		return Result{}, fmt.Errorf("%w: invalid track or layout", ErrBadAction)
	}
	return s.command(ctx, id, agent.Frame{Action: agent.ActionCopyAI, Track: track, Layout: layout})
}

// Apply sends a match to the VM's hostd to validate and apply through its
// config application path.
func (s *Service) Apply(ctx context.Context, id string, match servercfg.Match) (Result, error) {
	return s.ApplyIfVersion(ctx, id, match, "", true)
}

// ApplyIfVersion is Apply with the config version the caller read. hostd
// refuses with a stale problem when its files no longer have that version. An
// empty base applies unconditionally. allowRestart is sent on every apply: when
// false, hostd refuses, under its own lock, an apply that would restart a
// running server, so a server that started after the caller looked is not
// dropped without a confirmation.
func (s *Service) ApplyIfVersion(ctx context.Context, id string, match servercfg.Match, base string, allowRestart bool) (Result, error) {
	if len(base) > agent.MaxVersionBytes {
		return Result{}, fmt.Errorf("%w: base version too long", ErrBadMatch)
	}
	if err := agent.ValidateMatch(match); err != nil {
		return Result{}, fmt.Errorf("%w: %w", ErrBadMatch, err)
	}
	return s.command(ctx, id, agent.Frame{Action: agent.ActionApply, Match: &match, BaseVersion: base, AllowRestart: &allowRestart})
}

// LiveCommand runs one live admin command on the VM's running game server:
// settime, setweather, say, kick or ban, with typed arguments. It is checked
// here, before it is sent, and again by hostd. It is sent only when the config
// hostd last reported offers live controls with that command; a setweather id
// must be one of the weathers it listed, and a kick or ban must name the
// player the last player list has in that slot. The result's Reply is the
// server's answer.
func (s *Service) LiveCommand(ctx context.Context, id string, c agent.LiveCommand) (Result, error) {
	if _, err := c.RCON(); err != nil {
		return Result{}, fmt.Errorf("%w: %w", ErrBadAction, err)
	}
	live, ok := s.Live(id)
	if !ok {
		return Result{}, ErrNotConnected
	}
	if !live.Offers(c.Command) {
		return Result{}, ErrLiveOff
	}
	if c.Command == agent.LiveSetWeather {
		if _, ok := live.Weather(*c.Weather); !ok {
			return Result{}, fmt.Errorf("%w: weather %d is not configured on the server", ErrBadAction, *c.Weather)
		}
	}
	if c.Command == agent.LiveKick || c.Command == agent.LiveBan {
		roster, ok := s.Roster(id)
		if p, found := roster.Player(*c.Slot); !ok || !found || p.Name != c.Name {
			return Result{}, ErrPlayerChanged
		}
	}
	return s.command(ctx, id, agent.Frame{Action: agent.ActionLive, Live: &c})
}

// command sends f, a command frame without its type and id, to the VM.
func (s *Service) command(ctx context.Context, id string, f agent.Frame) (Result, error) {
	s.mu.Lock()
	sess := s.sessions[id]
	s.mu.Unlock()
	if sess == nil {
		return Result{}, ErrNotConnected
	}
	// The 30 s recheck bounds how long a revoked VM stays connected, but a
	// command must never wait for it: re-read the credential first, and fail
	// closed if it cannot be read.
	a, err := s.st.AgentByID(ctx, id)
	switch {
	case errors.Is(err, store.ErrNotFound) || (err == nil && a.Revoked):
		s.opt.Log.Info("command refused: agent credential revoked or removed; closing", "agent", id)
		s.mu.Lock()
		if s.sessions[id] == sess {
			delete(s.sessions, id) // gone now, not when the read loop notices
		}
		s.mu.Unlock()
		sess.close()
		return Result{}, ErrRevoked
	case err != nil:
		return Result{}, fmt.Errorf("agents: check credential before command: %w", err)
	}
	return sess.send(ctx, f)
}

func (s *Service) connect(w http.ResponseWriter, r *http.Request) {
	if !s.transportAllowed(r) {
		http.Error(w, "TLS required", http.StatusForbidden)
		return
	}
	if !strings.EqualFold(r.Header.Get("Upgrade"), agent.Protocol) {
		http.Error(w, "upgrade to "+agent.Protocol+" required", http.StatusBadRequest)
		return
	}
	credential, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	id, valid := "", false
	if ok {
		id, valid = verify(r.Context(), s.st, credential)
	}
	if !valid {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "cannot upgrade", http.StatusInternalServerError)
		return
	}
	conn, buf, err := hj.Hijack()
	if err != nil {
		s.opt.Log.Warn("agent hijack failed", "error", err)
		return
	}
	_ = conn.SetWriteDeadline(time.Now().Add(writeTimeout))
	_, err = conn.Write([]byte("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " + agent.Protocol + "\r\n\r\n"))
	if err != nil {
		_ = conn.Close()
		return
	}
	s.serveSession(r.Context(), id, conn, buf.Reader)
}

func (s *Service) serveSession(ctx context.Context, id string, conn net.Conn, r *bufio.Reader) {
	sess := &session{
		id: id, conn: conn, svc: s, done: make(chan struct{}),
		codec:   agent.NewCodec(r, deadlineWriter{conn}),
		pending: map[string]chan agent.Frame{},
	}
	s.mu.Lock()
	prev := s.sessions[id]
	s.sessions[id] = sess
	s.mu.Unlock()
	if prev != nil {
		// One channel per VM: the newest wins. Two hostds sharing a credential
		// show up here as a stream of these warnings.
		s.opt.Log.Warn("agent connection superseded", "agent", id)
		prev.close()
	}
	s.opt.Log.Info("agent connected", "agent", id)
	defer func() {
		sess.close()
		s.mu.Lock()
		if s.sessions[id] == sess {
			delete(s.sessions, id)
		}
		s.mu.Unlock()
		s.opt.Log.Info("agent disconnected", "agent", id)
	}()
	go sess.revalidate(ctx)
	if !sess.welcome() {
		return
	}
	sess.readLoop()
}

func newCommandID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
