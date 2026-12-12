// Package agents is appd's side of the agent channel: it mints and verifies
// per-VM credentials, accepts the connections hostd opens, tracks each VM's
// last reported state, and sends commands down. appd never connects out.
//
// TLS: the credential is a bearer secret, so the endpoint refuses connections
// that did not arrive over TLS unless Options.AllowInsecure is set for local
// development. appd terminates TLS itself with -tls-cert and -tls-key; a
// proxy that terminates TLS is not supported yet, because the endpoint cannot
// tell a proxied connection from a plain one.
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
	"strings"
	"sync"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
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
	// Heartbeat is how often hostd is expected to report. A VM silent for
	// StaleAfter is Unknown and its connection is closed.
	Heartbeat  time.Duration
	StaleAfter time.Duration // default: three heartbeats
	// Revalidate is how often a live connection's credential is checked
	// again, so a revoked VM is cut off without waiting for a reconnect.
	Revalidate time.Duration
	Now        func() time.Time
	Log        *slog.Logger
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
}

// Service accepts agent connections.
type Service struct {
	st  Store
	opt Options

	mu       sync.Mutex
	sessions map[string]*session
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
	return &Service{st: st, opt: o, sessions: map[string]*session{}}
}

// Handler serves the agent endpoint at agent.Path.
func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+agent.Path, s.connect)
	return mux
}

// Close ends every live connection.
func (s *Service) Close() {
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
	return s.command(ctx, id, action, nil)
}

// Apply sends a match to the VM's hostd to validate and apply through its
// config application path.
func (s *Service) Apply(ctx context.Context, id string, match servercfg.Match) (Result, error) {
	if err := agent.ValidateMatch(match); err != nil {
		return Result{}, fmt.Errorf("%w: %w", ErrBadMatch, err)
	}
	return s.command(ctx, id, agent.ActionApply, &match)
}

func (s *Service) command(ctx context.Context, id, action string, match *servercfg.Match) (Result, error) {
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
	return sess.send(ctx, action, match)
}

func (s *Service) connect(w http.ResponseWriter, r *http.Request) {
	if r.TLS == nil && !s.opt.AllowInsecure {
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
	sess.readLoop()
}

func newCommandID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
