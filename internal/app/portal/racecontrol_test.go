package portal_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

// raceConfig is a race weekend config from a hostd that offers race controls.
func raceConfig() agent.Config {
	return agent.Config{
		Match: servercfg.Match{
			Name: "VanCity", Track: "magione", Cars: []string{"bmw_m3_e30"}, MaxClients: 10, Mode: servercfg.ModeRaceWeekend,
			Practice: &servercfg.TimedSession{Name: "Practice", Minutes: 10, Open: true},
			Race:     &servercfg.RaceSession{Name: "Race", Laps: 5, WaitSeconds: 60},
		},
		RaceSessions: true, RaceControls: true,
	}
}

func TestCardShowsRaceControlsOnlyWhenTheyCanRun(t *testing.T) {
	noRace := raceConfig()
	noRace.Match.Race = nil
	older := raceConfig()
	older.RaceControls = false
	raceOnly := raceConfig()
	raceOnly.Match.Practice = nil
	aside := raceOnly
	aside.SessionsAside = true
	freeRoam := raceConfig()
	freeRoam.Match.Mode, freeRoam.Match.Race = servercfg.ModeFreeRoam, nil
	for _, c := range []struct {
		name         string
		member       bool
		state        string
		cfg          *agent.Config
		wantRace     bool
		wantPractice bool
	}{
		{"running race weekend", false, "Running", ptr(raceConfig()), true, true},
		{"no race session", false, "Running", &noRace, false, true},
		{"race only, nothing aside", false, "Running", &raceOnly, true, false},
		{"race only, sessions aside", false, "Running", &aside, true, true},
		{"older hostd", false, "Running", &older, false, false},
		{"free roam", false, "Running", &freeRoam, false, false},
		{"no config reported", false, "Running", nil, false, false},
		{"stopped", false, "Stopped", ptr(raceConfig()), false, false},
		{"member", true, "Running", ptr(raceConfig()), false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newServersEnv(t, c.member)
			e.addServer("srv-1", "vm-1", 1)
			e.channel.report("srv-1", c.state, time.Now())
			if c.cfg != nil {
				e.channel.reportConfig("srv-1", *c.cfg)
			}
			_, page := e.get("/portal/servers", nil)
			if got := strings.Contains(page, "/portal/servers/srv-1/race-now"); got != c.wantRace {
				t.Errorf("Start race shown = %t, want %t", got, c.wantRace)
			}
			if got := strings.Contains(page, "/portal/servers/srv-1/practice"); got != c.wantPractice {
				t.Errorf("Back to practice shown = %t, want %t", got, c.wantPractice)
			}
		})
	}
}

func ptr[T any](v T) *T { return &v }

// Both race controls restart the server, so players connected are asked about
// first, server side, and the confirmation posts the same control back.
func TestRaceControlsAskBeforeDroppingPlayers(t *testing.T) {
	for _, c := range []struct{ segment, action, label, notice string }{
		{"race-now", agent.ActionRaceNow, "Start race now", "Restarting the server into the race."},
		{"practice", agent.ActionPractice, "Back to practice now", "Restarting the server at practice."},
	} {
		t.Run(c.segment, func(t *testing.T) {
			e := newServersEnv(t, false)
			e.addServer("srv-1", "vm-1", 1)
			e.channel.report("srv-1", "Running", time.Now())
			e.channel.reportConfig("srv-1", raceConfig())
			e.channel.reportPlayers("srv-1", 2, 10)
			e.channel.answer(agents.Result{OK: true, Outcome: agent.OutcomeRestarting}, nil)
			path := "/portal/servers/srv-1/" + c.segment + "?tenant=1"

			rec := e.post(path, url.Values{}, map[string]string{"HX-Request": "true"})
			body := rec.Body.String()
			if rec.Code != http.StatusOK || !strings.Contains(body, "Restart now? 2 players will be dropped.") || !strings.Contains(body, c.label) {
				t.Fatalf("unconfirmed = %d %s", rec.Code, body)
			}
			if !strings.Contains(body, `hx-post="/portal/servers/srv-1/`+c.segment+`?tenant=1"`) {
				t.Errorf("the confirmation does not post the control back: %s", body)
			}
			if calls := e.channel.calls(); len(calls) != 0 {
				t.Fatalf("an unconfirmed control reached the agent: %v", calls)
			}

			rec = e.post(path, url.Values{"confirm": {"1"}, "players": {"2"}}, nil)
			if !strings.Contains(rec.Body.String(), c.notice) {
				t.Fatalf("confirmed = %d %s", rec.Code, rec.Body.String())
			}
			if calls := e.channel.calls(); len(calls) != 1 || calls[0] != "srv-1/"+c.action {
				t.Fatalf("sent = %v", calls)
			}
		})
	}
}

func TestRaceControlNoticesSayWhatHappened(t *testing.T) {
	older := raceConfig()
	older.RaceControls = false
	for _, c := range []struct {
		name     string
		cfg      *agent.Config
		res      agents.Result
		err      error
		want     string
		wantSent bool
	}{
		{"refused with a problem", ptr(raceConfig()), agents.Result{Outcome: "Rejected", Problems: []string{"This match has no race session; add one on the Match page."}}, nil, "Refused: This match has no race session; add one on the Match page.", true},
		{"refused with an error", ptr(raceConfig()), agents.Result{Error: "the server is not running"}, nil, "Refused: the server is not running", true},
		{"not connected", ptr(raceConfig()), agents.Result{}, agents.ErrNotConnected, "Not sent: the server is not connected.", true},
		{"older hostd", &older, agents.Result{}, nil, "this server&#39;s hostd does not offer race controls", false},
		{"no config", nil, agents.Result{}, nil, "this server&#39;s hostd does not offer race controls", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newServersEnv(t, false)
			e.addServer("srv-1", "vm-1", 1)
			e.channel.report("srv-1", "Running", time.Now())
			e.channel.reportPlayers("srv-1", 0, 10)
			if c.cfg != nil {
				e.channel.reportConfig("srv-1", *c.cfg)
			}
			e.channel.answer(c.res, c.err)
			rec := e.post("/portal/servers/srv-1/race-now?tenant=1", url.Values{}, nil)
			if !strings.Contains(rec.Body.String(), c.want) {
				t.Fatalf("notice: %s", rec.Body.String())
			}
			if sent := len(e.channel.calls()) == 1; sent != c.wantSent {
				t.Fatalf("sent = %v, want sent %t", e.channel.calls(), c.wantSent)
			}
		})
	}
}

func TestMemberCannotSendARaceControl(t *testing.T) {
	e := newServersEnv(t, true)
	e.addServer("srv-1", "vm-1", 1)
	e.channel.report("srv-1", "Running", time.Now())
	e.channel.reportConfig("srv-1", raceConfig())
	e.channel.reportPlayers("srv-1", 0, 10)
	if rec := e.post("/portal/servers/srv-1/race-now?tenant=1", url.Values{}, nil); rec.Code == http.StatusOK {
		t.Fatalf("member race control = %d", rec.Code)
	}
	if calls := e.channel.calls(); len(calls) != 0 {
		t.Fatalf("a member's race control reached the agent: %v", calls)
	}
}
