package portal_test

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/auth/authtest"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/portal"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

// fakeServers is the live agent state a test controls, so the Servers page can
// be exercised without a real hostd.
type fakeServers struct {
	mu     sync.Mutex
	views  map[string]agents.View
	conn   map[string]bool
	result agents.Result
	err    error
	sent   []string
	invs   map[string]agents.Inventory
	joins  map[string]agents.JoinInfo
	counts map[string]agents.Players
	// rosters is who each server lists; absent is unknown, as an older hostd.
	rosters map[string]agent.Roster
	// current is the session each server reports it runs; absent is unknown.
	current map[string]string
	// guards is what the restart guard knows: absent means the count is unknown.
	guards  map[string]int
	cfgs    map[string]agents.ConfigInfo
	ais     map[string]agent.AICapability
	applies []applyCall
	copies  []copyCall
	onApply func(servercfg.Match)
	// host, when set, answers applies and AI line copies the way a real hostd
	// would, in place of result and err.
	host fakeHost
	// strict makes the fake behave like hostd: an apply based on a version
	// other than the one the server reported last is refused as stale.
	strict bool
}

// fakeHost is the hostd behind the fake channel, when a test needs one.
type fakeHost interface {
	apply(servercfg.Match) (agents.Result, error)
	copyAI(track, layout string) (agents.Result, error)
}

// applyCall is one match the portal sent to a server.
type applyCall struct {
	ID    string
	Match servercfg.Match
	Base  string
	Allow bool
}

// copyCall is one AI line copy the portal sent to a server.
type copyCall struct {
	ID     string
	Track  string
	Layout string
}

func newFakeServers() *fakeServers {
	return &fakeServers{views: map[string]agents.View{}, conn: map[string]bool{}, invs: map[string]agents.Inventory{}, joins: map[string]agents.JoinInfo{}, counts: map[string]agents.Players{}, rosters: map[string]agent.Roster{}, current: map[string]string{}, guards: map[string]int{}, cfgs: map[string]agents.ConfigInfo{}}
}

func (f *fakeServers) View(id string) agents.View {
	f.mu.Lock()
	defer f.mu.Unlock()
	if v, ok := f.views[id]; ok {
		return v
	}
	return agents.View{State: agents.Unknown}
}

func (f *fakeServers) Connected(id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.conn[id]
}

func (f *fakeServers) Send(_ context.Context, id, action string) (agents.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, id+"/"+action)
	return f.result, f.err
}

func (f *fakeServers) RaceControl(_ context.Context, id, action string) (agents.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, id+"/"+action)
	return f.result, f.err
}

// LiveCommand answers like agents.Service: refused when the reported config
// does not offer the command, else the next answer.
func (f *fakeServers) LiveCommand(_ context.Context, id string, c agent.LiveCommand) (agents.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if l := f.cfgs[id].Live; l == nil || !l.Offers(c.Command) {
		return agents.Result{}, agents.ErrLiveOff
	}
	if c.Slot != nil {
		r, ok := f.rosters[id]
		if p, found := r.Player(*c.Slot); !ok || !found || p.Name != c.Name {
			return agents.Result{}, agents.ErrPlayerChanged
		}
	}
	f.sent = append(f.sent, id+"/live:"+c.Describe())
	return f.result, f.err
}

func (f *fakeServers) Roster(id string) (agent.Roster, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.rosters[id]
	return r, ok
}

func (f *fakeServers) Inventory(id string) (agents.Inventory, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	inv, ok := f.invs[id]
	return inv, ok
}

func (f *fakeServers) Join(id string) (agents.JoinInfo, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	j, ok := f.joins[id]
	return j, ok
}

func (f *fakeServers) Players(id string) (agents.Players, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.counts[id]
	return p, ok
}

func (f *fakeServers) CurrentSession(id string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.current[id]
	return s, ok
}

// reportSession makes a server report the session it runs.
func (f *fakeServers) reportSession(id, session string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.current[id] = session
}

// RestartCheck mirrors agents.Service.RestartCheck over the guards a test sets.
func (f *fakeServers) RestartCheck(id string, confirmedPlayers int, confirmed bool) (bool, int, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch f.views[id].State {
	case "Stopped", "Failed", "Stopping":
		return false, 0, false // fresh and idle: nothing to drop
	}
	n, known := f.guards[id]
	switch {
	case !known:
		return !confirmed, 0, false
	case n == 0:
		return false, 0, true
	}
	return !confirmed || n > confirmedPlayers, n, true
}

// reportPlayers makes a server report a player count, which also guards it.
func (f *fakeServers) reportPlayers(id string, online, slots int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.counts[id] = agents.Players{Online: online, Max: slots}
	f.guards[id] = online
}

// forgetPlayers makes the count unknown for display and for the guard.
func (f *fakeServers) forgetPlayers(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.counts, id)
	delete(f.guards, id)
}

// guardPlayers keeps the guard at n while the display shows no count: a
// count that went unknown within the grace window.
func (f *fakeServers) guardPlayers(id string, n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.counts, id)
	f.guards[id] = n
}

func (f *fakeServers) Config(id string) (agents.ConfigInfo, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.cfgs[id]
	return c, ok
}

func (f *fakeServers) ApplyIfVersion(_ context.Context, id string, m servercfg.Match, base string, allow bool) (agents.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.applies = append(f.applies, applyCall{ID: id, Match: m, Base: base, Allow: allow})
	if f.strict && f.cfgs[id].Version != base {
		return agents.Result{Outcome: "Rejected", Problems: []string{agent.StaleProblem}}, nil
	}
	if f.onApply != nil {
		f.onApply(m)
	}
	if f.host != nil {
		return f.host.apply(m)
	}
	return f.result, f.err
}

// AI is the optional capability reader of the portal's channel.
func (f *fakeServers) AI(id string) (agent.AICapability, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.ais[id]
	return c, ok
}

// reportAI makes a server report an AI capability.
func (f *fakeServers) reportAI(id string, c agent.AICapability) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ais == nil {
		f.ais = map[string]agent.AICapability{}
	}
	f.ais[id] = c
}

// reportConfig makes a server have a reported config.
func (f *fakeServers) reportConfig(id string, c agent.Config) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cfgs[id] = agents.ConfigInfo{Config: c}
}

func (f *fakeServers) CopyAI(_ context.Context, id, track, layout string) (agents.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.copies = append(f.copies, copyCall{ID: id, Track: track, Layout: layout})
	if f.host != nil {
		return f.host.copyAI(track, layout)
	}
	return f.result, f.err
}

func (f *fakeServers) copiesSent() []copyCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]copyCall(nil), f.copies...)
}

func (f *fakeServers) applied() []applyCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]applyCall(nil), f.applies...)
}

// reportJoin makes a server have join info.
func (f *fakeServers) reportJoin(id string, j agent.Join) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.joins[id] = agents.JoinInfo{Join: j}
}

// reportInventory makes a server have a complete inventory.
func (f *fakeServers) reportInventory(id string, inv agents.Inventory) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.invs[id] = inv
}

// report makes a server report state as connected.
func (f *fakeServers) report(id, state string, seen time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.views[id] = agents.View{State: state, LastSeen: seen}
	f.conn[id] = true
}

// answer makes the next Send return res and err.
func (f *fakeServers) answer(res agents.Result, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.result, f.err = res, err
}

func (f *fakeServers) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.sent...)
}

// serversEnv is the portal behind sign-in with a fake agent channel.
type serversEnv struct {
	*env
	channel *fakeServers
}

func newServersEnv(t *testing.T, member bool) *serversEnv {
	t.Helper()
	ch := newFakeServers()
	e := newEnvServers(t, member, portal.WithServers(ch))
	return &serversEnv{env: e, channel: ch}
}

// addServer stores an enrolled server for tenantID, as a platform admin's
// enrollment would.
func (e *serversEnv) addServer(id, name string, tenantID int64) {
	e.t.Helper()
	err := e.db.CreateAgent(e.t.Context(), store.Agent{
		ID: id, Name: name, SecretHash: []byte{1}, TenantID: tenantID, CreatedAt: time.Now(),
	})
	if err != nil {
		e.t.Fatal(err)
	}
}

// otherTenant returns a tenant the signed-in user does not belong to, by
// signing in another user through the API. The agents table's foreign key on
// tenant_id means a cross-tenant test needs a tenant that really exists.
func (e *serversEnv) otherTenant() int64 {
	e.t.Helper()
	token := e.idp.Sign(authtest.TokenSpec{
		Audience: authtest.AccessAudience, Subject: "bob", Email: "bob@example.com", Name: "Bob",
	})
	req := httptest.NewRequestWithContext(e.t.Context(), http.MethodGet, "/api/tenants", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	var items []struct {
		ID int64 `json:"id"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &items) != nil || len(items) != 1 {
		e.t.Fatalf("other user's tenants = %d %q", rec.Code, rec.Body.String())
	}
	return items[0].ID
}

func TestServersPageShowsEachServerWithItsLiveStatus(t *testing.T) {
	e := newServersEnv(t, false)
	e.addServer("srv-1", "vm-1", 1)
	seen := time.Date(2026, 12, 11, 9, 30, 0, 0, time.UTC)
	e.channel.report("srv-1", "Running", seen)

	code, body := e.get("/portal/servers", nil)
	if code != http.StatusOK {
		t.Fatalf("/portal/servers = %d", code)
	}
	for _, want := range []string{"vm-1", "Running", "Connected: yes", "connected", "ready", "reachable",
		`aria-live="polite"`, `role="region"`, seen.Format(time.RFC3339)} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(body, "No server yet") {
		t.Error("a tenant with a server shows the empty state")
	}
}

// A server that never reported is Unknown and disconnected: the page never
// invents Running.
func TestServersPageShowsUnknownWhenNothingWasObserved(t *testing.T) {
	e := newServersEnv(t, false)
	e.addServer("srv-1", "vm-1", 1)

	_, body := e.get("/portal/servers", nil)
	if !strings.Contains(body, ">Unknown<") {
		t.Errorf("page does not show Unknown: %s", body)
	}
	if strings.Contains(body, ">Running<") {
		t.Error("the page shows Running without an observed state")
	}
	if !strings.Contains(body, "Connected: no") {
		t.Error("the page does not show the server as disconnected")
	}
}

func TestServersPageWithoutAServerSaysWhatIsMissing(t *testing.T) {
	e := newServersEnv(t, false)
	_, body := e.get("/portal/servers", nil)
	if !strings.Contains(body, "No server yet. A platform admin enrolls one (issue #61).") {
		t.Errorf("empty page = %s", body)
	}
}

func TestOwnerSeesStartAndStopAndMemberSeesNeither(t *testing.T) {
	owner := newServersEnv(t, false)
	owner.addServer("srv-1", "vm-1", 1)
	member := newServersEnv(t, true)
	member.addServer("srv-1", "vm-1", 1)

	_, ownerBody := owner.get("/portal/servers", nil)
	_, memberBody := member.get("/portal/servers", nil)

	for _, want := range []string{
		`action="/portal/servers/srv-1/start`, `action="/portal/servers/srv-1/stop`,
		`aria-label="Start vm-1"`, `aria-label="Stop vm-1"`, "hx-post",
	} {
		if !strings.Contains(ownerBody, want) {
			t.Errorf("owner page lacks %q", want)
		}
		if strings.Contains(memberBody, want) {
			t.Errorf("member page contains %q", want)
		}
	}
	if !strings.Contains(memberBody, "vm-1") || !strings.Contains(memberBody, "Unknown") {
		t.Error("a member still sees the server's status")
	}
}

func TestMemberCannotCommandAServer(t *testing.T) {
	e := newServersEnv(t, true)
	e.addServer("srv-1", "vm-1", 1)

	for name, hdr := range map[string]map[string]string{"page": nil, "htmx": {"HX-Request": "true"}} {
		rec := e.post("/portal/servers/srv-1/start?tenant=1", url.Values{}, hdr)
		if rec.Code != http.StatusForbidden {
			t.Errorf("member POST (%s) = %d, want 403", name, rec.Code)
		}
	}
	if calls := e.channel.calls(); len(calls) != 0 {
		t.Fatalf("member reached the agent: %v", calls)
	}
}

func TestNonMemberGets404ForThePageFragmentAndCommand(t *testing.T) {
	e := newServersEnv(t, false)
	e.addServer("srv-1", "vm-1", 1)

	targets := []string{
		"/portal/servers?tenant=999",
		"/portal/servers/status?tenant=999",
	}
	for _, target := range targets {
		if code, _ := e.get(target, nil); code != http.StatusNotFound {
			t.Errorf("%s = %d, want 404", target, code)
		}
	}
	if rec := e.post("/portal/servers/srv-1/start?tenant=999", url.Values{}, nil); rec.Code != http.StatusNotFound {
		t.Errorf("POST for another tenant = %d, want 404", rec.Code)
	}
}

func TestCommandForAnotherTenantsServerIs404AndNeverSent(t *testing.T) {
	e := newServersEnv(t, false)
	foreign := e.otherTenant()
	e.addServer("srv-foreign", "vm-other", foreign)

	// Targeting the caller's own tenant while naming another tenant's server.
	rec := e.post("/portal/servers/srv-foreign/start?tenant=1", url.Values{}, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("commanding another tenant's server = %d, want 404", rec.Code)
	}
	// Targeting the other tenant outright is refused before the server is read.
	other := e.post("/portal/servers/srv-foreign/start?tenant="+strconv.FormatInt(foreign, 10), url.Values{}, nil)
	if other.Code != http.StatusNotFound {
		t.Fatalf("commanding under another tenant = %d, want 404", other.Code)
	}
	if calls := e.channel.calls(); len(calls) != 0 {
		t.Fatalf("a cross-tenant command reached the agent: %v", calls)
	}
	if rec := e.post("/portal/servers/nope/start?tenant=1", url.Values{}, nil); rec.Code != http.StatusNotFound {
		t.Errorf("unknown server = %d, want 404", rec.Code)
	}
}

func TestOwnerCommandsAServerWithAndWithoutHtmx(t *testing.T) {
	e := newServersEnv(t, false)
	e.addServer("srv-1", "vm-1", 1)
	e.channel.answer(agents.Result{OK: true, Outcome: "started"}, nil)

	rec := e.post("/portal/servers/srv-1/start?tenant=1", url.Values{}, map[string]string{"HX-Request": "true"})
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "<html") {
		t.Fatalf("htmx command = %d, want a card fragment", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Start sent: started") {
		t.Errorf("htmx card lacks the result: %s", rec.Body.String())
	}

	e.channel.answer(agents.Result{OK: true, Outcome: "stopped"}, nil)
	e.channel.report("srv-1", "Stopped", time.Now()) // an idle server needs no confirmation
	plain := e.post("/portal/servers/srv-1/stop?tenant=1", url.Values{}, nil)
	if plain.Code != http.StatusOK || !strings.Contains(plain.Body.String(), "<html") {
		t.Fatalf("plain command = %d, want the full page", plain.Code)
	}
	if !strings.Contains(plain.Body.String(), "Stop sent: stopped") {
		t.Error("a plain form post shows no result")
	}
	if calls := e.channel.calls(); len(calls) != 2 || calls[0] != "srv-1/start" || calls[1] != "srv-1/stop" {
		t.Fatalf("sent = %v, want start then stop", calls)
	}
}

func TestCommandResultsMapToExactMessages(t *testing.T) {
	e := newServersEnv(t, false)
	e.addServer("srv-1", "vm-1", 1)
	cases := []struct {
		name string
		res  agents.Result
		err  error
		want string
	}{
		{"ok", agents.Result{OK: true, Outcome: "started"}, nil, "Start sent: started"},
		{"not connected", agents.Result{}, agents.ErrNotConnected, "Not sent: the server is not connected."},
		{"outcome unknown", agents.Result{}, agents.ErrOutcomeUnknown, "Sent, but no answer came back. It may have run; check the status."},
		{"revoked", agents.Result{}, agents.ErrRevoked, "Refused: this server's credential was revoked."},
		{"busy", agents.Result{}, agents.ErrBusy, "Busy: another command is still running."},
		{"refused", agents.Result{OK: false, Error: "no server config"}, nil, "Refused: no server config"},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			e.channel.answer(tt.res, tt.err)
			rec := e.post("/portal/servers/srv-1/start?tenant=1", url.Values{}, map[string]string{"HX-Request": "true"})
			if rec.Code != http.StatusOK {
				t.Fatalf("POST = %d", rec.Code)
			}
			if !strings.Contains(rec.Body.String(), html.EscapeString(tt.want)) {
				t.Errorf("card = %s, want %q", rec.Body.String(), tt.want)
			}
			// A result never claims the server is Running.
			if strings.Contains(rec.Body.String(), ">Running<") {
				t.Error("a command result showed Running")
			}
		})
	}
}

func TestCommandFailureStillSaysOnlyTheObservedState(t *testing.T) {
	e := newServersEnv(t, false)
	e.addServer("srv-1", "vm-1", 1)
	e.channel.answer(agents.Result{}, errors.New("transport exploded"))

	rec := e.post("/portal/servers/srv-1/start?tenant=1", url.Values{}, map[string]string{"HX-Request": "true"})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Refused: the command could not be sent.") {
		t.Fatalf("card = %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), ">Unknown<") {
		t.Error("the card does not fall back to the observed state")
	}
}

func TestStatusFragmentRendersStateAndChecks(t *testing.T) {
	e := newServersEnv(t, false)
	e.addServer("srv-1", "vm-1", 1)
	seen := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	e.channel.report("srv-1", "Running", seen)

	rec := e.getRec("/portal/servers/status?tenant=1", map[string]string{"HX-Request": "true"})
	body := rec.Body.String()
	if rec.Code != http.StatusOK || strings.Contains(body, "<html") {
		t.Fatalf("fragment = %d, want a bare fragment", rec.Code)
	}
	for _, want := range []string{
		`id="status-srv-1"`, `aria-live="polite"`, `hx-trigger="every 5s"`,
		"Running", "Connected: yes",
		`class="check check-pass"`, `class="check check-retry"`,
		"the server is running", "not reported over the channel yet",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("fragment lacks %q: %s", want, body)
		}
	}
	if strings.Contains(body, `class="check check-fail"`) {
		t.Error("a connected server reports a failed check")
	}
	// The fragment never carries commands.
	for _, forbidden := range []string{"<form", "hx-post", "Start</button>"} {
		if strings.Contains(body, forbidden) {
			t.Errorf("status fragment contains %q", forbidden)
		}
	}
}

func TestStatusFragmentRendersTheUnknownStateWithoutFakingRunning(t *testing.T) {
	e := newServersEnv(t, false)
	e.addServer("srv-1", "vm-1", 1)

	rec := e.getRec("/portal/servers/status?tenant=1", map[string]string{"HX-Request": "true"})
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, ">Unknown<") {
		t.Fatalf("fragment = %d %s", rec.Code, body)
	}
	if strings.Contains(body, ">Running<") {
		t.Error("an unreported server reads as Running")
	}
	if !strings.Contains(body, `class="check check-fail"`) {
		t.Error("an unreported server does not fail the connected check")
	}
}

func TestStatusFragmentCarriesTheSecurityHeaders(t *testing.T) {
	e := newServersEnv(t, false)
	e.addServer("srv-1", "vm-1", 1)

	rec := e.getRec("/portal/servers/status?tenant=1", map[string]string{"HX-Request": "true"})
	h := rec.Header()
	if !strings.Contains(h.Get("Content-Security-Policy"), "script-src 'self'") ||
		strings.Contains(h.Get("Content-Security-Policy"), "unsafe-inline") {
		t.Errorf("CSP = %q", h.Get("Content-Security-Policy"))
	}
	if h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Referrer-Policy") != "same-origin" {
		t.Errorf("headers = %v", h)
	}
	if h.Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", h.Get("Cache-Control"))
	}
	if !strings.HasPrefix(h.Get("Content-Type"), "text/html") {
		t.Errorf("Content-Type = %q", h.Get("Content-Type"))
	}
}

func TestServersPageCommandsAreLabelledWithTheServerName(t *testing.T) {
	e := newServersEnv(t, false)
	e.addServer("srv-1", "race-night", 1)

	_, body := e.get("/portal/servers", nil)
	for _, want := range []string{`aria-label="Start race-night"`, `aria-label="Stop race-night"`} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if !strings.Contains(body, `aria-labelledby="server-title-srv-1"`) {
		t.Error("the server's card is not labelled by its heading")
	}
}

func TestReachableCheckShowsTheReportedResult(t *testing.T) {
	for name, tc := range map[string]struct {
		reach *agent.JoinReach
		class string
		text  string
	}{
		"reachable": {&agent.JoinReach{State: "Reachable"}, "check-pass", "players on the tailnet can reach the server"},
		"unreachable": {&agent.JoinReach{State: "Unreachable", Checks: []agent.JoinCheck{
			{Name: "TCP 100.64.0.1:9600", State: agent.CheckFail, Detail: "connection refused"}}}, "check-fail", "connection refused"},
		"unknown":   {&agent.JoinReach{State: "Unknown"}, "check-retry", "not reported over the channel yet"},
		"no report": {nil, "check-retry", "not reported over the channel yet"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newServersEnv(t, false)
			e.addServer("srv-1", "vm-1", 1)
			e.channel.report("srv-1", "Running", time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC))
			e.channel.reportJoin("srv-1", agent.Join{ServerName: "Night", Reach: tc.reach})
			body := e.getRec("/portal/servers/status?tenant=1", map[string]string{"HX-Request": "true"}).Body.String()
			at := strings.Index(body, ">reachable<")
			row := body[strings.LastIndex(body[:at], "<li"):]
			row, _, _ = strings.Cut(row, "</li>")
			if !strings.Contains(row, tc.class) || !strings.Contains(row, tc.text) {
				t.Errorf("reachable row lacks %q and %q: %s", tc.class, tc.text, row)
			}
		})
	}
}

func TestReachableCheckWithoutJoinInfoIsNotReported(t *testing.T) {
	e := newServersEnv(t, false)
	e.addServer("srv-1", "vm-1", 1)
	e.channel.report("srv-1", "Running", time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC))
	body := e.getRec("/portal/servers/status?tenant=1", map[string]string{"HX-Request": "true"}).Body.String()
	if strings.Count(body, "not reported over the channel yet") < 1 || strings.Contains(body, "players on the tailnet") {
		t.Errorf("no join info must read as not reported: %s", body)
	}
}

func TestCardShowsThePlayerCountOnlyWhileRunningAndKnown(t *testing.T) {
	e := newServersEnv(t, true) // a member reads it too
	e.addServer("srv-1", "vm-1", 1)
	seen := time.Now()
	e.channel.report("srv-1", "Running", seen)
	if _, body := e.get("/portal/servers", nil); strings.Contains(body, "players-count") {
		t.Fatalf("a count with none reported: %s", body)
	}
	e.channel.reportPlayers("srv-1", 3, 18)
	_, body := e.get("/portal/servers", nil)
	if !strings.Contains(body, "3 / 18 players") {
		t.Fatalf("card lacks the count: %s", body)
	}
	rec := e.getRec("/portal/servers/status?tenant=1", map[string]string{"HX-Request": "true"})
	if !strings.Contains(rec.Body.String(), "3 / 18 players") {
		t.Fatalf("the polling fragment lacks the count: %s", rec.Body.String())
	}
	e.channel.reportPlayers("srv-1", 1, 18)
	if _, body := e.get("/portal/servers", nil); !strings.Contains(body, "1 / 18 player<") {
		t.Fatalf("singular: %s", body)
	}
	e.channel.report("srv-1", "Stopped", seen)
	if _, body := e.get("/portal/servers", nil); strings.Contains(body, "/ 18") {
		t.Fatalf("a stopped server shows players: %s", body)
	}
}

func TestStopWithPlayersNeedsConfirmationServerSide(t *testing.T) {
	for name, hdr := range map[string]map[string]string{"page": nil, "htmx": {"HX-Request": "true"}} {
		t.Run(name, func(t *testing.T) {
			e := newServersEnv(t, false)
			e.addServer("srv-1", "vm-1", 1)
			e.channel.report("srv-1", "Running", time.Now())
			e.channel.reportPlayers("srv-1", 2, 10)
			e.channel.answer(agents.Result{OK: true, Outcome: "stopped"}, nil)

			rec := e.post("/portal/servers/srv-1/stop?tenant=1", url.Values{}, hdr)
			body := rec.Body.String()
			if rec.Code != http.StatusOK || !strings.Contains(body, "Stop now? 2 players will be dropped.") {
				t.Fatalf("unconfirmed stop = %d %s", rec.Code, body)
			}
			if !strings.Contains(body, `name="confirm" value="1"`) {
				t.Errorf("no confirm form: %s", body)
			}
			if calls := e.channel.calls(); len(calls) != 0 {
				t.Fatalf("an unconfirmed stop reached the agent: %v", calls)
			}
			for _, bad := range []string{"0", "", "yes"} {
				e.post("/portal/servers/srv-1/stop?tenant=1", url.Values{"confirm": {bad}}, hdr)
			}
			if calls := e.channel.calls(); len(calls) != 0 {
				t.Fatalf("a bogus confirm reached the agent: %v", calls)
			}

			rec = e.post("/portal/servers/srv-1/stop?tenant=1", url.Values{"confirm": {"1"}, "players": {"2"}}, hdr)
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Stop sent: stopped") {
				t.Fatalf("confirmed stop = %d %s", rec.Code, rec.Body.String())
			}
			if calls := e.channel.calls(); len(calls) != 1 || calls[0] != "srv-1/stop" {
				t.Fatalf("sent = %v", calls)
			}
		})
	}
}

func TestStopWithZeroPlayersNeedsNoConfirmation(t *testing.T) {
	e := newServersEnv(t, false)
	e.addServer("srv-1", "vm-1", 1)
	e.channel.report("srv-1", "Running", time.Now())
	e.channel.answer(agents.Result{OK: true, Outcome: "stopped"}, nil)
	e.channel.reportPlayers("srv-1", 0, 10)
	if rec := e.post("/portal/servers/srv-1/stop?tenant=1", url.Values{}, nil); !strings.Contains(rec.Body.String(), "Stop sent: stopped") {
		t.Fatalf("stop with zero players: %s", rec.Body.String())
	}
}

func TestStopWithUnknownPlayersFailsSafe(t *testing.T) {
	e := newServersEnv(t, false)
	e.addServer("srv-1", "vm-1", 1)
	e.channel.report("srv-1", "Running", time.Now())
	e.channel.answer(agents.Result{OK: true, Outcome: "stopped"}, nil)
	e.channel.forgetPlayers("srv-1")

	rec := e.post("/portal/servers/srv-1/stop?tenant=1", url.Values{}, nil)
	if !strings.Contains(rec.Body.String(), "Stop now? Players may be connected.") {
		t.Fatalf("unknown count: %s", rec.Body.String())
	}
	if calls := e.channel.calls(); len(calls) != 0 {
		t.Fatalf("an unconfirmed stop with unknown players reached the agent: %v", calls)
	}
	e.post("/portal/servers/srv-1/stop?tenant=1", url.Values{"confirm": {"1"}}, nil)
	if calls := e.channel.calls(); len(calls) != 1 {
		t.Fatalf("sent = %v, want the confirmed stop", calls)
	}
}

func TestStopUsesTheGuardedCountWhileTheDisplayedOneIsUnknown(t *testing.T) {
	e := newServersEnv(t, false)
	e.addServer("srv-1", "vm-1", 1)
	e.channel.report("srv-1", "Running", time.Now())
	e.channel.guardPlayers("srv-1", 18)

	_, page := e.get("/portal/servers", nil)
	if strings.Contains(page, "/ 18") {
		t.Fatal("the card shows a count the server no longer reports")
	}
	rec := e.post("/portal/servers/srv-1/stop?tenant=1", url.Values{}, nil)
	if !strings.Contains(rec.Body.String(), "Stop now? 18 players will be dropped.") || len(e.channel.calls()) != 0 {
		t.Fatalf("guarded stop: %s", rec.Body.String())
	}
}

func TestConfirmationIsTiedToTheCountItShowed(t *testing.T) {
	e := newServersEnv(t, false)
	e.addServer("srv-1", "vm-1", 1)
	e.channel.report("srv-1", "Running", time.Now())
	e.channel.answer(agents.Result{OK: true, Outcome: "stopped"}, nil)
	e.channel.reportPlayers("srv-1", 2, 10)

	rec := e.post("/portal/servers/srv-1/stop?tenant=1", url.Values{}, nil)
	if !strings.Contains(rec.Body.String(), `name="players" value="2"`) {
		t.Fatalf("the confirm form does not carry the count: %s", rec.Body.String())
	}
	e.channel.reportPlayers("srv-1", 5, 10) // three more joined
	rec = e.post("/portal/servers/srv-1/stop?tenant=1", url.Values{"confirm": {"1"}, "players": {"2"}}, nil)
	if !strings.Contains(rec.Body.String(), "Stop now? 5 players will be dropped.") || !strings.Contains(rec.Body.String(), `name="players" value="5"`) {
		t.Fatalf("a stale confirmation proceeded or did not ask again: %s", rec.Body.String())
	}
	if calls := e.channel.calls(); len(calls) != 0 {
		t.Fatalf("a stale confirmation reached the agent: %v", calls)
	}
	e.post("/portal/servers/srv-1/stop?tenant=1", url.Values{"confirm": {"1"}, "players": {"5"}}, nil)
	if calls := e.channel.calls(); len(calls) != 1 {
		t.Fatalf("sent = %v, want the stop after the fresh confirmation", calls)
	}
	// A confirmation with no count (a hand-made post) counts as zero.
	e.post("/portal/servers/srv-1/stop?tenant=1", url.Values{"confirm": {"1"}}, nil)
	if calls := e.channel.calls(); len(calls) != 1 {
		t.Fatalf("a confirmation without a count proceeded: %v", calls)
	}
}

func TestStartNeverNeedsConfirmationAndMembersStayRefused(t *testing.T) {
	e := newServersEnv(t, false)
	e.addServer("srv-1", "vm-1", 1)
	e.channel.report("srv-1", "Running", time.Now())
	e.channel.reportPlayers("srv-1", 4, 10)
	e.channel.answer(agents.Result{OK: true, Outcome: "NoOp"}, nil)
	if rec := e.post("/portal/servers/srv-1/start?tenant=1", url.Values{}, nil); !strings.Contains(rec.Body.String(), "Start sent: NoOp") {
		t.Fatalf("start = %s", rec.Body.String())
	}

	m := newServersEnv(t, true)
	m.addServer("srv-1", "vm-1", 1)
	m.channel.report("srv-1", "Running", time.Now())
	m.channel.reportPlayers("srv-1", 4, 10)
	for _, confirm := range []string{"", "1"} {
		if rec := m.post("/portal/servers/srv-1/stop?tenant=1", url.Values{"confirm": {confirm}}, nil); rec.Code != http.StatusForbidden {
			t.Errorf("member stop (confirm=%q) = %d, want 403", confirm, rec.Code)
		}
	}
	if calls := m.channel.calls(); len(calls) != 0 {
		t.Fatalf("member reached the agent: %v", calls)
	}
}
