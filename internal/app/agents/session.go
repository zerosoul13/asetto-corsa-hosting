package agents

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

// deadlineWriter bounds every write so a peer that stops reading cannot hold
// a goroutine.
type deadlineWriter struct{ c net.Conn }

func (w deadlineWriter) Write(p []byte) (int, error) {
	_ = w.c.SetWriteDeadline(time.Now().Add(writeTimeout))
	return w.c.Write(p)
}

// session is one live connection from one VM. The VM's identity is id, taken
// from its verified credential; nothing the peer sends can change it.
type session struct {
	id    string
	conn  net.Conn
	svc   *Service
	codec *agent.Codec

	done chan struct{}
	once sync.Once

	mu      sync.Mutex
	state   string
	seen    time.Time
	join    *JoinInfo    // the latest join frame; dropped when the server leaves Running
	players *Players     // the latest player count; dropped when the server leaves Running or stops reporting it
	lastPos *seenPlayers // the last count above zero, kept for PlayersGrace after the count goes unknown
	current string       // the session the server runs, "" when unknown or not Running
	config  *ConfigInfo  // the latest config frame; dropped with the connection
	pending map[string]chan agent.Frame

	// Touched only by the read loop.
	inv  *assembly // the inventory batch being received
	junk int       // frames in a row that were garbled or of an unknown type
}

func (s *session) close() {
	s.once.Do(func() {
		close(s.done)
		_ = s.conn.Close()
	})
}

func (s *session) snapshot() (string, time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state, s.seen
}

// welcome tells hostd appd's public URL, when appd has one, and reports
// whether the connection stays.
func (s *session) welcome() bool {
	public := strings.TrimRight(s.svc.opt.PublicURL, "/")
	if public == "" {
		return true
	}
	if err := s.codec.Write(agent.Frame{Type: agent.TypeWelcome, PublicURL: public}); err != nil {
		s.svc.opt.Log.Info("agent welcome not sent; closing", "agent", s.id, "error", err)
		return false
	}
	return true
}

// maxJunkFrames is how many garbled or unknown frames in a row are skipped
// before the connection is dropped. A newer hostd may send types this appd
// does not know; a peer that sends only junk is not worth keeping.
const maxJunkFrames = 16

// readLoop handles frames until the connection ends. Every read has a
// deadline of StaleAfter, so a silent peer is dropped rather than waited on.
func (s *session) readLoop() {
	defer func() { s.inv = nil }() // a disconnect discards a half-received batch
	for {
		_ = s.conn.SetReadDeadline(time.Now().Add(s.svc.opt.StaleAfter))
		f, err := s.codec.Read()
		if errors.Is(err, agent.ErrBadFrame) {
			if !s.skip("agent sent a bad frame", err) {
				return
			}
			continue
		}
		if err != nil {
			s.svc.opt.Log.Info("agent channel closed", "agent", s.id, "error", err)
			return
		}
		if !s.handle(f) {
			return
		}
	}
}

// skip logs one ignored frame and reports whether the connection stays.
func (s *session) skip(msg string, err error) bool {
	s.junk++
	s.svc.opt.Log.Warn(msg, "agent", s.id, "error", err, "consecutive", s.junk)
	return s.junk <= maxJunkFrames
}

// handle acts on one frame and reports whether the connection stays.
func (s *session) handle(f agent.Frame) bool {
	switch f.Type {
	case agent.TypeHeartbeat:
		s.junk = 0
		s.touch("")
		return s.codec.Write(agent.Frame{Type: agent.TypeAck}) == nil
	case agent.TypeStatus:
		s.junk = 0
		s.touch(f.State)
		s.acceptPlayers(f)
		s.acceptSession(f)
	case agent.TypeResult:
		s.junk = 0
		s.deliver(f)
	case agent.TypeInventory:
		s.junk = 0
		s.acceptInventory(f)
	case agent.TypeJoin:
		s.junk = 0
		s.acceptJoin(f)
	case agent.TypeConfig:
		s.junk = 0
		s.acceptConfig(f)
	default:
		return s.skip("agent sent an unknown frame type; ignoring", errors.New(agent.ClipString(f.Type)))
	}
	return true
}

// touch records a sign of life, and the state if one was reported. Only the
// five lifecycle names are accepted; anything else shows as Unknown.
func (s *session) touch(state string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seen = s.svc.opt.Now()
	if state == "" {
		return
	}
	switch state {
	case "Stopped", "Starting", "Running", "Stopping", "Failed":
		s.state = state
	default:
		s.state = ""
	}
	if s.state != "Running" {
		s.join = nil // players cannot join a server that is not running
		s.players, s.lastPos = nil, nil
	}
}

func (s *session) deliver(f agent.Frame) {
	s.mu.Lock()
	ch := s.pending[f.ID]
	delete(s.pending, f.ID)
	s.mu.Unlock()
	if ch != nil {
		ch <- f
	}
}

func (s *session) send(ctx context.Context, action string, match *servercfg.Match, base string, allow *bool, track, layout string) (Result, error) {
	id, ch := newCommandID(), make(chan agent.Frame, 1)
	s.mu.Lock()
	if len(s.pending) >= maxPending {
		s.mu.Unlock()
		return Result{}, ErrBusy
	}
	s.pending[id] = ch
	s.mu.Unlock()
	forget := func() {
		s.mu.Lock()
		delete(s.pending, id)
		s.mu.Unlock()
	}
	if err := s.codec.Write(agent.Frame{Type: agent.TypeCommand, ID: id, Action: action, Match: match, BaseVersion: base, AllowRestart: allow, Track: track, Layout: layout}); err != nil {
		forget() // a frame cut short never decodes on hostd, so nothing ran
		return Result{}, fmt.Errorf("%w: %w", ErrNotConnected, err)
	}
	select {
	case f := <-ch:
		return Result{OK: f.OK, Outcome: f.Outcome, Error: f.Error, Problems: f.Problems}, nil
	case <-ctx.Done():
		forget()
		return Result{}, fmt.Errorf("%w: %w", ErrOutcomeUnknown, ctx.Err())
	case <-s.done:
		forget()
		return Result{}, ErrOutcomeUnknown
	}
}

// maxRevalidateErrors is how many lookups in a row may fail before the
// connection is dropped: a flaky database should not cut off a healthy VM, but
// it should not keep a revoked one alive either.
const maxRevalidateErrors = 3

// revalidate drops the connection once its credential is revoked or gone.
func (s *session) revalidate(ctx context.Context) {
	t := time.NewTicker(s.svc.opt.Revalidate)
	defer t.Stop()
	failures := 0
	for {
		select {
		case <-s.done:
			return
		case <-t.C:
		}
		a, err := s.svc.st.AgentByID(ctx, s.id)
		switch {
		case errors.Is(err, store.ErrNotFound) || (err == nil && a.Revoked):
			s.svc.opt.Log.Info("agent credential revoked or removed; closing", "agent", s.id)
			s.close()
			return
		case err != nil:
			failures++
			s.svc.opt.Log.Warn("agent credential recheck failed", "agent", s.id, "error", err, "consecutive", failures)
			if failures >= maxRevalidateErrors {
				s.close()
				return
			}
		default:
			failures = 0
		}
	}
}
