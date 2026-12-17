package agent

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestKickBuildsTheSlotCommandOnly(t *testing.T) {
	for _, c := range []struct {
		cmd  LiveCommand
		want string
	}{
		{LiveCommand{Command: LiveKick, Slot: intp(3), Name: "Bob"}, "kick 3"},
		{LiveCommand{Command: LiveKick, Slot: intp(0), Name: "Alice Smith"}, "kick 0"},
		{LiveCommand{Command: LiveKick, Slot: intp(MaxPlayerSlot), Name: "7"}, "kick 255"},
	} {
		got, err := c.cmd.RCON()
		if err != nil || got.String() != c.want {
			t.Errorf("%+v.RCON() = %q, %v; want %q", c.cmd, got.String(), err, c.want)
		}
	}
	for name, c := range map[string]LiveCommand{
		"no slot":              {Command: LiveKick, Name: "Bob"},
		"no name":              {Command: LiveKick, Slot: intp(1)},
		"negative slot":        {Command: LiveKick, Slot: intp(-1), Name: "Bob"},
		"slot too high":        {Command: LiveKick, Slot: intp(256), Name: "Bob"},
		"ban is not a command": {Command: "ban", Slot: intp(1), Name: "Bob"},
		"uncleaned name":       {Command: LiveKick, Slot: intp(1), Name: "Bob\n"},
		"bidi name":            {Command: LiveKick, Slot: intp(1), Name: "\u202eBob"},
		"name too long":        {Command: LiveKick, Slot: intp(1), Name: strings.Repeat("b", MaxPlayerNameRunes+1)},
		"kick with text":       {Command: LiveKick, Slot: intp(1), Name: "Bob", Text: "x"},
		"kick with time":       {Command: LiveKick, Slot: intp(1), Name: "Bob", Time: "13:45"},
		"say with a player":    {Command: LiveSay, Text: "hi", Slot: intp(1)},
		"time with a name":     {Command: LiveSetTime, Time: "13:45", Name: "Bob"},
		"weather with a slot":  {Command: LiveSetWeather, Weather: intp(1), Slot: intp(1)},
	} {
		if got, err := c.RCON(); err == nil {
			t.Errorf("%s: RCON() = %q, want an error", name, got.String())
		}
	}
	if got := (LiveCommand{Command: LiveKick, Slot: intp(3), Name: "Bob"}).Describe(); got != "kick 3 Bob" {
		t.Fatalf("Describe = %q", got)
	}
}

func TestKickReplyNeverPassesOnTheSteamID(t *testing.T) {
	const steam = "76561198000000000"
	for _, c := range []struct{ reply, want string }{
		{"Steam profile of Bob: https://steamcommunity.com/profiles/" + steam, "Player kicked."},
		{"You cannot kick an administrator", "You cannot kick an administrator"},
		{"This player is not connected.", "This player is not connected."},
		{"Something new about " + steam, ""},
		{"", ""},
	} {
		got := KickReply(c.reply)
		if got != c.want || strings.Contains(got, steam) {
			t.Errorf("KickReply(%q) = %q, want %q", c.reply, got, c.want)
		}
	}
	for _, c := range []struct{ command, reply, want string }{
		{LiveKick, "Player kicked.", LiveConfirmed},
		{LiveKick, "Player banned.", LiveAnswered},
		{LiveKick, "You cannot kick an administrator", LiveRejected},
		{LiveKick, "This player is not connected.", LiveRejected},
		{LiveKick, "", LiveAnswered},
	} {
		if got := LiveVerdict(c.command, c.reply); got != c.want {
			t.Errorf("LiveVerdict(%q, %q) = %q, want %q", c.command, c.reply, got, c.want)
		}
	}
}

func TestAKickResultCarriesNoSteamID(t *testing.T) {
	h := &liveHook{reply: "Steam profile of Bob: https://steamcommunity.com/profiles/76561198000000000"}
	res, logs := runLive(t, h.run, Frame{Live: &LiveCommand{Command: LiveKick, Slot: intp(2), Name: "Bob"}})
	if !res.OK || res.Outcome != OutcomeConfirmed || res.Reply != "Player kicked." {
		t.Fatalf("result = %+v", res)
	}
	if strings.Contains(logs, "7656119") || strings.Contains(logs, "Bob") {
		t.Fatalf("the log carries the Steam ID or the player: %s", logs)
	}
}

func TestCleanPlayerTextDropsControlAndBidiAndCuts(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"Alice", "Alice"},
		{"  Bob \n", "Bob"},
		{"\u202eevil\u202c\u200b\u2066", "evil"},
		{"a\x00b\x1bc\x7f", "abc"},
		{"bad\xffutf8", "badutf8"},
		{"<b>x</b>", "<b>x</b>"}, // escaping is the page's job
		{strings.Repeat("é", 40), strings.Repeat("é", MaxPlayerNameRunes)},
	} {
		if got := CleanPlayerText(c.in, MaxPlayerNameRunes); got != c.want {
			t.Errorf("CleanPlayerText(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestRosterRoundTripsOnTheStatusFrameWithinBounds(t *testing.T) {
	r := Roster{Players: []Player{{Slot: 0, Name: "Alice", Car: "ks_mazda_mx5_cup"}, {Slot: 2, Name: "Bob", Car: "ks_toyota_gt86"}}}
	var wire bytes.Buffer
	if err := NewCodec(nil, &wire).Write(Frame{Type: TypeStatus, State: "Running", Roster: &r}); err != nil {
		t.Fatal(err)
	}
	got, err := NewCodec(strings.NewReader(wire.String()), nil).Read()
	if err != nil || got.Roster == nil || len(got.Roster.Players) != 2 || got.Roster.Players[1] != r.Players[1] {
		t.Fatalf("decoded %+v, %v", got.Roster, err)
	}

	empty := Roster{Players: []Player{}}
	wire.Reset()
	_ = NewCodec(nil, &wire).Write(Frame{Type: TypeStatus, State: "Running", Roster: &empty})
	if got, err := NewCodec(strings.NewReader(wire.String()), nil).Read(); err != nil || got.Roster == nil || len(got.Roster.Players) != 0 {
		t.Fatalf("a known empty list = %+v, %v; want it kept", got.Roster, err)
	}
	if got, _ := NewCodec(strings.NewReader(`{"type":"status","state":"Running"}`+"\n"), nil).Read(); got.Roster != nil {
		t.Fatal("an older hostd's frame decoded with a list")
	}
	if got, err := NewCodec(strings.NewReader(`{"type":"status","roster":{"players":[{"slot":1,"name":"A","car":"c","nation":"x"}],"future":1}}`+"\n"), nil).Read(); err != nil || got.Roster == nil {
		t.Fatalf("a newer hostd's extra fields = %v", err)
	}

	for name, line := range map[string]string{
		"too many":      `{"type":"status","roster":{"players":[` + strings.Repeat(`{"slot":1,"name":"a"},`, MaxRosterPlayers) + `{"slot":1,"name":"a"}]}}`,
		"long name":     `{"type":"status","roster":{"players":[{"slot":1,"name":"` + strings.Repeat("a", maxPlayerTextBytes+1) + `"}]}}`,
		"bad slot":      `{"type":"status","roster":{"players":[{"slot":256,"name":"a"}]}}`,
		"not an object": `{"type":"status","roster":[1]}`,
	} {
		if _, err := NewCodec(strings.NewReader(line+"\n"), nil).Read(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestAFullRosterFitsAFrame(t *testing.T) {
	r := Roster{}
	for i := range MaxRosterPlayers {
		r.Players = append(r.Players, Player{Slot: i, Name: strings.Repeat("<", MaxPlayerNameRunes), Car: strings.Repeat("&", MaxPlayerCarRunes)})
	}
	var wire bytes.Buffer
	if err := NewCodec(nil, &wire).Write(Frame{Type: TypeStatus, State: "Running", Players: intp(64), MaxPlayers: intp(64), Session: SessionRace, Roster: &r}); err != nil {
		t.Fatalf("a full roster does not fit a frame: %v", err)
	}
}

func TestRosterCleanedDropsNamelessAndCuts(t *testing.T) {
	var r Roster
	for i := range MaxRosterPlayers + 5 {
		r.Players = append(r.Players, Player{Slot: i % 200, Name: "p"})
	}
	r.Players[0] = Player{Slot: 0, Name: "\u202e "}
	r.Players[1] = Player{Slot: 300, Name: "x"}
	got := r.Cleaned()
	if len(got.Players) != MaxRosterPlayers || got.Players[0].Slot != 2 {
		t.Fatalf("cleaned = %d players, first %+v", len(got.Players), got.Players[0])
	}
	if p, ok := got.Player(5); !ok || p.Name != "p" {
		t.Fatal("Player(5) not found")
	}
	if _, ok := got.Player(1); ok {
		t.Fatal("an out-of-range slot survived")
	}
}

func TestClientSendsTheRosterWhileRunningAndResendsWhenItChanges(t *testing.T) {
	url, frames := statusServer(t)
	var current atomic.Pointer[Roster]
	c := &Client{
		URL: url, Credential: "x", Controller: runningController{},
		Roster: func() (Roster, bool) {
			r := current.Load()
			if r == nil {
				return Roster{}, false
			}
			return *r, true
		},
		Heartbeat: time.Hour, StatusPoll: 5 * time.Millisecond,
		MinBackoff: 5 * time.Millisecond, MaxBackoff: 10 * time.Millisecond,
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	go func() { _ = c.Run(ctx) }()
	next := func() Frame {
		select {
		case f := <-frames:
			return f
		case <-ctx.Done():
			t.Fatal("no status frame arrived")
			return Frame{}
		}
	}
	if f := next(); f.Roster != nil {
		t.Fatalf("first status = %+v, want no list while unknown", f)
	}
	two := Roster{Players: []Player{{Slot: 0, Name: "Alice"}, {Slot: 2, Name: "Bob\u202e"}}}
	current.Store(&two)
	f := next()
	if f.Roster == nil || len(f.Roster.Players) != 2 || f.Roster.Players[1].Name != "Bob" {
		t.Fatalf("status = %+v, want two players, cleaned", f.Roster)
	}
	one := Roster{Players: two.Players[:1]}
	current.Store(&one)
	if f := next(); f.Roster == nil || len(f.Roster.Players) != 1 {
		t.Fatalf("status after one left = %+v", f.Roster)
	}
}

func TestTheClientRefusesABan(t *testing.T) {
	h := &liveHook{reply: "Steam profile of Bob: https://steamcommunity.com/profiles/76561198000000000"}
	res, _ := runLive(t, h.run, Frame{Live: &LiveCommand{Command: "ban", Slot: intp(2), Name: "Bob"}})
	if res.OK || !strings.Contains(res.Error, "unknown command") || len(h.calls) != 0 {
		t.Fatalf("ban = %+v, calls %+v; want it refused before the hook", res, h.calls)
	}
	if slices.Contains(LiveCommands, "ban") {
		t.Fatal("LiveCommands lists ban")
	}
}
