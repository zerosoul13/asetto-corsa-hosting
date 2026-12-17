package portal_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
)

// twoPlayers is a roster with two drivers connected, in slots 0 and 2.
func twoPlayers() agent.Roster {
	return agent.Roster{Players: []agent.Player{{Slot: 0, Name: "Alice", Car: "ks_mazda_mx5_cup"}, {Slot: 2, Name: "Bob", Car: "ks_toyota_gt86"}}}
}

// reportRoster makes a server list its players, as hostd's status frame does.
func (f *fakeServers) reportRoster(id string, r agent.Roster) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rosters[id] = r.Cleaned()
}

// rosterServer is a running server with live controls on and two players.
func rosterServer(t *testing.T, member bool) *serversEnv {
	t.Helper()
	e := liveServer(t, member)
	e.channel.reportPlayers("srv-1", 2, 18)
	e.channel.reportRoster("srv-1", twoPlayers())
	return e
}

var hx = map[string]string{"HX-Request": "true"}

func TestTheCardListsThePlayersAndTheStatusPollFollowsThem(t *testing.T) {
	e := rosterServer(t, false)
	_, page := e.get("/portal/servers", nil)
	for _, want := range []string{
		`aria-label="Players on vm-1"`, `<span class="roster-name">Alice</span> <span class="roster-car muted">ks_mazda_mx5_cup</span>`,
		`<span class="roster-name">Bob</span>`, `aria-label="Kick Alice"`, `aria-label="Ban Bob"`, `name="slot" value="2"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	e.channel.reportRoster("srv-1", agent.Roster{Players: twoPlayers().Players[:1]})
	_, status := e.get("/portal/servers/status?tenant=1", nil)
	if !strings.Contains(status, ">Alice</span>") || strings.Contains(status, ">Bob</span>") {
		t.Fatalf("the status poll still lists a player who left: %s", status)
	}
}

func TestAPlayerNameIsEscapedAndCut(t *testing.T) {
	e := liveServer(t, false)
	e.channel.reportRoster("srv-1", agent.Roster{Players: []agent.Player{
		{Slot: 1, Name: "<script>alert(1)</script>", Car: "car<b>"},
		{Slot: 3, Name: "\u202eevil" + strings.Repeat("x", 100) + "\n", Car: "c"},
	}})
	_, page := e.get("/portal/servers", nil)
	if strings.Contains(page, "<script>alert(1)") || strings.Contains(page, "car<b>") {
		t.Fatal("a player name or car reached the page unescaped")
	}
	if !strings.Contains(page, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Fatal("the escaped name is not shown")
	}
	long := "evil" + strings.Repeat("x", agent.MaxPlayerNameRunes-len("evil"))
	if !strings.Contains(page, `<span class="roster-name">`+long+`</span>`) || strings.Contains(page, "\u202e") || strings.Contains(page, long+"x") {
		t.Fatal("a long name with a bidi override was not cleaned and cut")
	}
}

func TestMembersSeeThePlayersWithoutControls(t *testing.T) {
	e := rosterServer(t, true)
	_, page := e.get("/portal/servers", nil)
	if !strings.Contains(page, ">Alice</span>") || !strings.Contains(page, ">Bob</span>") {
		t.Fatal("a member does not see who is on the server")
	}
	if strings.Contains(page, "/live/kick") || strings.Contains(page, "/live/ban") || strings.Contains(page, "steamcommunity") {
		t.Fatal("a member is offered kick or ban, or sees a Steam ID")
	}
	for _, seg := range []string{"kick", "ban"} {
		if rec := e.post("/portal/servers/srv-1/live/"+seg+"?tenant=1", url.Values{"slot": {"0"}, "name": {"Alice"}, "confirm": {"1"}}, nil); rec.Code != http.StatusForbidden {
			t.Errorf("member %s = %d, want 403", seg, rec.Code)
		}
	}
	if calls, acts := e.channel.calls(), e.liveActions(); len(calls) != 0 || len(acts) != 0 {
		t.Fatalf("a member's kick or ban went through: %v %v", calls, acts)
	}
}

func TestAnOlderHostdShowsTheCountOnly(t *testing.T) {
	e := liveServer(t, false)
	e.channel.reportPlayers("srv-1", 2, 18)
	_, page := e.get("/portal/servers", nil)
	if !strings.Contains(page, "2 / 18 players") || strings.Contains(page, `class="roster"`) {
		t.Fatal("without a player list the card should show the count alone")
	}

	preKick := liveConfig()
	preKick.Live.Commands = []string{agent.LiveSetTime, agent.LiveSetWeather, agent.LiveSay} // a hostd built before kick and ban
	e.channel.reportConfig("srv-1", preKick)
	e.channel.reportRoster("srv-1", twoPlayers())
	_, page = e.get("/portal/servers", nil)
	if !strings.Contains(page, ">Alice</span>") || strings.Contains(page, "/live/kick") || strings.Contains(page, "/live/ban") {
		t.Fatal("a hostd that does not run kick and ban should list the players without controls")
	}
	rec := e.post("/portal/servers/srv-1/live/kick?tenant=1", url.Values{"slot": {"0"}, "name": {"Alice"}, "confirm": {"1"}}, nil)
	if !strings.Contains(rec.Body.String(), "does not offer kick") || len(e.channel.calls()) != 0 {
		t.Fatalf("kick to a hostd without it = %s, sent %v", rec.Body.String(), e.channel.calls())
	}
}

func TestKickAsksWithTheNameThenKicksAndRecordsIt(t *testing.T) {
	e := rosterServer(t, false)
	rec := e.post("/portal/servers/srv-1/live/kick?tenant=1", url.Values{"slot": {"2"}, "name": {"Bob"}}, hx)
	body := rec.Body.String()
	if !strings.Contains(body, "Kick Bob (ks_toyota_gt86) off the server now?") || !strings.Contains(body, `action="/portal/servers/srv-1/live/kick?tenant=1"`) ||
		!strings.Contains(body, `<input type="hidden" name="slot" value="2">`) || !strings.Contains(body, `<input type="hidden" name="name" value="Bob">`) {
		t.Fatalf("kick confirmation = %s", body)
	}
	if calls, acts := e.channel.calls(), e.liveActions(); len(calls) != 0 || len(acts) != 0 {
		t.Fatalf("an unconfirmed kick went out or was recorded: %v %v", calls, acts)
	}

	e.channel.answer(agents.Result{OK: true, Outcome: agent.OutcomeConfirmed, Reply: "Player kicked."}, nil)
	rec = e.post("/portal/servers/srv-1/live/kick?tenant=1", url.Values{"slot": {"2"}, "name": {"Bob"}, "confirm": {"1"}}, hx)
	if !strings.Contains(rec.Body.String(), `role="status">Bob was kicked.</p>`) {
		t.Fatalf("confirmed kick = %s", rec.Body.String())
	}
	if calls := e.channel.calls(); len(calls) != 1 || calls[0] != "srv-1/live:kick 2 Bob" {
		t.Fatalf("sent = %v", calls)
	}
	acts := e.liveActions()
	if len(acts) != 1 || acts[0].Action != "kick" || acts[0].Args != "Bob (car slot 2)" || acts[0].Outcome != store.LiveConfirmed || acts[0].Result != "Bob was kicked." || acts[0].ActorID == 0 {
		t.Fatalf("audit = %+v", acts)
	}
	if !strings.Contains(rec.Body.String(), "Kick: Bob (car slot 2)") {
		t.Fatal("the card does not list the kick among the recent live changes")
	}
}

func TestBanWarnsThatItIsPermanent(t *testing.T) {
	e := rosterServer(t, false)
	rec := e.post("/portal/servers/srv-1/live/ban?tenant=1", url.Values{"slot": {"0"}, "name": {"Alice"}}, hx)
	body := rec.Body.String()
	if !strings.Contains(body, "Ban Alice (ks_mazda_mx5_cup) permanently?") || !strings.Contains(body, "has no unban") ||
		!strings.Contains(body, `class="confirm confirm-danger"`) || !strings.Contains(body, `class="btn btn-danger" type="submit">Ban Alice permanently</button>`) {
		t.Fatalf("ban confirmation = %s", body)
	}
	e.channel.answer(agents.Result{OK: true, Outcome: agent.OutcomeConfirmed, Reply: "Player banned."}, nil)
	rec = e.post("/portal/servers/srv-1/live/ban?tenant=1", url.Values{"slot": {"0"}, "name": {"Alice"}, "confirm": {"1"}}, hx)
	if !strings.Contains(rec.Body.String(), "Alice was banned.") {
		t.Fatalf("confirmed ban = %s", rec.Body.String())
	}
	if acts := e.liveActions(); len(acts) != 1 || acts[0].Action != "ban" || acts[0].Outcome != store.LiveConfirmed {
		t.Fatalf("audit = %+v", acts)
	}
}

func TestAKickIsNotSentWhenTheSlotChangedHands(t *testing.T) {
	e := rosterServer(t, false)
	// Bob confirmed in slot 2, then left, and Carol took that car.
	e.channel.reportRoster("srv-1", agent.Roster{Players: []agent.Player{{Slot: 0, Name: "Alice"}, {Slot: 2, Name: "Carol"}}})
	rec := e.post("/portal/servers/srv-1/live/kick?tenant=1", url.Values{"slot": {"2"}, "name": {"Bob"}, "confirm": {"1"}}, hx)
	if !strings.Contains(rec.Body.String(), "Not sent: Bob is no longer in car slot 2; the player list changed.") {
		t.Fatalf("kick of a changed slot = %s", rec.Body.String())
	}
	if calls := e.channel.calls(); len(calls) != 0 {
		t.Fatalf("a kick went to a changed slot: %v", calls)
	}
	if acts := e.liveActions(); len(acts) != 1 || acts[0].Outcome != store.LiveRefused || !strings.HasPrefix(acts[0].Result, "Not sent:") {
		t.Fatalf("audit = %+v", acts)
	}

	// The portal's list still matches, but hostd's fresh read does not.
	e.channel.reportRoster("srv-1", twoPlayers())
	e.channel.answer(agents.Result{Outcome: agent.OutcomeRejected, Error: "nothing was sent: that car slot no longer holds the player you confirmed; the player list changed"}, nil)
	rec = e.post("/portal/servers/srv-1/live/kick?tenant=1", url.Values{"slot": {"2"}, "name": {"Bob"}, "confirm": {"1"}}, hx)
	if !strings.Contains(rec.Body.String(), "Refused: nothing was sent: that car slot no longer holds the player you confirmed") {
		t.Fatalf("hostd refusal = %s", rec.Body.String())
	}
	if acts := e.liveActions(); len(acts) != 2 || acts[0].Outcome != store.LiveRefused {
		t.Fatalf("audit = %+v", acts)
	}
}

func TestAKickTheServerRefusesIsShownAndRecorded(t *testing.T) {
	e := rosterServer(t, false)
	e.channel.answer(agents.Result{Outcome: agent.OutcomeRejected, Error: "You cannot kick an administrator"}, nil)
	rec := e.post("/portal/servers/srv-1/live/kick?tenant=1", url.Values{"slot": {"0"}, "name": {"Alice"}, "confirm": {"1"}}, hx)
	if !strings.Contains(rec.Body.String(), "Refused: You cannot kick an administrator") {
		t.Fatalf("refused kick = %s", rec.Body.String())
	}
	if acts := e.liveActions(); len(acts) != 1 || acts[0].Outcome != store.LiveRefused {
		t.Fatalf("audit = %+v", acts)
	}
	for _, bad := range []url.Values{{"slot": {"x"}, "name": {"Alice"}}, {"slot": {"0"}}, {"slot": {"300"}, "name": {"Alice"}}} {
		bad.Set("confirm", "1")
		if rec := e.post("/portal/servers/srv-1/live/kick?tenant=1", bad, hx); !strings.Contains(rec.Body.String(), "Not sent:") {
			t.Fatalf("bad kick %v = %s", bad, rec.Body.String())
		}
	}
	if calls := e.channel.calls(); len(calls) != 1 {
		t.Fatalf("sent = %v", calls)
	}
}

func TestNoPlayerListWhileStopped(t *testing.T) {
	e := rosterServer(t, false)
	e.channel.report("srv-1", "Stopped", time.Now())
	_, page := e.get("/portal/servers", nil)
	if strings.Contains(page, `class="roster"`) {
		t.Fatal("a stopped server lists players")
	}
}
