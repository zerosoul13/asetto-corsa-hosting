package portal_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/matchform"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

func raceRules() *servercfg.RaceRules {
	return &servercfg.RaceRules{RaceOpen: 1, ExtraLap: true, StartRule: 2, PitWindowStart: 3, PitWindowEnd: 6}
}

// raceEnv is configEnv with a hostd that reads and applies race sessions.
func raceEnv(t *testing.T, member bool, state string) *serversEnv {
	t.Helper()
	e := configEnv(t, member, state)
	m := configMatch()
	m.Mode, m.Rules = servercfg.ModeRaceWeekend, raceRules()
	e.channel.reportConfig("srv-1", agent.Config{Match: m, Version: cfgVersion, RaceSessions: true})
	return e
}

// raceForm is configForm with the session mode and race rules fieldset.
func raceForm(mode string) url.Values {
	v := configForm("magione")
	v.Set("race_form", "1")
	v.Set("session_mode", mode)
	for key, value := range map[string]string{
		"IS_OPEN": "0", "START_RULE": "1", "RACE_PIT_WINDOW_START": "2", "RACE_PIT_WINDOW_END": "4",
	} {
		v.Set(matchform.RuleName(key), value)
	}
	return v
}

var postedRules = servercfg.RaceRules{RaceOpen: 0, StartRule: 1, PitWindowStart: 2, PitWindowEnd: 4}

func TestOwnerSeesSessionModeAndRaceRulesPrefilled(t *testing.T) {
	e := raceEnv(t, false, "Stopped")
	_, body := e.get(configURL, nil)
	for _, want := range []string{
		`name="race_form" value="1"`,
		`name="session_mode" value="race_weekend" checked`, `name="session_mode" value="free_roam"`,
		`name="rule_race_pit_window_start" value="3"`, `name="rule_race_pit_window_end" value="6"`, `name="rule_race_extra_lap" checked`,
		`<option value="1" selected>Open`, `<option value="2" selected>Drive-through`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
}

// An older hostd refuses an apply match with fields it does not know: its page
// shows none of them and its applies carry none.
func TestOlderHostdGetsNoSessionModeOrRules(t *testing.T) {
	e := configEnv(t, false, "Stopped")
	_, body := e.get(configURL, nil)
	for _, bad := range []string{`name="race_form"`, `name="session_mode"`, `rule_start_rule`} {
		if strings.Contains(body, bad) {
			t.Errorf("page for an older hostd has %q", bad)
		}
	}
	if rec := e.post(configURL, raceForm(servercfg.ModeFreeRoam), nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("apply = %d", rec.Code)
	}
	got := e.channel.applied()[0].Match
	if got.Mode != "" || got.Rules != nil || got.Race == nil {
		t.Fatalf("apply to an older hostd = mode %q, rules %+v, race %+v", got.Mode, got.Rules, got.Race)
	}
}

func TestOwnerAppliesModeAndRulesAndTheyRoundTripThroughHistory(t *testing.T) {
	e := raceEnv(t, false, "Stopped")
	if rec := e.post(configURL, raceForm(servercfg.ModeFreeRoam), nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("apply = %d", rec.Code)
	}
	got := e.channel.applied()[0].Match
	if got.Mode != servercfg.ModeFreeRoam || got.Race != nil || got.Qualify != nil || got.Rules == nil || *got.Rules != postedRules {
		t.Fatalf("applied = mode %q, race %+v, rules %+v", got.Mode, got.Race, got.Rules)
	}
	list := versionsOf(t, e)
	if len(list) != 1 || list[0].Match.Mode != servercfg.ModeFreeRoam || list[0].Match.Rules == nil || *list[0].Match.Rules != postedRules {
		t.Fatalf("stored version = %+v", list)
	}

	if rec := e.post(versionURL(1, "srv-1", list[0].ID, "restore"), restoreForm(), nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("restore = %d", rec.Code)
	}
	again := e.channel.applied()[1].Match
	if again.Mode != servercfg.ModeFreeRoam || again.Rules == nil || *again.Rules != postedRules {
		t.Fatalf("restored = mode %q, rules %+v", again.Mode, again.Rules)
	}
}

// A preset saved on a newer hostd, applied after the server went back to an
// older one, must not send fields that hostd would refuse.
func TestPresetWithRulesAppliedToAnOlderHostdSendsNone(t *testing.T) {
	e := configEnv(t, false, "Stopped")
	m := configMatch()
	m.Mode, m.Rules = servercfg.ModeRaceWeekend, raceRules()
	v := seedVersion(t, e, 1, "srv-1", m)
	if rec := e.post(versionURL(1, "srv-1", v.ID, "restore"), restoreForm(), nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("restore = %d", rec.Code)
	}
	got := e.channel.applied()[0].Match
	if got.Mode != "" || got.Rules != nil {
		t.Fatalf("restored to an older hostd = mode %q, rules %+v", got.Mode, got.Rules)
	}
}

// A version saved before the rules restores without them, so hostd keeps its own.
func TestVersionWithoutRulesRestoresWithoutThem(t *testing.T) {
	e := raceEnv(t, false, "Stopped")
	v := seedVersion(t, e, 1, "srv-1", configMatch())
	if rec := e.post(versionURL(1, "srv-1", v.ID, "restore"), restoreForm(), nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("restore = %d", rec.Code)
	}
	if got := e.channel.applied()[0].Match; got.Mode != "" || got.Rules != nil {
		t.Fatalf("restored = mode %q, rules %+v", got.Mode, got.Rules)
	}
}

func TestRaceRuleProblemsShowInTheirSection(t *testing.T) {
	e := raceEnv(t, false, "Stopped")
	form := raceForm(servercfg.ModeRaceWeekend)
	form.Set(matchform.RuleName("START_RULE"), "9")
	form.Set("session_mode", "drift")
	rec := e.post(configURL, form, nil)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("apply = %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{`href="#config-rules-title">Jump start penalty must be 0, 1 or 2.`, `href="#config-mode-title">Choose race weekend or free roam.`} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if n := len(e.channel.applied()); n != 0 {
		t.Fatalf("%d applies", n)
	}
}

func TestConfirmationCarriesModeAndRules(t *testing.T) {
	e := raceEnv(t, false, "Running")
	e.channel.reportPlayers("srv-1", 2, 18)
	rec := e.post(configURL, raceForm(servercfg.ModeRaceWeekend), nil)
	body := rec.Body.String()
	if !strings.Contains(body, "Confirm the restart") {
		t.Fatalf("no confirmation: %d", rec.Code)
	}
	for _, want := range []string{`name="race_form" value="1"`, `name="session_mode" value="race_weekend"`,
		`name="rule_start_rule" value="1"`, `name="rule_race_pit_window_end" value="4"`, "Race weekend"} {
		if !strings.Contains(body, want) {
			t.Errorf("confirmation lacks %q", want)
		}
	}
	if strings.Contains(body, `name="rule_race_extra_lap"`) {
		t.Error("confirmation carries an extra lap that was not chosen")
	}
}

func TestMemberSeesTheModeAndRulesInWords(t *testing.T) {
	e := raceEnv(t, true, "Running")
	_, body := e.get(configURL, nil)
	for _, want := range []string{"Session mode", "Race weekend", "Joining the race: open",
		"Extra lap after a timed race: yes", "Jump start penalty: drive-through", "Pit window: 3 to 6"} {
		if !strings.Contains(body, want) {
			t.Errorf("read-only page lacks %q", want)
		}
	}
	e = configEnv(t, true, "Running")
	if _, body = e.get(configURL, nil); strings.Contains(body, "Session mode") {
		t.Error("read-only page for an older hostd shows a session mode")
	}
}

// Race rules apply only to a race: a member's view of free roam leaves them out.
func TestMemberSeesNoRaceRulesInFreeRoam(t *testing.T) {
	e := raceEnv(t, true, "Running")
	m := configMatch()
	m.Race, m.Mode, m.Rules = nil, servercfg.ModeFreeRoam, raceRules()
	e.channel.reportConfig("srv-1", agent.Config{Match: m, Version: cfgVersion, RaceSessions: true})
	_, body := e.get(configURL, nil)
	if !strings.Contains(body, "Free roam") {
		t.Fatal("read-only page lacks the mode")
	}
	for _, bad := range []string{"Race rules", "Jump start penalty"} {
		if strings.Contains(body, bad) {
			t.Errorf("free roam read-only page shows %q", bad)
		}
	}
}

// Free roam deletes [QUALIFY] and [RACE]: the restart confirmation says so.
func TestConfirmationSaysFreeRoamRemovesQualifyAndRace(t *testing.T) {
	e := raceEnv(t, false, "Running")
	e.channel.reportPlayers("srv-1", 2, 18)
	body := e.post(configURL, raceForm(servercfg.ModeFreeRoam), nil).Body.String()
	if !strings.Contains(body, "Free roam removes the qualify and race sessions") {
		t.Fatalf("confirmation lacks the free roam warning:\n%s", body)
	}
	body = e.post(configURL, raceForm(servercfg.ModeRaceWeekend), nil).Body.String()
	if strings.Contains(body, "Free roam removes") {
		t.Fatal("a race weekend confirmation warns about free roam")
	}
}
