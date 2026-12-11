package main

import (
	"context"
	"io"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
)

const maxInviteLine = 4 << 10

type serverInvite struct {
	URL string
	At  time.Time
}

type inviteHolder struct {
	mu     sync.RWMutex
	latest serverInvite
	OnSet  func(serverInvite)
}

func (h *inviteHolder) Set(rawURL string) {
	h.mu.Lock()
	notify := h.latest.URL == "" && rawURL != ""
	h.latest = serverInvite{URL: rawURL, At: time.Now()}
	invite := h.latest
	onSet := h.OnSet
	h.mu.Unlock()
	if notify && onSet != nil {
		onSet(invite)
	}
}

func (h *inviteHolder) Get() (serverInvite, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.latest, h.latest.URL != ""
}

func (h *inviteHolder) Clear() {
	h.mu.Lock()
	h.latest = serverInvite{}
	h.mu.Unlock()
}

type inviteWriter struct {
	mu      sync.Mutex
	dst     io.Writer
	holder  *inviteHolder
	buf     []byte
	discard bool
}

func newInviteWriter(dst io.Writer, holder *inviteHolder) *inviteWriter {
	return &inviteWriter{dst: dst, holder: holder}
}

func (w *inviteWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n, err := w.dst.Write(p)
	if n > 0 {
		w.consume(p[:n])
	}
	if err == nil && n != len(p) {
		err = io.ErrShortWrite
	}
	return n, err
}

func (w *inviteWriter) consume(p []byte) {
	for _, b := range p {
		if w.discard {
			if b == '\n' {
				w.discard = false
				w.buf = w.buf[:0]
			}
			continue
		}
		if b == '\n' {
			w.captureLine(w.buf)
			w.buf = w.buf[:0]
			continue
		}
		if len(w.buf) == maxInviteLine {
			w.discard = true
			w.buf = w.buf[:0]
			continue
		}
		w.buf = append(w.buf, b)
	}
}

var (
	ansiCSI = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]`)
	ansiOSC = regexp.MustCompile(`\x1b\][^\x07]*(?:\x07|\x1b\\)`)
)

func (w *inviteWriter) captureLine(line []byte) {
	clean := ansiOSC.ReplaceAll(line, nil)
	clean = ansiCSI.ReplaceAll(clean, nil)
	_, after, ok := strings.Cut(string(clean), "Server invite link:")
	if !ok {
		return
	}
	fields := strings.Fields(after)
	if len(fields) == 0 {
		return
	}
	u, err := url.Parse(fields[0])
	if err != nil || u.Scheme != "https" || u.Host != "acstuff.ru" || u.User != nil {
		return
	}
	w.holder.Set(u.String())
}

type inviteAdapter struct {
	lifecycle.Adapter
	holder *inviteHolder
}

func (a inviteAdapter) Launch(ctx context.Context) (lifecycle.Handle, error) {
	a.holder.Clear()
	return a.Adapter.Launch(ctx)
}

var _ lifecycle.Adapter = inviteAdapter{}
