package main

import (
	"io"
	"strings"
	"sync"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/web"
)

// keptServerErrors is how many error lines the screen shows, newest first.
const keptServerErrors = 5

// maxErrorLine bounds one kept line, in runes.
const maxErrorLine = 300

// serverErrors keeps the last error lines the game server wrote, for the
// admin screen. It holds them in memory only, so they clear when hostd
// restarts.
type serverErrors struct {
	mu    sync.Mutex
	lines []web.LogLine // oldest first
	now   func() time.Time
}

func newServerErrors() *serverErrors {
	return &serverErrors{now: time.Now}
}

// Recent returns the kept lines, newest first.
func (e *serverErrors) Recent() []web.LogLine {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]web.LogLine, len(e.lines))
	for i, l := range e.lines {
		out[len(e.lines)-1-i] = l
	}
	return out
}

func (e *serverErrors) add(text string) {
	if r := []rune(text); len(r) > maxErrorLine {
		text = string(r[:maxErrorLine]) + "…"
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.lines = append(e.lines, web.LogLine{At: e.now(), Text: text})
	if len(e.lines) > keptServerErrors {
		e.lines = e.lines[len(e.lines)-keptServerErrors:]
	}
}

// writer returns a writer that passes everything to dst and keeps the error
// lines. With all, every line counts as an error (the server's stderr);
// otherwise only lines AssettoServer logs at error or fatal level.
func (e *serverErrors) writer(dst io.Writer, all bool) io.Writer {
	return &errorScanner{dst: dst, errs: e, all: all}
}

type errorScanner struct {
	mu      sync.Mutex
	dst     io.Writer
	errs    *serverErrors
	all     bool
	buf     []byte
	discard bool // the current line grew past maxInviteLine; skip to its end
}

func (s *errorScanner) Write(p []byte) (int, error) {
	n, err := s.dst.Write(p)
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, b := range p[:n] {
		switch {
		case b == '\n':
			if !s.discard {
				s.line(string(s.buf))
			}
			s.buf, s.discard = s.buf[:0], false
		case s.discard:
		case len(s.buf) == maxInviteLine:
			s.buf, s.discard = s.buf[:0], true
		default:
			s.buf = append(s.buf, b)
		}
	}
	return n, err
}

func (s *errorScanner) line(raw string) {
	clean := ansiCSI.ReplaceAllString(ansiOSC.ReplaceAllString(raw, ""), "")
	clean = strings.TrimSpace(clean)
	if clean == "" || (!s.all && !isErrorLine(clean)) {
		return
	}
	s.errs.add(clean)
}

// isErrorLine reports whether an AssettoServer console line was logged at
// error or fatal level. Its Serilog template starts "[HH:mm:ss LVL] ".
func isErrorLine(line string) bool {
	head, _, ok := strings.Cut(line, "]")
	if !ok || !strings.HasPrefix(head, "[") {
		return false
	}
	return strings.HasSuffix(head, " ERR") || strings.HasSuffix(head, " FTL")
}
