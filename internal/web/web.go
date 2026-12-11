// Package web serves the local admin screen for one supervised server: its
// lifecycle status and the Start, Stop and Retry commands.
//
// The screen has no login, so it trusts only the local machine. It listens on
// loopback, answers only requests addressed to a loopback host (DNS
// rebinding), and accepts a command only from its own page: same-origin fetch
// metadata or Origin, plus a per-process form token (CSRF).
package web

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"html/template"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
)

// Lifecycle is the supervisor the screen reads and commands.
type Lifecycle interface {
	Status() lifecycle.Snapshot
	Start(context.Context) (lifecycle.Outcome, error)
	Stop(context.Context) (lifecycle.Outcome, error)
	Retry(context.Context) (lifecycle.Outcome, error)
}

// Options describe the server being supervised. Log defaults to discarding.
type Options struct {
	Name       string // shown as the screen title
	Executable string
	Log        *slog.Logger
}

//go:embed templates static
var assets embed.FS

var page = template.Must(template.New("index.html").Funcs(template.FuncMap{
	"clock":   func(t time.Time) string { return t.UTC().Format("15:04:05") },
	"iso":     func(t time.Time) string { return t.UTC().Format(time.RFC3339) },
	"seconds": func(d time.Duration) int64 { return int64(d / time.Second) },
}).ParseFS(assets, "templates/index.html"))

const csp = "default-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

type handler struct {
	sup   Lifecycle
	opts  Options
	token string
	mux   *http.ServeMux
}

// NewHandler returns the admin screen. Its form token is random per call, so
// pages served before a restart can no longer send commands.
func NewHandler(sup Lifecycle, opts Options) http.Handler {
	if opts.Log == nil {
		opts.Log = slog.New(slog.DiscardHandler)
	}
	h := &handler{sup: sup, opts: opts, token: rand.Text(), mux: http.NewServeMux()}
	static, err := fs.Sub(assets, "static")
	if err != nil {
		panic(err) // the embedded tree is fixed at build time
	}
	h.mux.HandleFunc("GET /{$}", h.page)
	h.mux.HandleFunc("GET /api/status", h.status)
	h.mux.HandleFunc("POST /actions/{action}", h.action)
	h.mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
	return h
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	hd := w.Header()
	hd.Set("Content-Security-Policy", csp)
	hd.Set("X-Frame-Options", "DENY")
	hd.Set("Referrer-Policy", "no-referrer")
	hd.Set("X-Content-Type-Options", "nosniff")
	if !loopbackHost(r.Host) {
		h.reject(w, r, http.StatusMisdirectedRequest, "host is not loopback")
		return
	}
	h.mux.ServeHTTP(w, r)
}

func (h *handler) reject(w http.ResponseWriter, r *http.Request, code int, why string) {
	h.opts.Log.Warn("web request rejected", "method", r.Method, "path", r.URL.Path, "host", r.Host, "origin", r.Header.Get("Origin"), "reason", why)
	http.Error(w, http.StatusText(code)+": "+why, code)
}

func (h *handler) page(w http.ResponseWriter, r *http.Request) {
	data := struct {
		View          view
		Notice        *notice
		Name          string
		Executable    string
		Token         string
		Listen        string
		SteadyRefresh time.Duration
		ActiveRefresh time.Duration
	}{
		View:          newView(h.sup.Status(), time.Now()),
		Name:          h.opts.Name,
		Executable:    h.opts.Executable,
		Token:         h.token,
		Listen:        r.Host,
		SteadyRefresh: SteadyRefresh,
		ActiveRefresh: ActiveRefresh,
	}
	if n, ok := notices[r.URL.Query().Get("notice")]; ok {
		data.Notice = &n
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := page.Execute(w, data); err != nil {
		h.opts.Log.Error("render admin page", "error", err)
	}
}

func (h *handler) status(w http.ResponseWriter, _ *http.Request) {
	h.writeJSON(w, http.StatusOK, newView(h.sup.Status(), time.Now()))
}

func (h *handler) action(w http.ResponseWriter, r *http.Request) {
	commands := map[string]func(context.Context) (lifecycle.Outcome, error){
		"start": h.sup.Start,
		"stop":  h.sup.Stop,
		"retry": h.sup.Retry,
	}
	action := r.PathValue("action")
	command, ok := commands[action]
	if !ok {
		http.NotFound(w, r)
		return
	}
	if why := sameOrigin(r); why != "" {
		h.reject(w, r, http.StatusForbidden, why)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := r.ParseForm(); err != nil {
		h.reject(w, r, http.StatusBadRequest, "unreadable form")
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.PostForm.Get("csrf")), []byte(h.token)) != 1 {
		h.reject(w, r, http.StatusForbidden, "missing or stale form token; reload the page")
		return
	}

	key := "unavailable"
	out, err := command(r.Context())
	snap := h.sup.Status()
	if err == nil {
		key = noticeKey(action, out, snap.State)
	} else {
		h.opts.Log.Error("lifecycle command failed", "command", action, "error", err)
	}

	if !wantsJSON(r) {
		// key is always a key of the fixed notices table (noticeKey falls back
		// to one), never request input, so this cannot redirect off-site.
		http.Redirect(w, r, "/?notice="+key, http.StatusSeeOther) //nolint:gosec // G710: see above
		return
	}
	code := http.StatusOK
	if err != nil {
		code = http.StatusServiceUnavailable
	}
	h.writeJSON(w, code, struct {
		Notice notice `json:"notice"`
		Status view   `json:"status"`
	}{notices[key], newView(snap, time.Now())})
}

func (h *handler) writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		h.opts.Log.Warn("write json response", "error", err)
	}
}

func wantsJSON(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept"), "application/json")
}

// sameOrigin reports why r may not come from this site's own page, or "" when
// it does. Fetch metadata wins when present; otherwise Origin must match Host.
func sameOrigin(r *http.Request) string {
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" {
		if site != "same-origin" {
			return "cross-site request (Sec-Fetch-Site: " + site + ")"
		}
		return ""
	}
	if r.Header.Get("Origin") != "http://"+r.Host {
		return "missing or foreign Origin"
	}
	return ""
}

// loopbackHost reports whether a Host header names this machine's loopback
// interface, with or without a port.
func loopbackHost(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(strings.TrimSuffix(strings.TrimPrefix(host, "["), "]"))
	return ip != nil && ip.IsLoopback()
}

// ValidateListenAddr accepts only a loopback host and a numeric port, so the
// unauthenticated screen is never reachable from another machine.
func ValidateListenAddr(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		return &listenError{addr, "port must be a number from 0 to 65535"}
	}
	if !loopbackHost(host) {
		return &listenError{addr, "host must be loopback (127.0.0.1, ::1 or localhost); the admin screen has no login"}
	}
	return nil
}

type listenError struct{ addr, why string }

func (e *listenError) Error() string { return "listen address " + strconv.Quote(e.addr) + ": " + e.why }
