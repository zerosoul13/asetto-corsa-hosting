package web_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

// raceForm is validForm with the session mode and race rules fieldset.
func raceForm(mode string) map[string][]string {
	form := with(validForm(), "race_form", "1")
	form = with(form, "session_mode", mode)
	for name, value := range map[string]string{
		"rule_is_open": "0", "rule_start_rule": "1",
		"rule_race_pit_window_start": "2", "rule_race_pit_window_end": "5", "rule_race_extra_lap": "on",
	} {
		form = with(form, name, value)
	}
	return form
}

func TestConfigPageShowsSessionModeAndRaceRules(t *testing.T) {
	e := newConfigEnv(t)
	body := e.get("/config").body
	for _, want := range []string{
		`name="race_form" value="1"`, `name="session_mode" value="race_weekend" checked`, `name="session_mode" value="free_roam"`,
		`name="rule_race_pit_window_end" value="0"`, `name="rule_is_open"`, `<option value="1" selected>Open`,
		`name="rule_start_rule"`, `<option value="0" selected>Car locked`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
}

func TestConfigApplyWritesModeAndRaceRules(t *testing.T) {
	e := newConfigEnv(t)
	res := e.apply(raceForm(servercfg.ModeRaceWeekend))
	if res.code != http.StatusSeeOther {
		t.Fatalf("apply: %d\n%s", res.code, res.body)
	}
	want := servercfg.RaceRules{RaceOpen: 0, ExtraLap: true, StartRule: 1, PitWindowStart: 2, PitWindowEnd: 5}
	if got := e.saved(); got.Mode != servercfg.ModeRaceWeekend || *got.Rules != want {
		t.Fatalf("saved mode %q, rules %+v", got.Mode, got.Rules)
	}
	body := e.get("/config").body
	for _, kept := range []string{`name="rule_race_pit_window_end" value="5"`, `name="rule_race_extra_lap" checked`, `<option value="0" selected>Closed`} {
		if !strings.Contains(body, kept) {
			t.Errorf("page after apply lacks %q", kept)
		}
	}
}

func TestConfigApplyFreeRoamRemovesQualifyAndRace(t *testing.T) {
	e := newConfigEnv(t)
	if res := e.apply(raceForm(servercfg.ModeFreeRoam)); res.code != http.StatusSeeOther {
		t.Fatalf("apply: %d\n%s", res.code, res.body)
	}
	text := string(e.file("server_cfg.ini"))
	for _, gone := range []string{"[QUALIFY]", "[RACE]"} {
		if strings.Contains(text, gone) {
			t.Errorf("%s is still in server_cfg.ini", gone)
		}
	}
	if !strings.Contains(e.get("/config").body, `name="session_mode" value="free_roam" checked`) {
		t.Error("the page does not show free roam after applying it")
	}
}

// Practice and qualify without a race is a race weekend hostd still saves.
func TestConfigApplyRaceWeekendWithoutARace(t *testing.T) {
	e := newConfigEnv(t)
	if res := e.apply(with(raceForm(servercfg.ModeRaceWeekend), "race_length", "0")); res.code != http.StatusSeeOther {
		t.Fatalf("apply: %d\n%s", res.code, res.body)
	}
	if got := e.saved(); got.Race != nil || got.Qualify == nil || got.Mode != servercfg.ModeRaceWeekend {
		t.Fatalf("saved %+v", got.Match)
	}
}

func TestConfigApplyShowsARuleProblem(t *testing.T) {
	e := newConfigEnv(t)
	res := e.apply(with(raceForm(servercfg.ModeRaceWeekend), "rule_start_rule", "4"))
	if res.code != http.StatusUnprocessableEntity || !strings.Contains(res.body, "Jump start penalty must be 0, 1 or 2.") {
		t.Fatalf("apply: %d\n%s", res.code, res.body)
	}
	if !strings.Contains(res.body, `name="rule_start_rule"`) {
		t.Fatal("the rejected form is not shown again")
	}
}
