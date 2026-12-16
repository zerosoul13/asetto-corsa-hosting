// Package web serves the local admin screen for one supervised server: its
// lifecycle status, the Start, Stop and Retry commands, and its observed
// network reachability.
//
// The screen has no login, so by default it trusts only the local machine. It
// listens on loopback, answers only requests addressed to a loopback host
// (DNS rebinding), and accepts a command only from its own page: same-origin
// fetch metadata or Origin, plus a per-process form token (CSRF). Operators
// may explicitly allow one Tailscale IP; requests that arrive there must carry
// the operator's admin password (Options.AdminPassword) over HTTP Basic auth.
package web

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"html/template"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/cmcontent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/content"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/reachability"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/ui"
)

// Lifecycle is the supervisor the screen reads and commands.
type Lifecycle interface {
	Status() lifecycle.Snapshot
	Start(context.Context) (lifecycle.Outcome, error)
	Stop(context.Context) (lifecycle.Outcome, error)
	Retry(context.Context) (lifecycle.Outcome, error)
}

// Reachability is the latest observed network reachability. Latest never
// blocks; CheckNow returns once a check that started after the call has
// finished, or ctx ends first.
type Reachability interface {
	Latest() reachability.Report
	CheckNow(ctx context.Context) error
}

// ContentView is one published result from the background content scan.
type ContentView struct {
	Scanning  bool              `json:"scanning"`
	Inventory content.Inventory `json:"inventory"`
	Errors    int               `json:"errors"`
	ScannedAt time.Time         `json:"scannedAt,omitzero"`
	Err       string            `json:"err,omitempty"`
}

// DownloadsView is the latest content.json generation: the decision for each
// car and the track, or Off saying why nothing was generated.
type DownloadsView struct {
	Off      string
	Items    []cmcontent.Item
	Warnings []string
	Err      string
}

// Missing lists the ids with no link: players must already have them.
func (d DownloadsView) Missing() []string {
	var ids []string
	for _, it := range d.Items {
		if it.Status == cmcontent.NoLink {
			ids = append(ids, it.ID)
		}
	}
	return ids
}

// Options describe the server being supervised. Log defaults to discarding.
// With no Reachability the screen shows Unknown and ReachabilityOff, one
// sentence saying why checks are off.
type Options struct {
	Name            string // shown as the screen title
	Executable      string
	Version         string // hostd's own version; "" reads as Unknown
	Log             *slog.Logger
	Reachability    Reachability
	ReachabilityOff string
	TailnetHost     string // exact Tailscale IP allowed by the Host-header guard
	// AdminPassword, when set, is required (HTTP Basic, any username) from every
	// request that did not arrive on a loopback Host. Basic auth is cleartext,
	// which is acceptable only because the one non-loopback listener
	// ValidateListenAddr allows is the WireGuard-encrypted Tailscale address.
	AdminPassword string
	Invite        func() (url string, ok bool)
	Content       func() ContentView
	Setup         Setup                // nil: no match form
	Downloads     func() DownloadsView // nil hides the downloads list
	Platform      func() Platform      // nil reads as not configured
	AI            AIControl            // nil hides the AI card
	// Live reports the live-controls state for its card: on with the actions
	// hostd can send, or off with the reason. nil, or an empty answer, hides the card.
	Live func() agent.LiveControls
	// Players returns the connected players and the server's slots, and false
	// while they are unknown. Session returns the session the server is
	// running, "" while unknown. ServerErrors returns the latest error lines
	// from the server's output, newest first. Each nil reads as Unknown.
	Players      func() (online, slots int, ok bool)
	Session      func() string
	ServerErrors func() []LogLine
}

// LogLine is one line the game server wrote, with when hostd read it.
type LogLine struct {
	At   time.Time
	Text string
}

//go:embed templates static
var assets embed.FS

var page = template.Must(template.New("index.html").Funcs(template.FuncMap{
	"clock":      func(t time.Time) string { return t.UTC().Format("15:04:05") },
	"iso":        func(t time.Time) string { return t.UTC().Format(time.RFC3339) },
	"seconds":    func(d time.Duration) int64 { return int64(d / time.Second) },
	"originTone": originTone,
	"orUnknown":  orUnknown,
}).ParseFS(assets, "templates/index.html"))

const csp = "default-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

type handler struct {
	sup   Lifecycle
	opts  Options
	token string
	mux   *http.ServeMux
	pass  [sha256.Size]byte // digest of opts.AdminPassword; compared in constant time
}

// NewHandler returns the admin screen. Its form token is random per call, so
// pages served before a restart can no longer send commands.
func NewHandler(sup Lifecycle, opts Options) http.Handler {
	if opts.Log == nil {
		opts.Log = slog.New(slog.DiscardHandler)
	}
	h := &handler{sup: sup, opts: opts, token: rand.Text(), mux: http.NewServeMux(), pass: sha256.Sum256([]byte(opts.AdminPassword))}
	static, err := fs.Sub(assets, "static")
	if err != nil {
		panic(err) // the embedded tree is fixed at build time
	}
	h.mux.HandleFunc("GET /{$}", h.page)
	h.mux.HandleFunc("GET /api/status", h.status)
	h.mux.HandleFunc("GET /api/content", h.content)
	h.mux.HandleFunc("GET /metrics", h.metrics)
	h.mux.HandleFunc("POST /actions/{action}", h.action)
	h.mux.HandleFunc("POST /reachability/check", h.checkReachability)
	h.mux.HandleFunc("POST /ai/copy", h.copyAI)
	h.mux.HandleFunc("GET /config", h.configPage)
	h.mux.HandleFunc("POST /config/apply", h.applyConfig)
	h.mux.HandleFunc("POST /config/restore", h.restoreConfig)
	for _, name := range ui.Sheets {
		h.mux.Handle("GET /static/"+name, ui.Handler(name))
	}
	h.mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
	return h
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	hd := w.Header()
	hd.Set("Content-Security-Policy", csp)
	hd.Set("X-Frame-Options", "DENY")
	hd.Set("Referrer-Policy", "no-referrer")
	hd.Set("X-Content-Type-Options", "nosniff")
	if !loopbackHost(r.Host) && !matchesHostIP(r.Host, h.opts.TailnetHost) {
		h.reject(w, r, http.StatusMisdirectedRequest, "host is not loopback")
		return
	}
	if !arrivedOnLoopback(r) && !h.authorized(r) {
		h.opts.Log.Warn("web request unauthorized", "method", r.Method, "path", r.URL.Path, "remote", r.RemoteAddr)
		w.Header().Set("WWW-Authenticate", `Basic realm="hostd", charset="UTF-8"`)
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	h.mux.ServeHTTP(w, r)
}

// arrivedOnLoopback reports whether the connection was accepted on a loopback
// address. It reads the listener's local address, never the Host header: a
// tailnet peer chooses its Host header, but not the address it connected to.
// An unknown local address is treated as not loopback, so the check fails
// closed.
func arrivedOnLoopback(r *http.Request) bool {
	addr, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if !ok {
		return false
	}
	host, _, err := net.SplitHostPort(addr.String())
	if err != nil {
		return false
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Unmap().IsLoopback()
}

// authorized reports whether a request that did not arrive on loopback may
// proceed: always when no password is configured, otherwise only with the
// right one. Digests keep the comparison constant-time and equal-length.
func (h *handler) authorized(r *http.Request) bool {
	if h.opts.AdminPassword == "" {
		return true
	}
	_, pass, ok := r.BasicAuth()
	if !ok {
		return false
	}
	got := sha256.Sum256([]byte(pass))
	return subtle.ConstantTimeCompare(got[:], h.pass[:]) == 1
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
		TailnetHost   string
		Protected     bool
		SteadyRefresh time.Duration
		ActiveRefresh time.Duration
		Content       ContentView
		ContentSet    bool
		ContentCounts []contentOriginCount
		SetupSet      bool
		Downloads     *DownloadsView
		AI            *aiCard
		Live          *agent.LiveControls
		Summary       summary
	}{
		View:          h.view(h.sup.Status()),
		Name:          h.opts.Name,
		Executable:    h.opts.Executable,
		Token:         h.token,
		Listen:        r.Host,
		TailnetHost:   h.opts.TailnetHost,
		Protected:     h.opts.AdminPassword != "",
		SteadyRefresh: SteadyRefresh,
		ActiveRefresh: ActiveRefresh,
		Content:       h.contentView(),
		ContentSet:    h.opts.Content != nil,
		SetupSet:      h.opts.Setup != nil,
		AI:            h.aiCard(),
	}
	if h.opts.Live != nil {
		if live := h.opts.Live(); live.Available || live.Reason != "" {
			data.Live = &live // nothing to say, nothing shown
		}
	}
	data.ContentCounts = contentCounts(data.Content.Inventory)
	data.Summary = h.summary(data.Content.Inventory)
	if h.opts.Downloads != nil {
		d := h.opts.Downloads()
		data.Downloads = &d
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
	h.writeJSON(w, http.StatusOK, h.view(h.sup.Status()))
}

func (h *handler) content(w http.ResponseWriter, _ *http.Request) {
	h.writeJSON(w, http.StatusOK, h.contentView())
}

func (h *handler) contentView() ContentView {
	v := ContentView{Inventory: content.Inventory{Cars: []content.Car{}, Tracks: []content.Track{}}}
	if h.opts.Content != nil {
		v = h.opts.Content()
	}
	return v
}

func (h *handler) view(s lifecycle.Snapshot) view {
	r := reachView{State: string(reachability.Unknown), Tone: "unknown", Off: h.opts.ReachabilityOff}
	if h.opts.Reachability != nil {
		r = newReachView(h.opts.Reachability.Latest())
	}
	v := newView(s, r, time.Now())
	v.Platform = h.platform()
	v.Players, v.Session = h.live()
	if h.opts.Setup != nil {
		v.Apply = newApplyView(h.opts.Setup.Report())
		if h.opts.Setup.Busy() {
			// The restart owns the lifecycle until it finishes.
			v.Applying, v.Actions = true, actions{}
			v.PollSeconds = int(ActiveRefresh / time.Second)
		}
	}
	if s.State == lifecycle.Running && h.opts.Invite != nil {
		if invite, ok := h.opts.Invite(); ok {
			v.Invite = invite
			if tailnet, ok := TailnetInvite(invite, r.Address); ok {
				v.TailnetInvite = tailnet
			}
		}
	}
	return v
}

func (h *handler) platform() platformView {
	return newPlatformView(h.platformState())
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
	if !h.fromOwnPage(w, r, 4<<10) {
		return
	}
	if h.opts.Setup != nil && h.opts.Setup.Busy() {
		h.reply(w, r, "config-busy", false)
		return
	}
	key := "unavailable"
	out, err := command(r.Context())
	if err == nil {
		key = noticeKey(action, out, h.sup.Status().State)
	} else {
		h.opts.Log.Error("lifecycle command failed", "command", action, "error", err)
	}
	h.reply(w, r, key, err == nil)
}

func (h *handler) checkReachability(w http.ResponseWriter, r *http.Request) {
	if !h.fromOwnPage(w, r, 4<<10) {
		return
	}
	if h.opts.Reachability == nil {
		h.reply(w, r, "reach-off", false)
		return
	}
	if err := h.opts.Reachability.CheckNow(r.Context()); err != nil {
		h.opts.Log.Warn("reachability check did not finish", "error", err)
		h.reply(w, r, "reach-unfinished", false)
		return
	}
	h.reply(w, r, "reach-checked", true)
}

// fromOwnPage rejects a command that is not proven to come from this screen:
// same origin and the per-process form token. The body may hold at most
// limit bytes.
func (h *handler) fromOwnPage(w http.ResponseWriter, r *http.Request, limit int64) bool {
	if why := sameOrigin(r); why != "" {
		h.reject(w, r, http.StatusForbidden, why)
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	if err := r.ParseForm(); err != nil {
		h.reject(w, r, http.StatusBadRequest, "unreadable form")
		return false
	}
	if subtle.ConstantTimeCompare([]byte(r.PostForm.Get("csrf")), []byte(h.token)) != 1 {
		h.reject(w, r, http.StatusForbidden, "missing or stale form token; reload the page")
		return false
	}
	return true
}

// reply answers a command: a redirect to the page for a form, the notice and
// fresh status for the page script.
func (h *handler) reply(w http.ResponseWriter, r *http.Request, key string, ok bool) {
	if !wantsJSON(r) {
		// key is always a key of the fixed notices table, never request input,
		// so this cannot redirect off-site.
		http.Redirect(w, r, "/?notice="+key, http.StatusSeeOther) //nolint:gosec // G710: see above
		return
	}
	code := http.StatusOK
	if !ok {
		code = http.StatusServiceUnavailable
	}
	h.writeJSON(w, code, struct {
		Notice notice `json:"notice"`
		Status view   `json:"status"`
	}{notices[key], h.view(h.sup.Status())})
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
	host := hostPart(hostport)
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(strings.TrimSuffix(strings.TrimPrefix(host, "["), "]"))
	return ip != nil && ip.IsLoopback()
}

func hostPart(hostport string) string {
	if host, _, err := net.SplitHostPort(hostport); err == nil {
		return host
	}
	return strings.TrimSuffix(strings.TrimPrefix(hostport, "["), "]")
}

func matchesHostIP(hostport, allowed string) bool {
	if allowed == "" {
		return false
	}
	requestIP, err := netip.ParseAddr(hostPart(hostport))
	if err != nil {
		return false
	}
	allowedIP, err := netip.ParseAddr(allowed)
	if err != nil {
		return false
	}
	return requestIP.Unmap() == allowedIP.Unmap()
}

var tailnetPrefixes = [...]netip.Prefix{
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("fd7a:115c:a1e0::/48"),
}

func isTailnetIP(host string) bool {
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	ip = ip.Unmap()
	for _, prefix := range tailnetPrefixes {
		if prefix.Contains(ip) {
			return true
		}
	}
	return false
}

// ValidateListenAddr allows loopback by default. A Tailscale IP may also be
// used only with the explicit tailnet opt-in.
func ValidateListenAddr(addr string, allowTailnet bool) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		return &listenError{addr, "port must be a number from 0 to 65535"}
	}
	if !loopbackHost(host) && (!allowTailnet || !isTailnetIP(host)) {
		if allowTailnet {
			return &listenError{addr, "host must be loopback (127.0.0.1, ::1 or localhost) or a Tailscale IP in 100.64.0.0/10 or fd7a:115c:a1e0::/48; the admin screen has no login"}
		}
		return &listenError{addr, "host must be loopback (127.0.0.1, ::1 or localhost); the admin screen has no login"}
	}
	return nil
}

type listenError struct{ addr, why string }

func (e *listenError) Error() string { return "listen address " + strconv.Quote(e.addr) + ": " + e.why }
