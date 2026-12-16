package agents

import "github.com/zerosoul13/asetto-corsa-hosting/internal/agent"

// acceptSession keeps the session a status frame names. Like the player
// count, hostd sends it with every status while Running, so a frame without
// one makes it unknown. A name appd does not know is unknown too.
func (s *session) acceptSession(f agent.Frame) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.current = ""
	if s.state != "Running" {
		return
	}
	switch f.Session {
	case agent.SessionPractice, agent.SessionQualify, agent.SessionRace:
		s.current = f.Session
	}
}

// CurrentSession returns the session the server reported it is running, one
// of agent.SessionPractice, agent.SessionQualify and agent.SessionRace, and
// false when that is unknown: never reported (an older hostd), the server is
// not Running, or the VM is not connected or its heartbeats stopped.
func (s *Service) CurrentSession(id string) (string, bool) {
	sess := s.session(id)
	if sess == nil {
		return "", false
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if sess.current == "" || !s.live(sess) {
		return "", false
	}
	return sess.current, true
}
