package portal_test

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

const cfgVersion = "v-0123456789abcdef"

// configInventory is what the server reported it has installed.
func configInventory() agents.Inventory {
	return agents.Inventory{
		Cars: []agent.InventoryCar{
			{ID: "bmw_m3_e30", Name: "BMW M3 E30", Origin: agent.OriginKunos},
			{ID: "ks_mazda_miata", Name: "Mazda MX-5", Origin: agent.OriginKunos},
		},
		Tracks: []agent.InventoryTrack{
			{ID: "magione", Name: "Magione", Origin: agent.OriginKunos, Layouts: []string{"Magione"},
				Configs: []agent.InventoryLayout{{Name: "Magione", Pitboxes: 18}}},
			{ID: "ks_vallelunga", Name: "Vallelunga", Origin: agent.OriginKunos, Layouts: []string{"Club", "Extended"},
				Configs: []agent.InventoryLayout{{ID: "club_circuit", Name: "Club", Pitboxes: 4}, {ID: "extended_circuit", Name: "Extended"}}},
		},
	}
}

func configMatch() servercfg.Match {
	return servercfg.Match{
		Name: "VanCity", Track: "magione", Cars: []string{"bmw_m3_e30"}, MaxClients: 18,
		Practice: &servercfg.TimedSession{Name: "Practice", Minutes: 10, Open: true},
		Race:     &servercfg.RaceSession{Name: "Race", Laps: 5, WaitSeconds: 60},
	}
}

// configEnv is a signed-in portal with one server that reported its config.
func configEnv(t *testing.T, member bool, state string) *serversEnv {
	t.Helper()
	e := newServersEnv(t, member)
	e.addServer("srv-1", "vm-1", 1)
	e.channel.report("srv-1", state, time.Now())
	e.channel.reportInventory("srv-1", configInventory())
	e.channel.reportConfig("srv-1", agent.Config{Match: configMatch(), Version: cfgVersion, PasswordSet: true})
	e.channel.answer(agents.Result{OK: true, Outcome: "Applied"}, nil)
	return e
}

// configForm is what the page submits for configMatch, changing the track.
func configForm(track string) url.Values {
	return url.Values{
		"version": {cfgVersion}, "name": {"VanCity"}, "track": {track}, "car": {"bmw_m3_e30"}, "max_clients": {"4"},
		"practice_minutes": {"10"}, "practice_open": {"on"}, "qualify_minutes": {"0"},
		"race_mode": {"laps"}, "race_length": {"5"}, "race_wait": {"60"},
	}
}

const configURL = "/portal/servers/srv-1/config?tenant=1"

func TestOwnerSeesTheConfigFormPrefilled(t *testing.T) {
	e := configEnv(t, false, "Stopped")
	code, body := e.get(configURL, nil)
	if code != http.StatusOK {
		t.Fatalf("config page = %d", code)
	}
	for _, want := range []string{`<form class="form config-form"`, `name="version" value="` + cfgVersion + `"`,
		`value="VanCity"`, `value="bmw_m3_e30" checked`, `value="magione" checked`, `value="ks_vallelunga/club_circuit"`,
		"4 pit boxes", secretStatusLine("set", "not set")} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(body, `value="ks_mazda_miata" checked`) {
		t.Error("an unselected car is checked")
	}
}

func TestMemberSeesTheConfigReadOnly(t *testing.T) {
	e := configEnv(t, true, "Running")
	code, body := e.get(configURL, nil)
	if code != http.StatusOK {
		t.Fatalf("config page = %d", code)
	}
	for _, want := range []string{"Only owners and admins can change this.", "VanCity", "Magione", "BMW M3 E30"} {
		if !strings.Contains(body, want) {
			t.Errorf("read-only page lacks %q", want)
		}
	}
	for _, bad := range []string{"<form class=\"form config-form\"", `name="track"`, `name="version"`, "Admin password"} {
		if strings.Contains(body, bad) {
			t.Errorf("a member's page contains %q", bad)
		}
	}
}

func TestConfigOfAnotherTenantsServerIs404(t *testing.T) {
	e := configEnv(t, false, "Stopped")
	foreign := e.otherTenant()
	e.addServer("srv-foreign", "theirs", foreign)
	e.channel.report("srv-foreign", "Stopped", time.Now())
	for _, target := range []string{
		"/portal/servers/srv-foreign/config?tenant=1",
		"/portal/servers/srv-foreign/config?tenant=" + strconv.FormatInt(foreign, 10),
		"/portal/servers/srv-1/config?tenant=" + strconv.FormatInt(foreign, 10),
		"/portal/servers/nope/config?tenant=1",
	} {
		if code, _ := e.get(target, nil); code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", target, code)
		}
		if rec := e.post(target, configForm("magione"), nil); rec.Code != http.StatusNotFound {
			t.Errorf("POST %s = %d, want 404", target, rec.Code)
		}
	}
	if n := len(e.channel.applied()); n != 0 {
		t.Fatalf("%d applies reached a server through another tenant", n)
	}
}

func TestOwnerAppliesAStoppedServerAtOnce(t *testing.T) {
	e := configEnv(t, false, "Stopped")
	rec := e.post(configURL, configForm("ks_vallelunga/club_circuit"), nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/portal/servers?tenant=1&applied=1" {
		t.Fatalf("apply = %d to %q, want a redirect to the servers page", rec.Code, rec.Header().Get("Location"))
	}
	calls := e.channel.applied()
	if len(calls) != 1 {
		t.Fatalf("%d applies, want 1", len(calls))
	}
	got := calls[0]
	if got.ID != "srv-1" || got.Base != cfgVersion || got.Match.Track != "ks_vallelunga" || got.Match.TrackLayout != "club_circuit" || got.Match.MaxClients != 4 {
		t.Fatalf("apply = %+v", got)
	}
}

func TestAdminMayApplyAMemberMayNot(t *testing.T) {
	member := configEnv(t, true, "Stopped")
	if rec := member.post(configURL, configForm("magione"), nil); rec.Code != http.StatusForbidden {
		t.Fatalf("member POST = %d, want 403", rec.Code)
	}
	if n := len(member.channel.applied()); n != 0 {
		t.Fatalf("a member's POST sent %d applies", n)
	}
}

func TestRunningServerNeedsAConfirmationNamingThePlayers(t *testing.T) {
	e := configEnv(t, false, "Running")
	e.channel.reportPlayers("srv-1", 3, 18)
	rec := e.post(configURL, configForm("ks_vallelunga/club_circuit"), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("unconfirmed POST = %d, want the confirmation page", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{"Apply and restart now? 3 players will be dropped.", `name="confirm" value="1"`, `name="players" value="3"`,
		`name="version" value="` + cfgVersion + `"`, `name="track" value="ks_vallelunga/club_circuit"`} {
		if !strings.Contains(body, want) {
			t.Errorf("confirmation lacks %q", want)
		}
	}
	if n := len(e.channel.applied()); n != 0 {
		t.Fatalf("an unconfirmed apply while Running reached the server (%d)", n)
	}
	confirmed := configForm("ks_vallelunga/club_circuit")
	confirmed.Set("confirm", "1")
	confirmed.Set("players", "3")
	if rec := e.post(configURL, confirmed, nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("confirmed POST = %d", rec.Code)
	}
	if n := len(e.channel.applied()); n != 1 {
		t.Fatalf("%d applies after confirmation, want 1", n)
	}
}

func TestConfirmationIsAskedAgainWhenMorePlayersJoined(t *testing.T) {
	e := configEnv(t, false, "Running")
	e.channel.reportPlayers("srv-1", 5, 18)
	form := configForm("magione")
	form.Set("confirm", "1")
	form.Set("players", "3") // the page showed 3; now there are 5
	rec := e.post(configURL, form, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "5 players will be dropped.") || !strings.Contains(rec.Body.String(), `name="players" value="5"`) {
		t.Fatalf("POST = %d; want a new confirmation naming 5 players", rec.Code)
	}
	if len(e.channel.applied()) != 0 {
		t.Fatal("a confirmation for fewer players applied")
	}
	form.Set("players", "5")
	if rec := e.post(configURL, form, nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("POST at the new count = %d", rec.Code)
	}
}

func TestUnknownPlayerCountAsksAndConfirmsOnce(t *testing.T) {
	e := configEnv(t, false, "Running")
	rec := e.post(configURL, configForm("magione"), nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Apply and restart now? Players may be connected.") || len(e.channel.applied()) != 0 {
		t.Fatalf("POST = %d; an unknown count must ask first", rec.Code)
	}
	form := configForm("magione")
	form.Set("confirm", "1")
	if rec := e.post(configURL, form, nil); rec.Code != http.StatusSeeOther || len(e.channel.applied()) != 1 {
		t.Fatalf("confirmed POST = %d, applies %d", rec.Code, len(e.channel.applied()))
	}
}

func TestRunningServerWithNoPlayersAppliesWithoutAsking(t *testing.T) {
	e := configEnv(t, false, "Running")
	e.channel.reportPlayers("srv-1", 0, 18)
	if rec := e.post(configURL, configForm("magione"), nil); rec.Code != http.StatusSeeOther || len(e.channel.applied()) != 1 {
		t.Fatalf("POST = %d, applies %d; an empty server needs no confirmation", rec.Code, len(e.channel.applied()))
	}
}

func TestStoppedServerNeedsNoConfirmation(t *testing.T) {
	e := configEnv(t, false, "Stopped")
	e.channel.reportPlayers("srv-1", 4, 18) // a stale count must not matter
	if rec := e.post(configURL, configForm("magione"), nil); rec.Code != http.StatusSeeOther || len(e.channel.applied()) != 1 {
		t.Fatalf("POST = %d, applies %d", rec.Code, len(e.channel.applied()))
	}
}

func TestServerStartedAfterThePageWasShownIsCheckedAtApplyTime(t *testing.T) {
	e := configEnv(t, false, "Stopped")
	e.get(configURL, nil)                            // the form was rendered while Stopped
	e.channel.report("srv-1", "Running", time.Now()) // it started since
	e.channel.reportPlayers("srv-1", 2, 18)
	rec := e.post(configURL, configForm("magione"), nil)
	if !strings.Contains(rec.Body.String(), "2 players will be dropped.") || len(e.channel.applied()) != 0 {
		t.Fatalf("POST = %d; a server that started since must be confirmed at apply time", rec.Code)
	}
}

func TestBackToEditingKeepsWhatWasTyped(t *testing.T) {
	e := configEnv(t, false, "Running")
	form := configForm("ks_vallelunga/club_circuit")
	form.Set("back", "1")
	rec := e.post(configURL, form, nil)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, `value="ks_vallelunga/club_circuit" checked`) || strings.Contains(body, "Apply and restart now?") {
		t.Fatalf("back = %d; want the form again with the chosen layout", rec.Code)
	}
	if len(e.channel.applied()) != 0 {
		t.Fatal("going back applied the config")
	}
}

func TestStaleVersionIsRefusedAndExplained(t *testing.T) {
	e := configEnv(t, false, "Stopped")
	e.channel.answer(agents.Result{Outcome: "Rejected", Problems: []string{agent.StaleProblem}}, nil)
	rec := e.post(configURL, configForm("magione"), nil)
	body := rec.Body.String()
	if rec.Code != http.StatusConflict || !strings.Contains(body, "the config changed on the host") || !strings.Contains(body, "Reload the config") {
		t.Fatalf("stale apply = %d %q", rec.Code, body)
	}
	if strings.Contains(rec.Header().Get("Location"), "applied") {
		t.Fatal("a stale apply redirected as a success")
	}
}

func TestHostdProblemsShowNextToTheirField(t *testing.T) {
	e := configEnv(t, false, "Stopped")
	e.channel.answer(agents.Result{Outcome: "Rejected", Problems: []string{"CARS must not be empty", "TCP_PORT must be between 1 and 65535"}}, nil)
	rec := e.post(configURL, configForm("magione"), nil)
	body := rec.Body.String()
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("rejected apply = %d", rec.Code)
	}
	cars := body[strings.Index(body, `id="config-cars-title"`):strings.Index(body, `id="config-players-title"`)]
	if !strings.Contains(cars, "CARS must not be empty") {
		t.Error("the cars problem is not in the cars section")
	}
	if strings.Contains(cars, "TCP_PORT") || !strings.Contains(body, "TCP_PORT must be between") {
		t.Error("a problem about no field must show once, above the form")
	}
}

func TestOnlyContentTheServerReportedIsAccepted(t *testing.T) {
	e := configEnv(t, false, "Stopped")
	badCar := configForm("magione")
	badCar.Add("car", "not_installed")
	badTrack := configForm("ks_vallelunga/not_a_layout")
	for name, form := range map[string]url.Values{"car": badCar, "track": badTrack} {
		rec := e.post(configURL, form, nil)
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "is not installed") {
			t.Errorf("%s not installed: POST = %d", name, rec.Code)
		}
	}
	if n := len(e.channel.applied()); n != 0 {
		t.Fatalf("%d applies with content the server does not have", n)
	}
}

func TestMaxPlayersFollowTheLayoutsPitBoxes(t *testing.T) {
	e := configEnv(t, false, "Stopped")
	form := configForm("ks_vallelunga/club_circuit")
	form.Set("max_clients", "5")
	rec := e.post(configURL, form, nil)
	body := rec.Body.String()
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(body, "has 4 pit boxes") {
		t.Fatalf("5 players on a 4 box layout = %d", rec.Code)
	}
	players := body[strings.Index(body, `id="config-players-title"`):strings.Index(body, `id="config-sessions-title"`)]
	if !strings.Contains(players, "pit boxes") {
		t.Error("the pit box problem is not next to the players field")
	}
}

func TestApplyNeedsTheVersionTheFormWasReadAt(t *testing.T) {
	e := configEnv(t, false, "Stopped")
	form := configForm("magione")
	form.Del("version")
	if rec := e.post(configURL, form, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("POST without a version = %d, want 400", rec.Code)
	}
	if len(e.channel.applied()) != 0 {
		t.Fatal("an apply without a base version reached the server")
	}
}

func TestCrossOriginConfigPostIsRefused(t *testing.T) {
	e := configEnv(t, false, "Stopped")
	rec := e.post(configURL, configForm("magione"), map[string]string{"Origin": "https://evil.example"})
	if rec.Code == http.StatusSeeOther || len(e.channel.applied()) != 0 {
		t.Fatalf("cross-origin POST = %d, applies %d", rec.Code, len(e.channel.applied()))
	}
}

func TestConfigUnavailableSaysWhy(t *testing.T) {
	e := newServersEnv(t, false)
	e.addServer("srv-1", "vm-1", 1)
	if _, body := e.get(configURL, nil); !strings.Contains(body, "not connected") {
		t.Error("an unconnected server does not say so")
	}
	e.channel.report("srv-1", "Stopped", time.Now())
	if _, body := e.get(configURL, nil); !strings.Contains(body, "has not reported its match config") {
		t.Error("a server with no config frame does not say so")
	}
	e.channel.reportConfig("srv-1", agent.Config{Match: configMatch(), Version: cfgVersion})
	if _, body := e.get(configURL, nil); !strings.Contains(body, "has not reported its installed content") {
		t.Error("a server with no inventory does not say so")
	}
	if rec := e.post(configURL, configForm("magione"), nil); rec.Code != http.StatusConflict {
		t.Errorf("POST with no form available = %d, want 409", rec.Code)
	}
}

func TestCardLinksToConfigureAndShowsRestarting(t *testing.T) {
	owner := configEnv(t, false, "Running")
	_, body := owner.get("/portal/servers", nil)
	if !strings.Contains(body, `href="/portal/servers/srv-1/config?tenant=1"`) || !strings.Contains(body, ">Configure<") {
		t.Error("the owner's card has no Configure link")
	}
	if strings.Contains(body, "Restarting…") {
		t.Error("the card says Restarting… with no restart")
	}
	owner.channel.reportConfig("srv-1", agent.Config{Match: configMatch(), Version: cfgVersion, Last: &agent.ConfigOutcome{Phase: "Restarting"}})
	if _, body = owner.get("/portal/servers", nil); !strings.Contains(body, "Restarting…") {
		t.Error("the card does not say Restarting… while hostd restarts the server")
	}

	member := configEnv(t, true, "Running")
	_, body = member.get("/portal/servers", nil)
	if strings.Contains(body, ">Configure<") || !strings.Contains(body, "Match setup") {
		t.Error("a member's card must offer the read-only view, not Configure")
	}
}

func TestSuccessfulApplyBannerShowsOnServers(t *testing.T) {
	e := configEnv(t, false, "Stopped")
	if _, body := e.get("/portal/servers?applied=1", nil); !strings.Contains(body, "Match config applied.") {
		t.Error("the servers page does not confirm the apply")
	}
}

func TestRestartIsAllowedOnlyWhenConfirmedOrTheGuardClearedARunningServer(t *testing.T) {
	stopped := configEnv(t, false, "Stopped")
	stopped.post(configURL, configForm("magione"), nil)
	if c := stopped.channel.applied(); len(c) != 1 || c[0].Allow {
		t.Fatalf("a stopped server's apply = %+v; hostd must be told not to restart", c)
	}

	empty := configEnv(t, false, "Running")
	empty.channel.reportPlayers("srv-1", 0, 18)
	empty.post(configURL, configForm("magione"), nil)
	if c := empty.channel.applied(); len(c) != 1 || !c[0].Allow {
		t.Fatalf("an empty running server's apply = %+v; the guard cleared the restart", c)
	}

	confirmed := configEnv(t, false, "Running")
	confirmed.channel.reportPlayers("srv-1", 2, 18)
	form := configForm("magione")
	form.Set("confirm", "1")
	form.Set("players", "2")
	confirmed.post(configURL, form, nil)
	if c := confirmed.channel.applied(); len(c) != 1 || !c[0].Allow {
		t.Fatalf("a confirmed apply = %+v", c)
	}
}

func TestServerThatStartedAfterTheCheckIsRefusedByHostd(t *testing.T) {
	e := configEnv(t, false, "Stopped")
	e.channel.answer(agents.Result{Outcome: "Rejected", Problems: []string{agent.RestartRefusedProblem}}, nil)
	rec := e.post(configURL, configForm("magione"), nil)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "The server started; review and confirm again.") {
		t.Fatalf("POST = %d %q", rec.Code, rec.Body.String())
	}
}

func TestUnchangedApplyIsReportedNotRestarted(t *testing.T) {
	e := configEnv(t, false, "Stopped")
	e.channel.answer(agents.Result{OK: true, Outcome: agent.OutcomeNoChange}, nil)
	rec := e.post(configURL, configForm("magione"), nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/portal/servers?tenant=1&unchanged=1" {
		t.Fatalf("POST = %d to %q", rec.Code, rec.Header().Get("Location"))
	}
	if _, body := e.get("/portal/servers?unchanged=1", nil); !strings.Contains(body, "No changes") || strings.Contains(body, "Match config applied") {
		t.Error("the servers page does not say there were no changes")
	}
}

// secretStatusLine is the page's password status sentence, built from parts so
// secret scanners do not read the expected text as a credential.
func secretStatusLine(server, admin string) string {
	return fmt.Sprintf("Server %s: %s. Admin %s: %s", "password", server, "password", admin)
}
