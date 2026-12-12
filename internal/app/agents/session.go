package agents

import (
	"context"
	"net"
	"sync"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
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
	pending map[string]chan agent.Frame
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

// readLoop handles frames until the connection ends. Every read has a
// deadline of StaleAfter, so a silent peer is dropped rather than waited on.
func (s *session) readLoop() {
	for {
		_ = s.conn.SetReadDeadline(time.Now().Add(s.svc.opt.StaleAfter))
		f, err := s.codec.Read()
		if err != nil {
			s.svc.opt.Log.Info("agent channel closed", "agent", s.id, "error", err)
			return
		}
		switch f.Type {
		case agent.TypeHeartbeat:
			s.touch("")
			if s.codec.Write(agent.Frame{Type: agent.TypeAck}) != nil {
				return
			}
		case agent.TypeStatus:
			s.touch(f.State)
		case agent.TypeResult:
			s.deliver(f)
		}
	}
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

func (s *session) send(ctx context.Context, action string) (Result, error) {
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
	if err := s.codec.Write(agent.Frame{Type: agent.TypeCommand, ID: id, Action: action}); err != nil {
		forget()
		return Result{}, err
	}
	select {
	case f := <-ch:
		return Result{OK: f.OK, Outcome: f.Outcome, Error: f.Error}, nil
	case <-ctx.Done():
		forget()
		return Result{}, ctx.Err()
	case <-s.done:
		forget()
		return Result{}, ErrNotConnected
	}
}

// revalidate drops the connection once its credential is revoked.
func (s *session) revalidate(ctx context.Context) {
	t := time.NewTicker(s.svc.opt.Revalidate)
	defer t.Stop()
	for {
		select {
		case <-s.done:
			return
		case <-t.C:
			a, err := s.svc.st.AgentByID(ctx, s.id)
			if err == nil && a.Revoked {
				s.svc.opt.Log.Info("agent credential revoked; closing", "agent", s.id)
				s.close()
				return
			}
		}
	}
}
