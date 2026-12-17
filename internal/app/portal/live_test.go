package portal_test

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/portal"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
)

// liveConfig is a config from a hostd whose live controls are on, with three
// weathers configured in server_cfg.ini.
func liveConfig() agent.Config {
	c := raceConfig()
	c.Live = &agent.LiveControls{Available: true, Actions: []string{"settime", "setweather", "say", "kick", "ban", "whois"}, Commands: agent.LiveCommands,
		Weathers: []agent.LiveWeather{{ID: 0, Name: "3_clear"}, {ID: 1, Name: "7_heavy_clouds"}, {ID: 2, Name: "4_mid_clear"}}}
	return c
}

// liveServer is a running server with live controls on.
func liveServer(t *testing.T, member bool) *serversEnv {
	t.Helper()
	e := newServersEnv(t, member)
	e.addServer("srv-1", "vm-1", 1)
	e.channel.report("srv-1", "Running", time.Now())
	e.channel.reportConfig("srv-1", liveConfig())
	return e
}

func (e *serversEnv) liveActions() []store.LiveAction {
	e.t.Helper()
	got, err := e.db.RecentLiveActions(e.t.Context(), 1, "srv-1", 50)
	if err != nil {
		e.t.Fatal(err)
	}
	return got
}

func TestOwnerSetsTheTimeAndTheCardShowsTheReply(t *testing.T) {
	e := liveServer(t, false)
	e.channel.answer(agents.Result{OK: true, Outcome: agent.OutcomeConfirmed, Reply: "Time has been set."}, nil)
	rec := e.post("/portal/servers/srv-1/live/time?tenant=1", url.Values{"time": {"13:45"}}, map[string]string{"HX-Request": "true"})
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, `role="status">Time has been set.</p>`) {
		t.Fatalf("set time = %d %s", rec.Code, body)
	}
	if calls := e.channel.calls(); len(calls) != 1 || calls[0] != "srv-1/live:settime 13:45" {
		t.Fatalf("sent = %v", calls)
	}
	acts := e.liveActions()
	if len(acts) != 1 {
		t.Fatalf("audit = %+v", acts)
	}
	a := acts[0]
	if a.Action != "settime" || a.Args != "13:45" || a.Outcome != store.LiveConfirmed || a.Result != "Time has been set." || a.ActorID == 0 || a.ActorName == "" || time.Since(a.CreatedAt) > time.Minute {
		t.Fatalf("audit record = %+v", a)
	}
	if !strings.Contains(body, "Recent live changes") || !strings.Contains(body, "Time: 13:45") || !strings.Contains(body, `live-result-confirmed">Time has been set.`) {
		t.Fatalf("the card does not list the action: %s", body)
	}
}

func TestTheCardOffersTheConfiguredWeathersAndTheLimits(t *testing.T) {
	e := liveServer(t, false)
	_, page := e.get("/portal/servers", nil)
	for _, want := range []string{
		`action="/portal/servers/srv-1/live/time?tenant=1"`, `type="time"`,
		`<option value="0">3_clear (WEATHER_0)</option>`, `<option value="1">7_heavy_clouds (WEATHER_1)</option>`, `<option value="2">4_mid_clear (WEATHER_2)</option>`,
		`maxlength="200"`, `<label for="live-say-srv-1">`, "last until the next restart",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if n := strings.Count(page, "<option value="); n != 3 {
		t.Errorf("%d weather options, want 3", n)
	}
}

func TestOwnerSetsAWeatherAndAnUnknownOneIsRefusedBeforeSending(t *testing.T) {
	e := liveServer(t, false)
	e.channel.answer(agents.Result{OK: true, Outcome: agent.OutcomeConfirmed, Reply: "Weather configuration has been set."}, nil)
	rec := e.post("/portal/servers/srv-1/live/weather?tenant=1", url.Values{"weather": {"1"}}, nil)
	if !strings.Contains(rec.Body.String(), "Weather configuration has been set.") {
		t.Fatalf("set weather = %d %s", rec.Code, rec.Body.String())
	}
	for _, bad := range []string{"5", "-1", "abc", ""} {
		rec := e.post("/portal/servers/srv-1/live/weather?tenant=1", url.Values{"weather": {bad}}, nil)
		if !strings.Contains(rec.Body.String(), "Not sent:") {
			t.Fatalf("weather %q = %s", bad, rec.Body.String())
		}
	}
	if calls := e.channel.calls(); len(calls) != 1 || calls[0] != "srv-1/live:setweather 1" {
		t.Fatalf("sent = %v", calls)
	}
	acts := e.liveActions()
	if len(acts) != 5 || acts[4].Args != "1 (7_heavy_clouds)" || acts[4].Outcome != store.LiveConfirmed || acts[0].Outcome != store.LiveRefused || !strings.HasPrefix(acts[0].Result, "Not sent:") {
		t.Fatalf("audit = %+v", acts)
	}
}

func TestOwnerBroadcastsAndBadTextIsRefused(t *testing.T) {
	e := liveServer(t, false)
	e.channel.answer(agents.Result{OK: true, Outcome: agent.OutcomeSent}, nil)
	rec := e.post("/portal/servers/srv-1/live/say?tenant=1", url.Values{"text": {"Race starts in 5 <b>now</b>"}}, nil)
	body := rec.Body.String()
	if !strings.Contains(body, "Broadcast sent. Players see it in chat as CONSOLE: Race starts in 5 &lt;b&gt;now&lt;/b&gt;") || strings.Contains(body, "<b>now</b>") {
		t.Fatalf("broadcast = %s", body)
	}
	for _, bad := range []string{strings.Repeat("a", 201), "hi\nsettime 00:00", "hi; ban 0", "/kick 0", "  "} {
		rec := e.post("/portal/servers/srv-1/live/say?tenant=1", url.Values{"text": {bad}}, nil)
		if !strings.Contains(rec.Body.String(), "Not sent:") {
			t.Fatalf("say %q = %s", bad, rec.Body.String())
		}
	}
	if calls := e.channel.calls(); len(calls) != 1 {
		t.Fatalf("sent = %v", calls)
	}
	if acts := e.liveActions(); len(acts) != 6 || acts[5].Args != "Race starts in 5 <b>now</b>" {
		t.Fatalf("audit = %+v", acts)
	}
}

func TestLiveTimeIsCheckedInAppd(t *testing.T) {
	e := liveServer(t, false)
	for _, bad := range []string{"24:00", "1:45", "13:60", "noon", ""} {
		rec := e.post("/portal/servers/srv-1/live/time?tenant=1", url.Values{"time": {bad}}, nil)
		if !strings.Contains(rec.Body.String(), "Not sent: the time must be HH:MM") {
			t.Fatalf("time %q = %s", bad, rec.Body.String())
		}
	}
	if calls := e.channel.calls(); len(calls) != 0 {
		t.Fatalf("sent = %v", calls)
	}
}

func TestLiveNoticesSayWhatHappened(t *testing.T) {
	for _, c := range []struct {
		name    string
		res     agents.Result
		err     error
		want    string
		outcome string
	}{
		{"hostd refused", agents.Result{Error: "cannot reach RCON; is the server running?"}, nil, "Refused: cannot reach RCON; is the server running?", store.LiveRefused},
		{"error reply", agents.Result{Outcome: agent.OutcomeRejected, Error: "Invalid time format. Usage: /settime 15:31", Reply: "Invalid time format. Usage: /settime 15:31"}, nil, "Refused: Invalid time format.", store.LiveRefused},
		{"error reply hostd let through", agents.Result{OK: true, Reply: "Invalid time format. Usage: /settime 15:31"}, nil, "Refused: Invalid time format.", store.LiveRefused},
		{"unconfirmed reply", agents.Result{OK: true, Outcome: agent.OutcomeSent, Reply: "Something else"}, nil, "The server answered: Something else", store.LiveAnswered},
		{"not connected", agents.Result{}, agents.ErrNotConnected, "Not sent: the server is not connected.", store.LiveRefused},
		{"no answer", agents.Result{}, agents.ErrOutcomeUnknown, "Sent, but no answer came back.", store.LiveRefused},
		{"empty reply", agents.Result{OK: true}, nil, "Sent. The server gave no reply, so the change is not confirmed.", store.LiveAnswered},
		{"bad action", agents.Result{}, agents.ErrBadAction, "would refuse this command", store.LiveRefused},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := liveServer(t, false)
			e.channel.answer(c.res, c.err)
			rec := e.post("/portal/servers/srv-1/live/time?tenant=1", url.Values{"time": {"08:00"}}, nil)
			if !strings.Contains(rec.Body.String(), c.want) {
				t.Fatalf("notice: %s", rec.Body.String())
			}
			if acts := e.liveActions(); len(acts) != 1 || acts[0].Outcome != c.outcome {
				t.Fatalf("audit = %+v, want outcome %s", acts, c.outcome)
			}
			if c.outcome != store.LiveConfirmed && strings.Contains(rec.Body.String(), "live-result-confirmed") {
				t.Fatal("an unconfirmed result is shown as confirmed")
			}
		})
	}
}

func TestLiveControlsAreRefusedToMembersOthersAndStrangers(t *testing.T) {
	forms := map[string]url.Values{"time": {"time": {"13:45"}}, "weather": {"weather": {"1"}}, "say": {"text": {"hi"}},
		"kick": {"slot": {"2"}, "name": {"Alice"}, "confirm": {"1"}}, "ban": {"slot": {"2"}, "name": {"Alice"}, "confirm": {"1"}}}
	t.Run("member", func(t *testing.T) {
		e := liveServer(t, true)
		for seg, form := range forms {
			if rec := e.post("/portal/servers/srv-1/live/"+seg+"?tenant=1", form, nil); rec.Code != http.StatusForbidden {
				t.Errorf("member %s = %d, want 403", seg, rec.Code)
			}
		}
		if calls, acts := e.channel.calls(), e.liveActions(); len(calls) != 0 || len(acts) != 0 {
			t.Fatalf("a member's live control went through: %v %v", calls, acts)
		}
	})
	t.Run("another tenant", func(t *testing.T) {
		e := newServersEnv(t, false)
		foreign := e.otherTenant()
		e.addServer("srv-foreign", "vm-other", foreign)
		e.channel.report("srv-foreign", "Running", time.Now())
		e.channel.reportConfig("srv-foreign", liveConfig())
		for seg, form := range forms {
			for _, tenant := range []string{"1", strconv.FormatInt(foreign, 10)} {
				if rec := e.post("/portal/servers/srv-foreign/live/"+seg+"?tenant="+tenant, form, nil); rec.Code != http.StatusNotFound {
					t.Errorf("other tenant %s under %s = %d, want 404", seg, tenant, rec.Code)
				}
			}
		}
		if calls := e.channel.calls(); len(calls) != 0 {
			t.Fatalf("a cross-tenant live control went through: %v", calls)
		}
	})
	t.Run("anonymous and cross-site", func(t *testing.T) {
		e := liveServer(t, false)
		for seg, form := range forms {
			rec := e.serve(http.MethodPost, "/portal/servers/srv-1/live/"+seg+"?tenant=1", map[string]string{"Origin": publicURL}, form.Encode())
			if rec.Code == http.StatusOK || (rec.Code != http.StatusUnauthorized && rec.Header().Get("Location") != "/login") {
				t.Errorf("anonymous %s = %d to %q", seg, rec.Code, rec.Header().Get("Location"))
			}
			cross := e.post("/portal/servers/srv-1/live/"+seg+"?tenant=1", form, map[string]string{"Origin": "https://evil.example"})
			if cross.Code != http.StatusForbidden {
				t.Errorf("cross-site %s = %d, want 403", seg, cross.Code)
			}
		}
		if calls, acts := e.channel.calls(), e.liveActions(); len(calls) != 0 || len(acts) != 0 {
			t.Fatalf("an anonymous or cross-site live control went through: %v %v", calls, acts)
		}
	})
	t.Run("unknown control", func(t *testing.T) {
		e := liveServer(t, false)
		if rec := e.post("/portal/servers/srv-1/live/whois?tenant=1", url.Values{"slot": {"0"}}, nil); rec.Code != http.StatusNotFound {
			t.Errorf("whois = %d, want 404", rec.Code)
		}
	})
}

func TestNoLiveControlsWithoutTheCapabilityOrWhileStopped(t *testing.T) {
	preLive := liveConfig()
	preLive.Live.Commands = nil // a hostd built before the live command
	off := liveConfig()
	off.Live = &agent.LiveControls{Reason: "Live controls off: ADMIN_PASSWORD is empty in server_cfg.ini; RCON signs in with it, so set one"}
	older := liveConfig()
	older.Live = nil
	for _, c := range []struct {
		name  string
		state string
		cfg   *agent.Config
		want  string
	}{
		{"stopped", "Stopped", ptr(liveConfig()), "Live controls work while the server is running."},
		{"older hostd", "Running", &older, "Live controls are not offered by this server&#39;s hostd. Start hostd with -live-controls"},
		{"off with a reason", "Running", &off, "Live controls off: ADMIN_PASSWORD is empty"},
		{"no config", "Running", nil, "has not reported its setup yet"},
		{"hostd without the live command", "Running", &preLive, "Live controls need a newer hostd"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newServersEnv(t, false)
			e.addServer("srv-1", "vm-1", 1)
			e.channel.report("srv-1", c.state, time.Now())
			if c.cfg != nil {
				e.channel.reportConfig("srv-1", *c.cfg)
			}
			_, page := e.get("/portal/servers", nil)
			if strings.Contains(page, "/live/") || strings.Contains(page, "<form class=\"live-form") {
				t.Error("live controls are shown")
			}
			if !strings.Contains(page, c.want) {
				t.Errorf("page lacks %q", c.want)
			}
			e.channel.answer(agents.Result{OK: true}, nil)
			rec := e.post("/portal/servers/srv-1/live/say?tenant=1", url.Values{"text": {"hi"}}, nil)
			if !strings.Contains(rec.Body.String(), "Not sent:") || len(e.channel.calls()) != 0 {
				t.Errorf("a live control went through: %s %v", rec.Body.String(), e.channel.calls())
			}
		})
	}
}

func TestMembersSeeTheValuesButNoControls(t *testing.T) {
	e := liveServer(t, true)
	if _, err := e.db.RecordLiveAction(t.Context(), store.LiveAction{AgentID: "srv-1", TenantID: 1, ActorName: "alice", Action: "setweather",
		Args: "1 (7_heavy_clouds)", Outcome: store.LiveConfirmed, Result: "Weather has been set.", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	_, page := e.get("/portal/servers", nil)
	if strings.Contains(page, "/live/") || strings.Contains(page, "<select") {
		t.Error("a member sees live controls")
	}
	for _, want := range []string{"Weathers on this server: 3_clear, 7_heavy_clouds, 4_mid_clear", "Weather: 1 (7_heavy_clouds)", "Weather has been set.", "by alice", "Only owners and admins"} {
		if !strings.Contains(page, want) {
			t.Errorf("member page lacks %q", want)
		}
	}
}

func TestTheCardListsTheLastTenLiveActions(t *testing.T) {
	e := liveServer(t, false)
	for i := range 12 {
		if _, err := e.db.RecordLiveAction(t.Context(), store.LiveAction{AgentID: "srv-1", TenantID: 1, ActorName: "alice", Action: "say",
			Args: "message-" + strconv.Itoa(i) + ".", Outcome: store.LiveAnswered, Result: "ok", CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	_, page := e.get("/portal/servers", nil)
	if strings.Contains(page, "message-0.") || strings.Contains(page, "message-1.") || !strings.Contains(page, "message-2.") || !strings.Contains(page, "message-11.") {
		t.Fatalf("the card does not list exactly the last 10")
	}
	if n := strings.Count(page, "Broadcast: message-"); n != 10 {
		t.Fatalf("%d actions listed, want 10", n)
	}
}

// The status poll every five seconds reads no live actions and renders no
// live list.
func TestTheStatusPollLeavesTheLiveListAlone(t *testing.T) {
	var counted *countingStore
	ch := newFakeServers()
	e2 := &serversEnv{env: newEnvWrapped(t, false, "", nil, []portal.Option{portal.WithServers(ch)}, func(db *store.Store) portal.Store {
		counted = &countingStore{Store: db}
		return counted
	}), channel: ch}
	e2.addServer("srv-1", "vm-1", 1)
	e2.channel.report("srv-1", "Running", time.Now())
	e2.channel.reportConfig("srv-1", liveConfig())
	before := counted.recentCalls()
	code, body := e2.get("/portal/servers/status?tenant=1", nil)
	if code != http.StatusOK || strings.Contains(body, "Recent live changes") || counted.recentCalls() != before {
		t.Fatalf("status poll = %d, read live actions %d times: %s", code, counted.recentCalls()-before, body)
	}
	if _, page := e2.get("/portal/servers", nil); counted.recentCalls() != before+1 || !strings.Contains(page, `id="live-controls-srv-1"`) {
		t.Fatalf("the page read live actions %d times", counted.recentCalls()-before)
	}
}

// The live controls poll themselves: 204 while unchanged, the new block (with
// no forms) once the server stops, and forms again when it runs.
func TestLiveControlsFollowTheServerState(t *testing.T) {
	e := liveServer(t, false)
	_, page := e.get("/portal/servers", nil)
	key := between(page, "/portal/servers/srv-1/live?tenant=1&amp;have=", `"`)
	if key == "" {
		t.Fatalf("no poll on the live controls: %s", page)
	}
	if rec := e.getRec("/portal/servers/srv-1/live?tenant=1&have="+key, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("unchanged poll = %d", rec.Code)
	}
	e.channel.report("srv-1", "Stopped", time.Now())
	rec := e.getRec("/portal/servers/srv-1/live?tenant=1&have="+key, nil)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || strings.Contains(body, "<form") || !strings.Contains(body, liveNotRunningText) || strings.Contains(body, "have="+key+`"`) {
		t.Fatalf("stopped poll = %d %s", rec.Code, body)
	}
	stoppedKey := between(body, "have=", `"`)
	e.channel.report("srv-1", "Running", time.Now())
	rec = e.getRec("/portal/servers/srv-1/live?tenant=1&have="+stoppedKey, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `action="/portal/servers/srv-1/live/time?tenant=1"`) {
		t.Fatalf("running again = %d %s", rec.Code, rec.Body.String())
	}
	m := liveServer(t, true)
	if rec := m.getRec("/portal/servers/srv-1/live?tenant=1", nil); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "<form") || !strings.Contains(rec.Body.String(), "Weathers on this server") {
		t.Fatalf("member poll = %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.getRec("/portal/servers/srv-1/live?tenant=999", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("other tenant poll = %d", rec.Code)
	}
}

const liveNotRunningText = "Live controls work while the server is running."

func between(s, from, to string) string {
	_, rest, ok := strings.Cut(s, from)
	if !ok {
		return ""
	}
	v, _, _ := strings.Cut(rest, to)
	return v
}

// countingStore counts reads of the recent live actions.
type countingStore struct {
	*store.Store
	mu sync.Mutex
	n  int
}

func (c *countingStore) RecentLiveActions(ctx context.Context, tenantID int64, agentID string, limit int) ([]store.LiveAction, error) {
	c.mu.Lock()
	c.n++
	c.mu.Unlock()
	return c.Store.RecentLiveActions(ctx, tenantID, agentID, limit)
}

func (c *countingStore) recentCalls() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}
