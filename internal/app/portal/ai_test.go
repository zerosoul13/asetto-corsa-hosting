package portal_test

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

func aiCapable() agent.AICapability {
	return agent.AICapability{
		Available: true, ServerVersion: "0.0.54", Plugin: "RubberbandPlugin",
		Layouts: []agent.AILayout{{Track: "magione", Server: true, Game: true}, {Track: "ks_vallelunga", Layout: "club_circuit", Game: true}},
	}
}

func aiForm(track string) url.Values {
	f := configForm(track)
	f.Set("max_clients", "4")
	f.Set("ai_form", "1")
	f.Set("ai_on", "on")
	f.Set("ai_slots", "5")
	f.Set("ai_difficulty", "Hard")
	f.Set("ai_overtaking", "on")
	return f
}

func TestAIFieldsetIsHiddenWithoutTheCapabilityAndSaysWhy(t *testing.T) {
	e := configEnv(t, false, "Stopped")
	_, body := e.get(configURL, nil)
	if strings.Contains(body, `name="ai_on"`) || !strings.Contains(body, "AI opponents") {
		t.Fatal("controls shown without a capability, or no section")
	}
	e.channel.reportAI("srv-1", agent.AICapability{Reason: "RubberbandPlugin not installed: see deploy docs"})
	_, body = e.get(configURL, nil)
	if strings.Contains(body, `name="ai_on"`) || !strings.Contains(body, "RubberbandPlugin not installed: see deploy docs") {
		t.Fatalf("unavailable capability: controls shown or reason missing")
	}
}

func TestAIFieldsetShowsControlsWhenAvailable(t *testing.T) {
	e := configEnv(t, false, "Stopped")
	e.channel.reportAI("srv-1", aiCapable())
	_, body := e.get(configURL, nil)
	for _, want := range []string{`name="ai_on"`, `name="ai_slots"`, `name="ai_difficulty"`, `name="ai_overtaking"`, `<option value="Impossible"`} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(body, "no AI line") {
		t.Error("magione has an AI line but the page says it has none")
	}
}

func TestAIFieldsetSaysWhenTheLayoutHasNoAILine(t *testing.T) {
	e := configEnv(t, false, "Stopped")
	e.channel.reportAI("srv-1", aiCapable())
	m := vallelungaMatch()
	e.channel.reportConfig("srv-1", agent.Config{Match: m, Version: cfgVersion})
	_, body := e.get(configURL, nil)
	if !strings.Contains(body, "This layout has no AI line on the server") {
		t.Fatal("no sentence about the missing AI line")
	}
}

func TestMemberSeesAIReadOnlyAndCannotPost(t *testing.T) {
	e := configEnv(t, true, "Stopped")
	e.channel.reportAI("srv-1", aiCapable())
	m := configMatch()
	m.AI = &servercfg.AISetup{Slots: 5, Difficulty: "Hard"}
	e.channel.reportConfig("srv-1", agent.Config{Match: m, Version: cfgVersion})
	_, body := e.get(configURL, nil)
	if strings.Contains(body, `name="ai_on"`) || !strings.Contains(body, "Hard, 5 cars") {
		t.Fatal("a member must see the AI setting, without controls")
	}
	if rec := e.post(configURL, aiForm("magione"), nil); rec.Code != http.StatusForbidden {
		t.Fatalf("member POST = %d, want 403", rec.Code)
	}
}

func TestPostWithAIAppliesItAndRecordsIt(t *testing.T) {
	e := configEnv(t, false, "Stopped")
	e.channel.reportAI("srv-1", aiCapable())
	form := aiForm("magione")
	if rec := e.post(configURL, form, nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("apply = %d: %s", rec.Code, rec.Body)
	}
	calls := e.channel.applied()
	want := &servercfg.AISetup{Slots: 5, Difficulty: "Hard", Overtaking: true}
	if len(calls) != 1 || calls[0].Match.AI == nil || *calls[0].Match.AI != *want {
		t.Fatalf("applies = %+v, want AI %+v", calls, want)
	}
	if got := versionsOf(t, e); len(got) != 1 || got[0].Match.AI == nil || *got[0].Match.AI != *want {
		t.Fatalf("recorded version = %+v", got)
	}
}

func TestPostWithBadAIIsRefusedBeforeHostd(t *testing.T) {
	e := configEnv(t, false, "Stopped")
	e.channel.reportAI("srv-1", aiCapable())
	form := aiForm("magione")
	form.Set("ai_difficulty", "Godlike")
	if rec := e.post(configURL, form, nil); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("POST = %d, want 422", rec.Code)
	}
	if len(e.channel.applied()) != 0 {
		t.Fatal("a bad AI setup reached hostd")
	}
}

func TestPresetWithAIRestoresAIAndShowsIt(t *testing.T) {
	e := configEnv(t, false, "Stopped")
	e.channel.reportAI("srv-1", aiCapable())
	m := configMatch()
	m.MaxClients = 4
	m.AI = &servercfg.AISetup{Slots: 6, Difficulty: "Hard"}
	v := seedVersion(t, e, 1, "srv-1", m)
	if rec := e.post("/portal/servers/srv-1/config/versions/"+strconv.FormatInt(v.ID, 10)+"/preset?tenant=1", url.Values{"name": {"Thursday GT3"}}, nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("save preset = %d", rec.Code)
	}
	_, body := e.get(configURL, nil)
	if !strings.Contains(body, "vs Hard AI (6)") {
		t.Fatal("preset list lacks \"vs Hard AI (6)\"")
	}
	if rec := e.post("/portal/servers/srv-1/config/versions/"+strconv.FormatInt(v.ID, 10)+"/restore?tenant=1", restoreForm(), nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("restore = %d: %s", rec.Code, rec.Body)
	}
	calls := e.channel.applied()
	if len(calls) != 1 || calls[0].Match.AI == nil || calls[0].Match.AI.Slots != 6 || calls[0].Match.AI.Difficulty != "Hard" {
		t.Fatalf("restore applied %+v", calls)
	}
}

func TestServerCardShowsTheAISetup(t *testing.T) {
	e := configEnv(t, false, "Running")
	m := configMatch()
	m.AI = &servercfg.AISetup{Slots: 5, Difficulty: "Hard"}
	e.channel.reportConfig("srv-1", agent.Config{Match: m, Version: cfgVersion})
	_, body := e.get("/portal/servers?tenant=1", nil)
	if !strings.Contains(body, "AI: Hard, 5 cars") {
		t.Fatal("server card lacks the AI line")
	}
}

func TestApplyWithoutTheAIFieldsetKeepsAI(t *testing.T) {
	e := configEnv(t, false, "Stopped") // no capability: the page has no AI fieldset
	m := configMatch()
	m.MaxClients = 4
	m.AI = &servercfg.AISetup{Slots: 2, Difficulty: "Hard", Overtaking: true}
	m.Track, m.TrackLayout = "magione", ""
	e.channel.reportConfig("srv-1", agent.Config{Match: m, Version: cfgVersion})
	form := configForm("magione")
	form.Set("max_clients", "4")
	form.Set("name", "Renamed")
	if rec := e.post(configURL, form, nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("apply = %d: %s", rec.Code, rec.Body)
	}
	calls := e.channel.applied()
	if len(calls) != 1 || calls[0].Match.AI == nil || *calls[0].Match.AI != *m.AI || calls[0].Match.Name != "Renamed" {
		t.Fatalf("applies = %+v, want AI kept", calls)
	}
}

func TestRestartConfirmationNamesTheAI(t *testing.T) {
	e := configEnv(t, false, "Running")
	e.channel.reportAI("srv-1", aiCapable())
	e.channel.reportPlayers("srv-1", 2, 18)
	rec := e.post(configURL, aiForm("magione"), nil)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, "AI: 5 cars, Hard") || !strings.Contains(body, `name="ai_form" value="1"`) {
		t.Fatalf("confirmation = %d, lacks the AI line or the marker", rec.Code)
	}
}

func TestFieldsetCarriesTheMarker(t *testing.T) {
	e := configEnv(t, false, "Stopped")
	e.channel.reportAI("srv-1", aiCapable())
	if _, body := e.get(configURL, nil); !strings.Contains(body, `name="ai_form" value="1"`) {
		t.Fatal("the fieldset has no ai_form marker")
	}
}

func TestPostAIWithNoFreePitBoxesShowsASummaryWithTheNumbers(t *testing.T) {
	e := configEnv(t, false, "Stopped")
	e.channel.reportAI("srv-1", aiCapable())
	form := aiForm("magione")
	form.Set("max_clients", "18")
	rec := e.post(configURL, form, nil)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("POST = %d, want 422", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"Not applied. Fix the problems below",
		"There is no pit box left for an AI car: the layout has 18 pit boxes and 18 players. Lower the number of players.",
		`href="#config-ai-title"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if calls := e.channel.applied(); len(calls) != 0 {
		t.Fatalf("applied = %+v, want none", calls)
	}
}

func TestAICardSaysHowManyPitBoxesAreLeftForAI(t *testing.T) {
	e := configEnv(t, false, "Stopped")
	e.channel.reportAI("srv-1", aiCapable())
	m := configMatch()
	m.MaxClients = 4
	e.channel.reportConfig("srv-1", agent.Config{Match: m, Version: cfgVersion, PasswordSet: true})
	_, body := e.get(configURL, nil)
	if !strings.Contains(body, "Magione has 18 pit boxes. With 4 players, 14 are left for AI cars.") {
		t.Fatal("the AI card does not say how many pit boxes are left")
	}
}

func TestCopyAIFormIsNotNestedInTheConfigForm(t *testing.T) {
	e := configEnv(t, false, "Stopped")
	e.channel.reportAI("srv-1", aiCapable())
	e.channel.reportConfig("srv-1", agent.Config{Match: vallelungaMatch(), Version: cfgVersion, PasswordSet: true})
	_, body := e.get(configURL, nil)
	open := `<form class="form config-form"`
	start := strings.Index(body, open)
	if start < 0 {
		t.Fatal("the page has no config form")
	}
	rest := body[start+len(open):]
	end := strings.Index(rest, "</form>")
	if end < 0 {
		t.Fatal("the config form is not closed")
	}
	if strings.Contains(rest[:end], "<form") {
		t.Fatal("the config form contains a nested form")
	}
	if !strings.Contains(body, `<button class="btn btn-primary" type="submit" form="ai-copy-form">Copy AI line from your game install</button>`) {
		t.Fatal("the copy button is not tied to the ai-copy-form")
	}
	if !strings.Contains(body, `<form id="ai-copy-form"`) {
		t.Fatal("the page has no ai-copy-form")
	}
}

func TestAIPitboxTextCoversTheEdges(t *testing.T) {
	for _, tc := range []struct {
		players string
		want    string
	}{
		{"17", "Magione has 18 pit boxes. With 17 players, 1 is left for an AI car."},
		{"18", "Magione has 18 pit boxes and all of them are taken by players."},
		{"25", "Magione has 18 pit boxes and all of them are taken by players."},
	} {
		e := configEnv(t, false, "Stopped")
		e.channel.reportAI("srv-1", aiCapable())
		m := configMatch()
		m.MaxClients, _ = strconv.Atoi(tc.players)
		e.channel.reportConfig("srv-1", agent.Config{Match: m, Version: cfgVersion})
		if _, body := e.get(configURL, nil); !strings.Contains(body, tc.want) {
			t.Errorf("%s players: page lacks %q", tc.players, tc.want)
		}
	}
}

func TestAIPitboxTextHiddenWhenAIUnavailable(t *testing.T) {
	e := configEnv(t, false, "Stopped")
	e.channel.reportAI("srv-1", agent.AICapability{Reason: "RubberbandPlugin not installed"})
	if _, body := e.get(configURL, nil); strings.Contains(body, "pit boxes. With") || strings.Contains(body, "taken by players") {
		t.Fatal("pit box arithmetic shown while AI is unavailable")
	}
}
