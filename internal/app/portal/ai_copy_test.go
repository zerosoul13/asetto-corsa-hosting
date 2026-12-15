package portal_test

import (
	"html"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
)

const copyAIURL = "/portal/servers/srv-1/config/ai/copy?tenant=1"

func vallelungaAILayout() agent.AICapability {
	return agent.AICapability{
		Available: true,
		Layouts: []agent.AILayout{
			{Track: "magione", Server: true, Game: true},
			{Track: "ks_vallelunga", Layout: "club_circuit", Game: true},
		},
	}
}

// vallelungaConfigEnv is a server whose current match is on Vallelunga's Club
// layout, which has no AI line on the server.
func vallelungaConfigEnv(t *testing.T, cap agent.AICapability) *serversEnv {
	t.Helper()
	e := configEnv(t, false, "Stopped")
	e.channel.reportAI("srv-1", cap)
	e.channel.reportConfig("srv-1", agent.Config{Match: vallelungaMatch(), Version: cfgVersion, PasswordSet: true})
	return e
}

func TestOwnerCopiesAILineWithFormValuesAndRedirects(t *testing.T) {
	e := vallelungaConfigEnv(t, vallelungaAILayout())
	e.channel.answer(agents.Result{OK: true, Outcome: "Copied"}, nil)
	rec := e.post(copyAIURL, url.Values{"track": {"ks_vallelunga"}, "layout": {"club_circuit"}}, nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/portal/servers/srv-1/config?tenant=1&ai=copied" {
		t.Fatalf("copy = %d to %q, want a redirect to the config page", rec.Code, rec.Header().Get("Location"))
	}
	calls := e.channel.copiesSent()
	if len(calls) != 1 || calls[0].ID != "srv-1" || calls[0].Track != "ks_vallelunga" || calls[0].Layout != "club_circuit" {
		t.Fatalf("copy calls = %+v", calls)
	}
}

func TestMemberCannotCopyAILine(t *testing.T) {
	e := configEnv(t, true, "Stopped")
	e.channel.reportAI("srv-1", vallelungaAILayout())
	rec := e.post(copyAIURL, url.Values{"track": {"ks_vallelunga"}, "layout": {"club_circuit"}}, nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("member POST = %d, want 403", rec.Code)
	}
	if n := len(e.channel.copiesSent()); n != 0 {
		t.Fatalf("a member sent %d copies", n)
	}
}

func TestCopyAIOfAnotherTenantsServerIs404(t *testing.T) {
	e := configEnv(t, false, "Stopped")
	foreign := e.otherTenant()
	e.addServer("srv-foreign", "vm-other", foreign)
	for _, target := range []string{
		"/portal/servers/srv-foreign/config/ai/copy?tenant=1",
		"/portal/servers/srv-foreign/config/ai/copy?tenant=" + strconv.FormatInt(foreign, 10),
		"/portal/servers/srv-1/config/ai/copy?tenant=" + strconv.FormatInt(foreign, 10),
	} {
		rec := e.post(target, url.Values{"track": {"ks_vallelunga"}, "layout": {"club_circuit"}}, nil)
		if rec.Code != http.StatusNotFound {
			t.Errorf("POST %s = %d, want 404", target, rec.Code)
		}
	}
	if n := len(e.channel.copiesSent()); n != 0 {
		t.Fatalf("%d copies reached another tenant's server", n)
	}
}

func TestCopyAIRefusalShowsTheProblemWith422(t *testing.T) {
	e := vallelungaConfigEnv(t, vallelungaAILayout())
	e.channel.answer(agents.Result{OK: false, Error: "AI line copy is unavailable on this host"}, nil)
	rec := e.post(copyAIURL, url.Values{"track": {"ks_vallelunga"}, "layout": {"club_circuit"}}, nil)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "AI line copy is unavailable on this host") {
		t.Fatalf("refused copy = %d %q", rec.Code, rec.Body.String())
	}
}

func TestCopyAIWhenNotConnectedIs409(t *testing.T) {
	e := vallelungaConfigEnv(t, vallelungaAILayout())
	e.channel.answer(agents.Result{}, agents.ErrNotConnected)
	rec := e.post(copyAIURL, url.Values{"track": {"ks_vallelunga"}, "layout": {"club_circuit"}}, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("copy when not connected = %d, want 409", rec.Code)
	}
}

func TestCopyAIButtonOnlyWhenTheGameHasTheLineAndTheServerDoesNot(t *testing.T) {
	// The game has the line, the server does not: owner gets the button.
	e := vallelungaConfigEnv(t, vallelungaAILayout())
	_, body := e.get(configURL, nil)
	for _, want := range []string{
		"Copy AI line from your game install",
		`action="/portal/servers/srv-1/config/ai/copy?tenant=1"`,
		`name="track" value="ks_vallelunga"`,
		`name="layout" value="club_circuit"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}

	// The game has no line either: no button, and the page says so.
	noGame := vallelungaConfigEnv(t, agent.AICapability{Available: true, Layouts: []agent.AILayout{
		{Track: "magione", Server: true, Game: true},
		{Track: "ks_vallelunga", Layout: "club_circuit", Game: false},
	}})
	_, body = noGame.get(configURL, nil)
	if strings.Contains(body, "Copy AI line from your game install") {
		t.Error("the copy button is shown when the game has no AI line")
	}
	if !strings.Contains(body, "Your game install has no AI line for this layout either.") {
		t.Error("the page does not say the game has no AI line")
	}

	// The server holds a line for another layout: the button warns it replaces it.
	other := vallelungaConfigEnv(t, agent.AICapability{Available: true, Layouts: []agent.AILayout{
		{Track: "magione", Server: true, Game: true},
		{Track: "ks_vallelunga", Layout: "club_circuit", Game: true, Other: true},
	}})
	_, body = other.get(configURL, nil)
	if !strings.Contains(body, "The server's AI line is for another layout; copying replaces it.") {
		t.Error("the page does not warn that copying replaces another layout's AI line")
	}

	// A member never gets the button.
	member := configEnv(t, true, "Stopped")
	member.channel.reportAI("srv-1", vallelungaAILayout())
	member.channel.reportConfig("srv-1", agent.Config{Match: vallelungaMatch(), Version: cfgVersion})
	if _, body = member.get(configURL, nil); strings.Contains(body, "Copy AI line from your game install") {
		t.Error("a member's page offers the copy button")
	}
}

func TestCopiedNoticeShowsOnTheConfigPage(t *testing.T) {
	e := configEnv(t, false, "Stopped")
	_, body := e.get("/portal/servers/srv-1/config?tenant=1&ai=copied", nil)
	if !strings.Contains(body, "AI line copied. It can take a few seconds to show.") {
		t.Error("the config page does not show the copied notice")
	}
}

func TestCopyAIOutcomeUnknownShowsTheNoticeWith502(t *testing.T) {
	e := vallelungaConfigEnv(t, vallelungaAILayout())
	e.channel.answer(agents.Result{}, agents.ErrOutcomeUnknown)
	rec := e.post(copyAIURL, url.Values{"track": {"ks_vallelunga"}, "layout": {"club_circuit"}}, nil)
	want := "Sent, but no answer came back. It may have been copied; reload to see the server's config."
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), html.EscapeString(want)) {
		t.Fatalf("outcome-unknown copy = %d %q, want 502 with %q", rec.Code, rec.Body.String(), want)
	}
}

func TestCopyAIRefusalWithoutProblemsShowsTheWrapAnd422(t *testing.T) {
	e := vallelungaConfigEnv(t, vallelungaAILayout())
	e.channel.answer(agents.Result{OK: false, Error: "hostd could not read the AI line"}, nil)
	rec := e.post(copyAIURL, url.Values{"track": {"ks_vallelunga"}, "layout": {"club_circuit"}}, nil)
	want := "Could not copy the AI line: hostd could not read the AI line"
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), want) {
		t.Fatalf("refused copy = %d %q, want 422 with %q", rec.Code, rec.Body.String(), want)
	}
}

func TestCopyAISingleLayoutTrackPassesAnEmptyLayout(t *testing.T) {
	e := configEnv(t, false, "Stopped")
	e.channel.reportAI("srv-1", agent.AICapability{
		Available: true,
		Layouts:   []agent.AILayout{{Track: "magione", Game: true}},
	})
	e.channel.answer(agents.Result{OK: true, Outcome: "Copied"}, nil)
	rec := e.post(copyAIURL, url.Values{"track": {"magione"}, "layout": {""}}, nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("single-layout copy = %d, want a redirect", rec.Code)
	}
	calls := e.channel.copiesSent()
	if len(calls) != 1 || calls[0].ID != "srv-1" || calls[0].Track != "magione" || calls[0].Layout != "" {
		t.Fatalf("copy calls = %+v, want track magione with an empty layout", calls)
	}
}

func TestCrossOriginCopyAIIsRefused(t *testing.T) {
	e := vallelungaConfigEnv(t, vallelungaAILayout())
	rec := e.post(copyAIURL, url.Values{"track": {"ks_vallelunga"}, "layout": {"club_circuit"}}, map[string]string{"Origin": "https://evil.example"})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin copy = %d, want 403", rec.Code)
	}
	if calls := e.channel.copiesSent(); len(calls) != 0 {
		t.Fatalf("a cross-origin copy reached the agent: %+v", calls)
	}
}
