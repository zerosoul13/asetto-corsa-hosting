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
	"sync"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/cmcontent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/content"
	lc "github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle/lifecycletest"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/process"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/reachability"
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
	return newEnvWith(t, web.Options{})
}

// newEnvWith serves the screen with opts; Name and Executable are filled in.
func newEnvWith(t *testing.T, opts web.Options) *env {
	t.Helper()
	a := lifecycletest.NewAdapter(t)
	sup := lc.New(a, slog.New(slog.DiscardHandler), time.Now)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { sup.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	opts.Name, opts.Executable = "acServer", "/srv/ac/acServer"
	h := web.NewHandler(sup, opts)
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
// action is a lifecycle command, or a path when it starts with a slash.
func (e *env) postReq(action, token string) *http.Request {
	e.t.Helper()
	form := url.Values{}
	if token != "" {
		form.Set("csrf", token)
	}
	path := action
	if !strings.HasPrefix(path, "/") {
		path = "/actions/" + action
	}
	req := httptest.NewRequestWithContext(e.t.Context(), http.MethodPost, path, strings.NewReader(form.Encode()))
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
	res := e.postJSONCode(action)
	if res.code != http.StatusOK {
		e.t.Fatalf("POST %s: %d %s", action, res.code, res.body)
	}
	return e.decodeReply(action, res)
}

func (e *env) postJSONCode(action string) response {
	e.t.Helper()
	req := e.postReq(action, e.token())
	req.Header.Set("Accept", "application/json")
	return e.do(req)
}

func (e *env) decodeReply(action string, res response) actionReply {
	e.t.Helper()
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
	State         string
	Invite        string
	TailnetInvite string
	Gen           uint64
	Cause         string
	Reachability  reachView
	PollSeconds   int
	Actions       struct{ Start, Stop, Retry bool }
	LastExit      *struct{ Code int }
	LastError     *string
	Failure       string
	History       []struct{ From, To, Cause string }
}

type reachView struct {
	State     string
	Address   string
	CheckedAt *time.Time
	Off       string
	Checks    []struct{ Name, Result, Detail string }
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

func TestInviteLinkIsOnlyShownWhileRunning(t *testing.T) {
	const invite = "https://acstuff.ru/s?q=one&x=two"
	e := newEnvWith(t, web.Options{Invite: func() (string, bool) { return invite, true }})

	if page := e.get("/").body; strings.Contains(page, "Invite link") {
		t.Fatal("Stopped page shows invite link")
	}
	if got := e.status().Invite; got != "" {
		t.Fatalf("Stopped status invite = %q, want empty", got)
	}
	if body := e.get("/api/status").body; strings.Contains(body, `"invite"`) {
		t.Fatalf("Stopped status JSON contains an empty invite field: %s", body)
	}

	e.post("start")
	if page := e.get("/").body; strings.Contains(page, "Invite link") {
		t.Fatal("Starting page shows invite link")
	}
	if got := e.status().Invite; got != "" {
		t.Fatalf("Starting status invite = %q, want empty", got)
	}
	e.adapter.NextLaunch(t).Fail(errors.New("launch failed"))
	e.waitFor(lc.Failed)
	if page := e.get("/").body; strings.Contains(page, "Invite link") {
		t.Fatal("Failed page shows invite link")
	}
	if got := e.status().Invite; got != "" {
		t.Fatalf("Failed status invite = %q, want empty", got)
	}
}

func TestRunningInviteLinkIsRenderedEscapedAndInStatus(t *testing.T) {
	const invite = "https://acstuff.ru/s?q=one&x=two"
	e := newEnvWith(t, web.Options{Invite: func() (string, bool) { return invite, true }})
	e.running()

	page := e.get("/").body
	for _, want := range []string{
		"Invite link",
		`href="https://acstuff.ru/s?q=one&amp;x=two"`,
		`target="_blank" rel="noopener noreferrer"`,
		"Copy link",
		`aria-live="polite"`,
		"The internet link works only if your router forwards the game ports.",
		"The Tailscale link works for friends on your tailnet.",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("Running page lacks %q", want)
		}
	}
	if strings.Contains(page, `href="https://acstuff.ru/s?q=one&x=two"`) {
		t.Fatal("invite href contains an unescaped ampersand")
	}
	if got := e.status().Invite; got != invite {
		t.Fatalf("Running status invite = %q, want %q", got, invite)
	}
	if body := e.get("/api/status").body; !strings.Contains(body, `"invite":"https://acstuff.ru/s?q=one\u0026x=two"`) {
		t.Fatalf("Running status JSON lacks invite field: %s", body)
	}
}

func TestRunningInviteHasTailnetLinkOnlyFromObservedAddress(t *testing.T) {
	const invite = "https://acstuff.ru/s?ip=203.0.113.4&httpPort=8081"
	reach := &fakeReach{latest: reachability.Report{
		State:   reachability.Reachable,
		Address: "100.64.0.7:9600",
	}}
	e := newEnvWith(t, web.Options{
		Invite:       func() (string, bool) { return invite, true },
		Reachability: reach,
	})
	e.running()

	page := e.get("/").body
	for _, want := range []string{
		"Over the internet",
		"Over Tailscale",
		`href="https://acstuff.ru/s?httpPort=8081&amp;ip=100.64.0.7"`,
		"The internet link works only if your router forwards the game ports.",
		"The Tailscale link works for friends on your tailnet.",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("Running page lacks %q", want)
		}
	}
	if got := e.status().TailnetInvite; got != "https://acstuff.ru/s?httpPort=8081&ip=100.64.0.7" {
		t.Fatalf("Running status tailnet invite = %q", got)
	}
	if body := e.get("/api/status").body; !strings.Contains(body, `"tailnetInvite":"https://acstuff.ru/s?httpPort=8081\u0026ip=100.64.0.7"`) {
		t.Fatalf("Running status JSON lacks tailnetInvite field: %s", body)
	}

	reach.setLatest(reachability.Report{State: reachability.Reachable, Address: "203.0.113.8:9600"})
	if got := e.status().TailnetInvite; got != "" {
		t.Fatalf("public address produced tailnet invite %q", got)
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

var reachStateRE = regexp.MustCompile(`id="reachability-state">([^<]+)<`)

func pageReach(t *testing.T, body string) string {
	t.Helper()
	m := reachStateRE.FindStringSubmatch(body)
	if m == nil {
		t.Fatal("page has no reachability state")
	}
	return m[1]
}

// fakeReach is a reachability source the test sets by hand. CheckNow
// publishes next, or fails with err.
type fakeReach struct {
	mu     sync.Mutex
	latest reachability.Report
	next   reachability.Report
	err    error
	checks int
}

func (f *fakeReach) Latest() reachability.Report {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.latest
}

func (f *fakeReach) CheckNow(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checks++
	if f.err != nil {
		return f.err
	}
	f.latest = f.next
	return nil
}

func (f *fakeReach) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.checks
}

func (f *fakeReach) setLatest(report reachability.Report) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.latest = report
}

func TestReachabilityIsNeverInferredFromProcessState(t *testing.T) {
	check := func(e *env, when, want string) {
		t.Helper()
		if got := pageReach(t, e.get("/").body); got != want {
			t.Fatalf("%s: page reachability = %q, want %q", when, got, want)
		}
		if s := e.status(); s.Reachability.State != want {
			t.Fatalf("%s: status reachability = %q, want %q", when, s.Reachability.State, want)
		}
	}

	// No checker at all: the process state must not fill the gap.
	e := newEnv(t)
	check(e, "stopped without checker", "Unknown")
	e.running()
	check(e, "running without checker", "Unknown")

	// A running process next to an observed Tailscale outage shows the outage.
	reach := &fakeReach{latest: reachability.Report{
		State:     reachability.TailscaleUnavailable,
		Checks:    []reachability.Check{{Name: "Tailscale", Detail: "Tailscale is stopped"}},
		CheckedAt: time.Now(),
	}}
	e = newEnvWith(t, web.Options{Reachability: reach})
	e.running()
	check(e, "running with Tailscale down", "Tailscale unavailable")
}

func TestReachabilityShowsEachCheck(t *testing.T) {
	at := time.Date(2026, 12, 10, 18, 4, 5, 0, time.UTC)
	reach := &fakeReach{latest: reachability.Report{
		State:   reachability.Unreachable,
		Address: "100.64.0.7:9600",
		Checks: []reachability.Check{
			{Name: "TCP 100.64.0.7:9600", OK: true, Detail: "connected"},
			{Name: "HTTP 100.64.0.7:8081/INFO", Detail: "connection refused"},
			{Name: "UDP 100.64.0.7:9600", Skipped: true, Detail: "not probed"},
		},
		CheckedAt: at,
	}}
	e := newEnvWith(t, web.Options{Reachability: reach})

	s := e.status().Reachability
	if s.State != "Unreachable" || s.Address != "100.64.0.7:9600" || s.CheckedAt == nil || !s.CheckedAt.Equal(at) {
		t.Fatalf("status reachability = %+v, want Unreachable at 100.64.0.7:9600 checked %v", s, at)
	}
	var results []string
	for _, c := range s.Checks {
		results = append(results, c.Name+"="+c.Result)
	}
	want := []string{"TCP 100.64.0.7:9600=pass", "HTTP 100.64.0.7:8081/INFO=fail", "UDP 100.64.0.7:9600=not checked"}
	if strings.Join(results, ", ") != strings.Join(want, ", ") {
		t.Fatalf("checks = %q, want %q", results, want)
	}

	page := e.get("/").body
	for _, w := range []string{
		"100.64.0.7:9600",
		`datetime="2026-12-10T18:04:05Z"`,
		`data-result="pass"`, `data-result="fail"`, `data-result="not checked"`,
		"connection refused",
		`action="/reachability/check"`,
	} {
		if !strings.Contains(page, w) {
			t.Errorf("page lacks %s", w)
		}
	}
	if strings.Contains(page, "This proves the server answers") {
		t.Error("Unreachable page shows the Reachable limitation line")
	}

	reach.setLatest(reachability.Report{State: reachability.Reachable, Address: "100.64.0.7:9600"})
	if page := e.get("/").body; !strings.Contains(page, "This proves the server answers on its Tailscale address from this host. It does not prove your friends' devices are allowed through Windows Firewall or Tailscale ACLs, and UDP is not checked.") {
		t.Error("Reachable page lacks the limitation line")
	}
}

func TestCheckNowRunsACheck(t *testing.T) {
	fresh := reachability.Report{State: reachability.Reachable, Address: "100.64.0.7:9600", CheckedAt: time.Now()}
	reach := &fakeReach{latest: reachability.Report{State: reachability.Unknown}, next: fresh}
	e := newEnvWith(t, web.Options{Reachability: reach})

	res := e.post("/reachability/check")
	if res.code != http.StatusSeeOther || !strings.HasPrefix(res.header.Get("Location"), "/?") {
		t.Fatalf("form check: %d to %q, want 303 to the page", res.code, res.header.Get("Location"))
	}
	page := e.get(res.header.Get("Location")).body
	if reach.calls() != 1 || pageReach(t, page) != "Reachable" || !strings.Contains(page, "Reachability checked.") {
		t.Fatalf("after form check: %d checks, page reachability %q", reach.calls(), pageReach(t, page))
	}

	r := e.postJSON("/reachability/check")
	if reach.calls() != 2 || r.Notice.Text != "Reachability checked." || r.Status.Reachability.State != "Reachable" {
		t.Fatalf("script check: %d checks, reply %+v", reach.calls(), r)
	}

	reach.err = context.DeadlineExceeded
	res = e.postJSONCode("/reachability/check")
	if r := e.decodeReply("check", res); res.code != http.StatusServiceUnavailable || !strings.Contains(r.Notice.Text, "did not finish") {
		t.Fatalf("unfinished check: %d %+v, want 503 and a did-not-finish notice", res.code, r.Notice)
	}
}

func TestReachabilityOffSaysWhy(t *testing.T) {
	const why = "Reachability checks are off because /srv/ac/cfg/server_cfg.ini does not exist."
	e := newEnvWith(t, web.Options{ReachabilityOff: why})
	page := e.get("/").body
	if !strings.Contains(page, why) || strings.Contains(page, `action="/reachability/check"`) || pageReach(t, page) != "Unknown" {
		t.Fatal("disabled page does not say why, still offers Check now, or is not Unknown")
	}
	if s := e.status().Reachability; s.Off != why || s.State != "Unknown" {
		t.Fatalf("status reachability = %+v, want Unknown and off %q", s, why)
	}
	res := e.postJSONCode("/reachability/check")
	if r := e.decodeReply("check", res); res.code != http.StatusServiceUnavailable || r.Notice.Tone != "bad" {
		t.Fatalf("check while off: %d %+v, want 503 and a bad notice", res.code, r.Notice)
	}
}

func TestContentPageAndAPI(t *testing.T) {
	inventory := content.Inventory{
		Cars: []content.Car{
			{ID: "official", Name: "Kunos Car", Author: "Kunos", Origin: content.Kunos},
			{ID: "bathurst_fm7", Name: "<script>Bathurst</script>", Author: "Terra21 & Jim Lloyd", Origin: content.DoNotShare},
		},
		Tracks: []content.Track{
			{ID: "mod_track", Name: "Mod Track", Author: "Modder", Origin: content.ThirdParty, Layouts: []content.Layout{{ID: "gp", Name: "GP"}}},
		},
	}
	e := newEnvWith(t, web.Options{Content: func() web.ContentView {
		return web.ContentView{Inventory: inventory, Errors: 2, ScannedAt: time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)}
	}})
	page := e.get("/").body
	for _, want := range []string{
		"Installed content", "Kunos", "Third-party", "Do not share",
		"Cars", "Tracks", "bathurst_fm7", "&lt;script&gt;Bathurst&lt;/script&gt;",
		`class="chip origin-badge tone-bad">Do not share</span>`,
		`class="chip tone-idle">Kunos</span>`,
		`class="chip tone-info">Third-party</span>`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if got := strings.Count(page, `<span class="num">1</span>`); got != 3 {
		t.Errorf("origin counts have %d count badges showing one, want 3", got)
	}
	if strings.Contains(page, "<script>Bathurst</script>") {
		t.Fatal("content name was not HTML-escaped")
	}

	res := e.get("/api/content")
	if res.code != http.StatusOK || !strings.HasPrefix(res.header.Get("Content-Type"), "application/json") {
		t.Fatalf("GET /api/content: %d %q", res.code, res.header.Get("Content-Type"))
	}
	for _, want := range []string{`"inventory"`, `"errors":2`, `"ID":"bathurst_fm7"`, `"Origin":"Do not share"`} {
		if !strings.Contains(res.body, want) {
			t.Errorf("/api/content JSON lacks %s: %s", want, res.body)
		}
	}
	if res := e.do(e.postReq("/api/content", "")); res.code != http.StatusMethodNotAllowed {
		t.Errorf("POST /api/content: %d, want 405", res.code)
	}
}

func TestContentPageExplainsUnsetAndScanning(t *testing.T) {
	e := newEnv(t)
	page := e.get("/").body
	for _, want := range []string{"-content-dir", `C:\Program Files (x86)\Steam\steamapps\common\assettocorsa\content`} {
		if !strings.Contains(page, want) {
			t.Errorf("unset content page lacks %q", want)
		}
	}

	e = newEnvWith(t, web.Options{Content: func() web.ContentView {
		return web.ContentView{Scanning: true}
	}})
	if page := e.get("/").body; !strings.Contains(page, "Scanning content…") {
		t.Fatalf("scanning page lacks progress message: %s", page)
	}
}

func TestContentCardShowsOfferedDownloads(t *testing.T) {
	e := newEnvWith(t, web.Options{
		Content: func() web.ContentView { return web.ContentView{} },
		Downloads: func() web.DownloadsView {
			return web.DownloadsView{
				Items: []cmcontent.Item{
					{Kind: cmcontent.Car, ID: "tc_gt86", Status: cmcontent.Offered, URL: "https://mods.example.com/secret/path.7z"},
					{Kind: cmcontent.Car, ID: "ks_mazda_miata", Status: cmcontent.Refused, Reason: "Kunos content: players get it from Steam, it is never offered"},
					{Kind: cmcontent.Track, ID: "magione", Status: cmcontent.NoLink},
				},
				Warnings: []string{"extra_cfg.yml does not set EnableServerDetails: true"},
			}
		},
	})
	page := e.get("/").body
	for _, want := range []string{
		"Offered downloads", "tc_gt86", "mods.example.com",
		"ks_mazda_miata", "Kunos content: players get it from Steam",
		"Players must already have", "magione",
		"EnableServerDetails: true",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(page, "secret/path.7z") {
		t.Error("page shows the full link, want the host only")
	}
}

func TestContentCardExplainsDownloadsOff(t *testing.T) {
	e := newEnvWith(t, web.Options{
		Content:   func() web.ContentView { return web.ContentView{} },
		Downloads: func() web.DownloadsView { return web.DownloadsView{Off: "no cfg/hostd-downloads.json"} },
	})
	if page := e.get("/").body; !strings.Contains(page, "no cfg/hostd-downloads.json") {
		t.Fatalf("page lacks the reason downloads are off")
	}
	if page := newEnv(t).get("/").body; strings.Contains(page, "Offered downloads") {
		t.Fatal("page shows downloads without the Downloads option")
	}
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
			reach := &fakeReach{}
			e := newEnvWith(t, web.Options{Reachability: reach})
			token := e.token()
			switch tc.token {
			case "-":
				token = ""
			case "":
			default:
				token = tc.token
			}
			for _, action := range []string{"start", "/reachability/check"} {
				req := e.postReq(action, token)
				if tc.edit != nil {
					tc.edit(req)
				}
				if res := e.do(req); res.code != tc.code {
					t.Fatalf("%s: code = %d, want %d", action, res.code, tc.code)
				}
			}
			if s := e.sup.Status(); s.State != lc.Stopped || s.Gen != 0 {
				t.Fatalf("supervisor got a command: %v gen %d", s.State, s.Gen)
			}
			if reach.calls() != 0 {
				t.Fatalf("reachability ran %d checks", reach.calls())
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
		for _, path := range []string{"/", "/api/status", "/api/content", "/metrics", "/static/app.js"} {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
			req.Host = h
			if res := e.do(req); res.code != http.StatusMisdirectedRequest {
				t.Errorf("Host %q %s: code %d, want 421", h, path, res.code)
			}
		}
	}
}

func TestTailnetHostHeaderAndActions(t *testing.T) {
	const tailnetHost = "100.101.102.103"
	e := newEnvWith(t, web.Options{TailnetHost: tailnetHost})

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	req.Host = tailnetHost + ":8080"
	if res := e.do(req); res.code != http.StatusOK {
		t.Fatalf("GET with tailnet Host: code %d, want 200", res.code)
	}

	token := e.token()
	req = e.postReq("start", token)
	req.Host = tailnetHost + ":8080"
	req.Header.Del("Sec-Fetch-Site")
	req.Header.Set("Origin", "http://"+tailnetHost+":8080")
	if res := e.do(req); res.code != http.StatusSeeOther {
		t.Fatalf("same-origin POST with tailnet Host: code %d, want 303", res.code)
	}

	for _, tc := range []struct {
		name   string
		origin string
		token  string
	}{
		{name: "foreign origin", origin: "http://100.101.102.104:8080", token: token},
		{name: "missing token", origin: "http://" + tailnetHost + ":8080"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := e.postReq("start", tc.token)
			req.Host = tailnetHost + ":8080"
			req.Header.Del("Sec-Fetch-Site")
			req.Header.Set("Origin", tc.origin)
			if res := e.do(req); res.code != http.StatusForbidden {
				t.Fatalf("POST with %s: code %d, want 403", tc.name, res.code)
			}
		})
	}
}

func TestTailnetHostGuardRequiresExactConfiguredIP(t *testing.T) {
	e := newEnvWith(t, web.Options{TailnetHost: "100.101.102.103"})
	for _, h := range []string{"100.101.102.104:8080", "100.64.0.1:8080"} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
		req.Host = h
		if res := e.do(req); res.code != http.StatusMisdirectedRequest {
			t.Errorf("Host %q: code %d, want 421", h, res.code)
		}
	}
	e = newEnv(t)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	req.Host = "100.101.102.103:8080"
	if res := e.do(req); res.code != http.StatusMisdirectedRequest {
		t.Errorf("unconfigured tailnet Host: code %d, want 421", res.code)
	}

	e = newEnvWith(t, web.Options{TailnetHost: "fd7a:115c:a1e0::1"})
	req = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	req.Host = "[fd7a:115c:a1e0::1]:8080"
	if res := e.do(req); res.code != http.StatusOK {
		t.Errorf("bracketed IPv6 tailnet Host: code %d, want 200", res.code)
	}
}

func TestTailnetWarningBannerVisibility(t *testing.T) {
	const warning = "This screen is reachable from your tailnet. It has no login, so anyone on your tailnet can start and stop the server."
	for _, tc := range []struct {
		name       string
		tailnet    string
		wantBanner bool
	}{
		{name: "loopback", wantBanner: false},
		{name: "tailnet", tailnet: "100.101.102.103", wantBanner: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnvWith(t, web.Options{TailnetHost: tc.tailnet})
			page := e.get("/").body
			if got := strings.Contains(page, warning); got != tc.wantBanner {
				t.Fatalf("warning banner visible = %t, want %t", got, tc.wantBanner)
			}
			if tc.wantBanner && !strings.Contains(page, `role="status"`) {
				t.Fatal("tailnet warning banner has no status role")
			}
		})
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
	for path, ctype := range map[string]string{"/static/app.js": "text/javascript", "/static/app.css": "text/css", "/static/tokens.css": "text/css", "/static/base.css": "text/css"} {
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
	tests := []struct {
		addr              string
		allowTailnet      bool
		wantErr           bool
		wantTailnetRanges bool
	}{
		{addr: "127.0.0.1:8080"},
		{addr: "[::1]:8080"},
		{addr: "localhost:9000"},
		{addr: "127.0.0.1:0"},
		{addr: "127.1.2.3:80"},
		{addr: "127.0.0.1:8080", allowTailnet: true},
		{addr: "100.101.102.103:8080", wantErr: true},
		{addr: "100.101.102.103:8080", allowTailnet: true},
		{addr: "[fd7a:115c:a1e0::1]:8080", allowTailnet: true},
		{addr: "[::ffff:100.101.102.103]:8080", allowTailnet: true},
		{addr: ":8080", wantErr: true},
		{addr: ":8080", allowTailnet: true, wantErr: true, wantTailnetRanges: true},
		{addr: "0.0.0.0:8080", wantErr: true},
		{addr: "0.0.0.0:8080", allowTailnet: true, wantErr: true, wantTailnetRanges: true},
		{addr: "[::]:8080", wantErr: true},
		{addr: "[::]:8080", allowTailnet: true, wantErr: true, wantTailnetRanges: true},
		{addr: "192.168.1.5:80", wantErr: true},
		{addr: "192.168.1.5:80", allowTailnet: true, wantErr: true, wantTailnetRanges: true},
		{addr: "8.8.8.8:80", wantErr: true},
		{addr: "8.8.8.8:80", allowTailnet: true, wantErr: true, wantTailnetRanges: true},
		{addr: "100.63.255.255:80", allowTailnet: true, wantErr: true, wantTailnetRanges: true},
		{addr: "100.128.0.1:80", allowTailnet: true, wantErr: true, wantTailnetRanges: true},
		{addr: "example.com:80", wantErr: true},
		{addr: "example.com:80", allowTailnet: true, wantErr: true, wantTailnetRanges: true},
		{addr: "127.0.0.1", wantErr: true},
		{addr: "127.0.0.1:http", wantErr: true},
		{addr: "localhost:99999", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.addr, func(t *testing.T) {
			err := web.ValidateListenAddr(tc.addr, tc.allowTailnet)
			if (err != nil) != tc.wantErr {
				t.Fatalf("ValidateListenAddr(%q, %t) error = %v, wantErr %t", tc.addr, tc.allowTailnet, err, tc.wantErr)
			}
			if tc.wantTailnetRanges && err != nil {
				if !strings.Contains(err.Error(), "100.64.0.0/10") || !strings.Contains(err.Error(), "fd7a:115c:a1e0::/48") {
					t.Errorf("error %q does not name allowed Tailscale ranges", err)
				}
			}
			if tc.addr == "100.101.102.103:8080" && !tc.allowTailnet && err != nil {
				const want = `listen address "100.101.102.103:8080": host must be loopback (127.0.0.1, ::1 or localhost); the admin screen has no login`
				if err.Error() != want {
					t.Errorf("default rejection = %q, want unchanged error %q", err, want)
				}
			}
		})
	}
}

func TestPagesLinkTheSharedStylesheets(t *testing.T) {
	e := newEnv(t)
	for _, path := range []string{"/", "/config"} {
		res := e.get(path)
		for _, sheet := range []string{"tokens.css", "base.css", "app.css"} {
			if !strings.Contains(res.body, `<link rel="stylesheet" href="/static/`+sheet+`">`) {
				t.Errorf("%s does not link %s", path, sheet)
			}
		}
	}
}

func TestReachabilityFromBeforeTheRunIsLabelled(t *testing.T) {
	before := time.Now().Add(-time.Minute)
	reach := &fakeReach{latest: reachability.Report{
		State:     reachability.Unreachable,
		Checks:    []reachability.Check{{Name: "TCP 9600", Detail: "connection refused"}},
		CheckedAt: before,
	}}
	e := newEnvWith(t, web.Options{Reachability: reach})
	if page := e.get("/").body; strings.Contains(page, "checked before the server started") {
		t.Fatal("a stopped server has no run for the result to predate")
	}
	e.running()
	page := e.get("/").body
	if !strings.Contains(page, "checked before the server started") || !strings.Contains(page, `class="pill pill-sm tone-unknown"`) {
		t.Fatal("a result from before the run must be labelled and not shown as this run's verdict")
	}
	var got struct{ Reachability struct{ BeforeRun bool } }
	if err := json.Unmarshal([]byte(e.get("/api/status").body), &got); err != nil || !got.Reachability.BeforeRun {
		t.Fatalf("status beforeRun = %v, %v", got.Reachability.BeforeRun, err)
	}

	reach.mu.Lock()
	reach.latest.CheckedAt = time.Now()
	reach.mu.Unlock()
	if page := e.get("/").body; strings.Contains(page, "checked before the server started") {
		t.Fatal("a result from this run must not carry the label")
	}
}
