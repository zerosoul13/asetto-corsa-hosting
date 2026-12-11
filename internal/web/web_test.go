package web_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	lc "github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle/lifecycletest"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/process"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/web"
)

const host = "127.0.0.1:8080"

type env struct {
	t       *testing.T
	handler http.Handler
	sup     *lc.Supervisor
	adapter *lifecycletest.Adapter
}

func newEnv(t *testing.T) *env {
	t.Helper()
	a := lifecycletest.NewAdapter(t)
	sup := lc.New(a, slog.New(slog.DiscardHandler), time.Now)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { sup.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	h := web.NewHandler(sup, web.Options{Name: "acServer", Executable: "/srv/ac/acServer"})
	return &env{t: t, handler: h, sup: sup, adapter: a}
}

type response struct {
	code   int
	header http.Header
	body   string
}

func (e *env) do(req *http.Request) response {
	e.t.Helper()
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	res := rec.Result()
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		e.t.Fatal(err)
	}
	return response{code: res.StatusCode, header: res.Header, body: string(b)}
}

func (e *env) get(path string) response {
	e.t.Helper()
	req := httptest.NewRequestWithContext(e.t.Context(), http.MethodGet, path, nil)
	req.Host = host
	return e.do(req)
}

var tokenRE = regexp.MustCompile(`name="csrf" value="([^"]+)"`)

func (e *env) token() string {
	e.t.Helper()
	m := tokenRE.FindStringSubmatch(e.get("/").body)
	if m == nil {
		e.t.Fatal("page has no csrf field")
	}
	return m[1]
}

// postReq builds the request a same-origin browser form submission sends.
func (e *env) postReq(action, token string) *http.Request {
	e.t.Helper()
	form := url.Values{}
	if token != "" {
		form.Set("csrf", token)
	}
	req := httptest.NewRequestWithContext(e.t.Context(), http.MethodPost, "/actions/"+action, strings.NewReader(form.Encode()))
	req.Host = host
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "http://"+host)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	return req
}

func (e *env) post(action string) response {
	e.t.Helper()
	return e.do(e.postReq(action, e.token()))
}

// postJSON submits like the page script does.
func (e *env) postJSON(action string) actionReply {
	e.t.Helper()
	req := e.postReq(action, e.token())
	req.Header.Set("Accept", "application/json")
	res := e.do(req)
	if res.code != http.StatusOK {
		e.t.Fatalf("POST %s: %d %s", action, res.code, res.body)
	}
	var r actionReply
	if err := json.Unmarshal([]byte(res.body), &r); err != nil {
		e.t.Fatalf("POST %s: %v in %s", action, err, res.body)
	}
	return r
}

type actionReply struct {
	Notice struct{ Text, Tone string }
	Status status
}

type status struct {
	State        string
	Gen          uint64
	Cause        string
	Reachability string
	PollSeconds  int
	Actions      struct{ Start, Stop, Retry bool }
	LastExit     *struct{ Code int }
	LastError    *string
	Failure      string
	History      []struct{ From, To, Cause string }
}

func (e *env) status() status {
	e.t.Helper()
	res := e.get("/api/status")
	if res.code != http.StatusOK || !strings.HasPrefix(res.header.Get("Content-Type"), "application/json") {
		e.t.Fatalf("GET /api/status: %d %q", res.code, res.header.Get("Content-Type"))
	}
	var s status
	if err := json.Unmarshal([]byte(res.body), &s); err != nil {
		e.t.Fatal(err)
	}
	return s
}

func (e *env) waitFor(want lc.State) {
	e.t.Helper()
	deadline := time.Now().Add(lifecycletest.Timeout)
	for e.sup.Status().State != want {
		if time.Now().After(deadline) {
			e.t.Fatalf("state = %v, want %v", e.sup.Status().State, want)
		}
		time.Sleep(time.Millisecond)
	}
}

func (e *env) running() *lifecycletest.Process {
	e.t.Helper()
	e.post("start")
	p := e.adapter.NextLaunch(e.t).Succeed()
	p.ReportReady()
	e.waitFor(lc.Running)
	return p
}

var stateRE = regexp.MustCompile(`id="instance"[^>]*data-state="(\w+)"`)

func pageState(t *testing.T, body string) string {
	t.Helper()
	m := stateRE.FindStringSubmatch(body)
	if m == nil {
		t.Fatal("page has no instance card state")
	}
	return m[1]
}

func hasForm(body, action string) bool {
	return strings.Contains(body, `action="/actions/`+action+`"`)
}

func TestRunningOnlyAfterReady(t *testing.T) {
	e := newEnv(t)
	if got := pageState(t, e.get("/").body); got != "Stopped" {
		t.Fatalf("initial page state = %s, want Stopped", got)
	}

	res := e.post("start")
	if res.code != http.StatusSeeOther || !strings.HasPrefix(res.header.Get("Location"), "/?") {
		t.Fatalf("form start: %d to %q, want 303 to the page", res.code, res.header.Get("Location"))
	}
	l := e.adapter.NextLaunch(t)
	page := e.get("/").body
	if got := pageState(t, page); got != "Starting" {
		t.Fatalf("page state with launch pending = %s, want Starting", got)
	}
	if !strings.Contains(page, "Waiting for the server to report ready. Stop cancels it.") {
		t.Fatal("starting page does not say it waits for the server to report ready")
	}
	if s := e.status(); s.State != "Starting" || s.PollSeconds != 1 || s.Actions.Start || !s.Actions.Stop {
		t.Fatalf("status with launch pending = %+v, want Starting, 1s poll, only Stop enabled", s)
	}

	l.Succeed().ReportReady()
	e.waitFor(lc.Running)
	page = e.get("/").body
	if got := pageState(t, page); got != "Running" {
		t.Fatalf("page state after ready = %s, want Running", got)
	}
	if !strings.Contains(page, "Ready reported") {
		t.Fatal("running page does not say the server reported ready")
	}
	s := e.status()
	if s.State != "Running" || s.Gen != 1 || s.Cause != "Ready" || s.PollSeconds < 60 {
		t.Fatalf("status when running = %+v, want Running gen 1 caused by Ready, steady poll", s)
	}
	if len(s.History) != 2 || s.History[0].To != "Running" || s.History[1].To != "Starting" {
		t.Fatalf("history = %+v, want Starting then Running, newest first", s.History)
	}
}

// The notice is chosen from the state right after the command, but the page
// that shows it can be rendered after the process has already moved on. The
// notice must still be true then.
func TestAppliedNoticeStaysTrueAfterStateMovesOn(t *testing.T) {
	e := newEnv(t)
	loc := e.post("start").header.Get("Location")
	e.adapter.NextLaunch(t).Succeed().ReportReady()
	e.waitFor(lc.Running)

	page := e.get(loc).body
	if got := pageState(t, page); got != "Running" {
		t.Fatalf("page state = %s, want Running", got)
	}
	if strings.Contains(page, "Waiting for the server to report ready") {
		t.Fatalf("Running page at %s still says it is waiting for ready", loc)
	}
}

func TestFailedShowsExitDetailsAndRetry(t *testing.T) {
	e := newEnv(t)
	if page := e.get("/").body; hasForm(page, "retry") {
		t.Fatal("stopped page offers Retry")
	}

	p := e.running()
	p.Exit(lc.ExitInfo{Code: 3, Err: errors.New("exit status 3"), At: time.Now()})
	e.waitFor(lc.Failed)

	page := e.get("/").body
	if got := pageState(t, page); got != "Failed" {
		t.Fatalf("page state = %s, want Failed", got)
	}
	if !strings.Contains(page, "Exited with code 3") || !hasForm(page, "retry") {
		t.Fatal("failed page lacks the exit code or the Retry form")
	}
	s := e.status()
	if s.LastExit == nil || s.LastExit.Code != 3 || !s.Actions.Retry || s.Actions.Start {
		t.Fatalf("failed status = %+v, want exit code 3, Retry enabled, Start disabled", s)
	}

	r := e.postJSON("retry")
	if r.Status.State != "Starting" || r.Status.Gen != 2 {
		t.Fatalf("after retry: %+v, want Starting gen 2", r.Status)
	}
}

func TestNotReadyInTimeExplainsTheFailure(t *testing.T) {
	e := newEnv(t)
	e.post("start")
	p := e.adapter.NextLaunch(t).Succeed()
	p.Exit(lc.ExitInfo{Code: -1, Err: fmt.Errorf("%w within 60s", process.ErrNotReady), At: time.Now()})
	e.waitFor(lc.Failed)

	const want = "Not ready within 60s. Check the server log."
	if page := e.get("/").body; !strings.Contains(page, want) || !hasForm(page, "retry") {
		t.Fatalf("not-ready page lacks %q or the Retry form", want)
	}
	if s := e.status(); s.Failure != want || s.LastExit == nil || s.LastExit.Code != -1 {
		t.Fatalf("status = %+v, want failure %q and exit code -1", s, want)
	}
}

func TestFailedLaunchShowsError(t *testing.T) {
	e := newEnv(t)
	e.post("start")
	e.adapter.NextLaunch(t).Fail(errors.New("exec: no such file"))
	e.waitFor(lc.Failed)

	if page := e.get("/").body; !strings.Contains(page, "exec: no such file") || !hasForm(page, "retry") {
		t.Fatal("failed launch page lacks the error or the Retry form")
	}
	if s := e.status(); s.LastError == nil || *s.LastError != "exec: no such file" {
		t.Fatalf("lastError = %v, want the launch error", s.LastError)
	}
}

func TestReachabilityIsNeverInferredFromProcessState(t *testing.T) {
	e := newEnv(t)
	check := func(when string) {
		t.Helper()
		page := e.get("/").body
		if !strings.Contains(page, "Reachability checks are not available yet") {
			t.Fatalf("%s: page lacks the reachability notice", when)
		}
		if got := regexp.MustCompile(`id="reachability-state">([^<]+)<`).FindStringSubmatch(page); got == nil || got[1] != "Unknown" {
			t.Fatalf("%s: reachability = %v, want Unknown", when, got)
		}
		if s := e.status(); s.Reachability != "Unknown" {
			t.Fatalf("%s: status reachability = %q, want Unknown", when, s.Reachability)
		}
	}
	check("stopped")
	e.running()
	check("running")
}

func TestRepeatedStartSaysAlready(t *testing.T) {
	e := newEnv(t)
	if r := e.postJSON("start"); r.Status.State != "Starting" {
		t.Fatalf("first start: %+v", r)
	}
	r := e.postJSON("start")
	if r.Notice.Text != "Already starting." {
		t.Fatalf("repeated start notice = %q, want Already starting.", r.Notice.Text)
	}

	res := e.post("start") // without script: redirect, then the page shows it
	loc := res.header.Get("Location")
	if res.code != http.StatusSeeOther {
		t.Fatalf("form start: %d", res.code)
	}
	if page := e.get(loc).body; !strings.Contains(page, "Already starting.") {
		t.Fatalf("page at %s lacks the notice", loc)
	}
	if s := e.sup.Status(); s.Gen != 1 {
		t.Fatalf("repeated start launched again: gen %d", s.Gen)
	}
}

func TestRejectedCommandExplainsWhy(t *testing.T) {
	e := newEnv(t)
	p := e.running()
	p.Exit(lc.ExitInfo{Code: 1})
	e.waitFor(lc.Failed)

	if r := e.postJSON("start"); r.Notice.Text != "Server failed. Use Retry." || r.Notice.Tone != "bad" {
		t.Fatalf("start while failed: %+v", r.Notice)
	}
	if s := e.sup.Status(); s.State != lc.Failed || s.Gen != 1 {
		t.Fatalf("rejected start changed state: %v gen %d", s.State, s.Gen)
	}
}

func TestUnknownNoticeIsNotRendered(t *testing.T) {
	e := newEnv(t)
	page := e.get("/?notice=" + url.QueryEscape("<script>x</script>")).body
	if strings.Contains(page, "<script>x") || strings.Contains(page, "&lt;script&gt;x") {
		t.Fatal("page echoes an unknown notice")
	}
}

func TestPostsWithoutProofOfOriginAreRejected(t *testing.T) {
	cases := []struct {
		name  string
		edit  func(r *http.Request)
		token string // "" uses the page token
		code  int
	}{
		{"missing token", nil, "-", http.StatusForbidden},
		{"wrong token", nil, "not-the-token", http.StatusForbidden},
		{"cross-site fetch", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }, "", http.StatusForbidden},
		{"same-site fetch", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "same-site") }, "", http.StatusForbidden},
		{"foreign origin", func(r *http.Request) {
			r.Header.Del("Sec-Fetch-Site")
			r.Header.Set("Origin", "https://evil.example")
		}, "", http.StatusForbidden},
		{"no origin evidence", func(r *http.Request) {
			r.Header.Del("Sec-Fetch-Site")
			r.Header.Del("Origin")
		}, "", http.StatusForbidden},
		{"rebound host", func(r *http.Request) {
			r.Host = "evil.example:8080"
			r.Header.Set("Origin", "http://evil.example:8080")
		}, "", http.StatusMisdirectedRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			token := e.token()
			switch tc.token {
			case "-":
				token = ""
			case "":
			default:
				token = tc.token
			}
			req := e.postReq("start", token)
			if tc.edit != nil {
				tc.edit(req)
			}
			if res := e.do(req); res.code != tc.code {
				t.Fatalf("code = %d, want %d", res.code, tc.code)
			}
			if s := e.sup.Status(); s.State != lc.Stopped || s.Gen != 0 {
				t.Fatalf("supervisor got a command: %v gen %d", s.State, s.Gen)
			}
		})
	}
}

func TestOriginWithoutFetchMetadataIsAccepted(t *testing.T) {
	e := newEnv(t)
	req := e.postReq("start", e.token())
	req.Header.Del("Sec-Fetch-Site")
	if res := e.do(req); res.code != http.StatusSeeOther {
		t.Fatalf("code = %d, want 303", res.code)
	}
	if s := e.sup.Status(); s.State != lc.Starting {
		t.Fatalf("state = %v, want Starting", s.State)
	}
}

func TestHostHeaderMustBeLoopback(t *testing.T) {
	e := newEnv(t)
	for _, h := range []string{"127.0.0.1:8080", "localhost:8080", "[::1]:8080", "127.0.0.1", "LOCALHOST:8080"} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
		req.Host = h
		if res := e.do(req); res.code != http.StatusOK {
			t.Errorf("Host %q: code %d, want 200", h, res.code)
		}
	}
	for _, h := range []string{"evil.example:8080", "192.168.1.10:8080", "", "localhost.evil.example", "127.0.0.1.nip.io:8080"} {
		for _, path := range []string{"/", "/api/status", "/static/app.js"} {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
			req.Host = h
			if res := e.do(req); res.code != http.StatusMisdirectedRequest {
				t.Errorf("Host %q %s: code %d, want 421", h, path, res.code)
			}
		}
	}
}

func TestSecurityHeaders(t *testing.T) {
	e := newEnv(t)
	bad := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	bad.Host = "evil.example"
	for name, res := range map[string]response{
		"page":     e.get("/"),
		"status":   e.get("/api/status"),
		"static":   e.get("/static/app.css"),
		"rejected": e.do(bad),
	} {
		csp := res.header.Get("Content-Security-Policy")
		if !strings.Contains(csp, "default-src 'self'") || strings.Contains(csp, "unsafe-inline") {
			t.Errorf("%s: CSP %q", name, csp)
		}
		for k, want := range map[string]string{
			"X-Frame-Options":        "DENY",
			"Referrer-Policy":        "no-referrer",
			"X-Content-Type-Options": "nosniff",
		} {
			if got := res.header.Get(k); got != want {
				t.Errorf("%s: %s = %q, want %q", name, k, got, want)
			}
		}
	}
}

func TestStaticAssets(t *testing.T) {
	e := newEnv(t)
	for path, ctype := range map[string]string{"/static/app.js": "text/javascript", "/static/app.css": "text/css"} {
		res := e.get(path)
		if res.code != http.StatusOK || !strings.HasPrefix(res.header.Get("Content-Type"), ctype) || res.body == "" {
			t.Errorf("%s: %d %q", path, res.code, res.header.Get("Content-Type"))
		}
	}
	if res := e.get("/static/nope.js"); res.code != http.StatusNotFound {
		t.Errorf("missing asset: %d", res.code)
	}
}

func TestRoutes(t *testing.T) {
	e := newEnv(t)
	if res := e.get("/actions/start"); res.code != http.StatusMethodNotAllowed {
		t.Errorf("GET action: %d, want 405", res.code)
	}
	if res := e.get("/nope"); res.code != http.StatusNotFound {
		t.Errorf("unknown path: %d, want 404", res.code)
	}
	if res := e.do(e.postReq("explode", e.token())); res.code != http.StatusNotFound {
		t.Errorf("unknown action: %d, want 404", res.code)
	}
}

func TestRefreshIntervals(t *testing.T) {
	if web.SteadyRefresh < time.Minute {
		t.Fatalf("SteadyRefresh = %v, must be at least 60s", web.SteadyRefresh)
	}
	if web.ActiveRefresh >= web.SteadyRefresh {
		t.Fatalf("ActiveRefresh = %v, want shorter than SteadyRefresh", web.ActiveRefresh)
	}
	e := newEnv(t)
	page := e.get("/").body
	if !strings.Contains(page, `data-steady-poll="60"`) || !strings.Contains(page, `content="60"`) {
		t.Fatal("page does not carry the 60s steady refresh")
	}
	if s := e.status(); s.PollSeconds != 60 {
		t.Fatalf("stopped poll = %ds, want 60", s.PollSeconds)
	}
}

func TestValidateListenAddr(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:8080", "[::1]:8080", "localhost:9000", "127.0.0.1:0", "127.1.2.3:80"} {
		if err := web.ValidateListenAddr(addr); err != nil {
			t.Errorf("%q: %v, want accepted", addr, err)
		}
	}
	for _, addr := range []string{":8080", "0.0.0.0:8080", "[::]:8080", "192.168.1.5:80", "example.com:80", "127.0.0.1", "127.0.0.1:http", "localhost:99999"} {
		if err := web.ValidateListenAddr(addr); err == nil {
			t.Errorf("%q: accepted, want refused", addr)
		}
	}
}
