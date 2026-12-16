package agent

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestLiveCommandBuildsOnlyAllowlistedRCON(t *testing.T) {
	for _, c := range []struct {
		cmd  LiveCommand
		want string
	}{
		{LiveCommand{Command: LiveSetTime, Time: "13:45"}, "settime 13:45"},
		{LiveCommand{Command: LiveSetTime, Time: "00:00"}, "settime 00:00"},
		{LiveCommand{Command: LiveSetTime, Time: "23:59"}, "settime 23:59"},
		{LiveCommand{Command: LiveSetWeather, Weather: intp(0)}, "setweather 0"},
		{LiveCommand{Command: LiveSetWeather, Weather: intp(2)}, "setweather 2"},
		{LiveCommand{Command: LiveSay, Text: "  Hello racers  "}, "say Hello racers"},
	} {
		got, err := c.cmd.RCON()
		if err != nil || got.String() != c.want {
			t.Errorf("%+v.RCON() = %q, %v; want %q", c.cmd, got.String(), err, c.want)
		}
	}
}

func TestLiveCommandRefusesAnythingElse(t *testing.T) {
	for name, c := range map[string]LiveCommand{
		"unknown command":      {Command: "kick", Text: "1"},
		"empty":                {},
		"time without colon":   {Command: LiveSetTime, Time: "1345"},
		"time one digit":       {Command: LiveSetTime, Time: "9:45"},
		"time 24h":             {Command: LiveSetTime, Time: "24:00"},
		"time minute 60":       {Command: LiveSetTime, Time: "12:60"},
		"time letters":         {Command: LiveSetTime, Time: "ab:cd"},
		"time with seconds":    {Command: LiveSetTime, Time: "12:00:00"},
		"time sign":            {Command: LiveSetTime, Time: "+1:00"},
		"time with text":       {Command: LiveSetTime, Time: "13:45", Text: "x"},
		"time with weather":    {Command: LiveSetTime, Time: "13:45", Weather: intp(1)},
		"weather missing":      {Command: LiveSetWeather},
		"weather negative":     {Command: LiveSetWeather, Weather: intp(-1)},
		"weather too high":     {Command: LiveSetWeather, Weather: intp(100)},
		"weather with time":    {Command: LiveSetWeather, Weather: intp(1), Time: "13:45"},
		"weather with text":    {Command: LiveSetWeather, Weather: intp(1), Text: "x"},
		"say empty":            {Command: LiveSay, Text: "   "},
		"say newline":          {Command: LiveSay, Text: "hi\nsettime 00:00"},
		"say chained":          {Command: LiveSay, Text: "hi; ban 1"},
		"say slash":            {Command: LiveSay, Text: "/kick 1"},
		"say too long":         {Command: LiveSay, Text: strings.Repeat("a", 201)},
		"say with time":        {Command: LiveSay, Text: "hi", Time: "13:45"},
		"say with weather":     {Command: LiveSay, Text: "hi", Weather: intp(1)},
		"command with a space": {Command: "say ", Text: "hi"},
	} {
		if got, err := c.RCON(); err == nil {
			t.Errorf("%s: RCON() = %q, want an error", name, got.String())
		}
	}
}

func TestLiveCommandDescribe(t *testing.T) {
	for _, c := range []struct {
		cmd  LiveCommand
		want string
	}{
		{LiveCommand{Command: LiveSetTime, Time: "13:45"}, "settime 13:45"},
		{LiveCommand{Command: LiveSetWeather, Weather: intp(3)}, "setweather 3"},
		{LiveCommand{Command: LiveSetWeather}, "setweather"},
		{LiveCommand{Command: LiveSay, Text: "Hi all"}, "say Hi all"},
		{LiveCommand{Command: "other"}, "other"},
	} {
		if got := c.cmd.Describe(); got != c.want {
			t.Errorf("Describe() = %q, want %q", got, c.want)
		}
	}
}

func TestLiveCommandAndReplyRoundTripStrictly(t *testing.T) {
	f := Frame{Type: TypeCommand, ID: "1", Action: ActionLive, Live: &LiveCommand{Command: LiveSetWeather, Weather: intp(0)}}
	var wire bytes.Buffer
	if err := NewCodec(nil, &wire).Write(f); err != nil {
		t.Fatal(err)
	}
	got, err := NewCodec(&wire, nil).Read()
	if err != nil || !reflect.DeepEqual(got.Live, f.Live) {
		t.Fatalf("read = %+v, %v", got.Live, err)
	}
	for name, raw := range map[string]string{
		"unknown field": `{"type":"command","id":"1","action":"live","live":{"command":"say","text":"x","raw":"ban 1"}}`,
		"not an object": `{"type":"command","id":"1","action":"live","live":"say x"}`,
		"long reply":    `{"type":"result","id":"1","reply":"` + strings.Repeat("r", MaxLiveReplyBytes+1) + `"}`,
	} {
		if _, err := NewCodec(strings.NewReader(raw+"\n"), nil).Read(); err == nil {
			t.Errorf("%s: frame accepted", name)
		}
	}
}

func TestLiveControlsCarryBoundedWeathers(t *testing.T) {
	l := LiveControls{Available: true, Actions: []string{LiveSetWeather, LiveSay}, Commands: []string{LiveSetWeather}, Weathers: []LiveWeather{{0, "3_clear"}, {1, "7_heavy_clouds"}}}
	if err := l.Validate(); err != nil {
		t.Fatal(err)
	}
	if w, ok := l.Weather(1); !ok || w.Name != "7_heavy_clouds" {
		t.Fatalf("Weather(1) = %+v, %t", w, ok)
	}
	if _, ok := l.Weather(5); ok {
		t.Fatal("Weather(5) found")
	}
	if !l.Offers(LiveSetWeather) || l.Offers(LiveSay) || (LiveControls{Commands: []string{LiveSay}}).Offers(LiveSay) ||
		(LiveControls{Available: true, Actions: []string{LiveSay}}).Offers(LiveSay) {
		t.Fatal("Offers is wrong")
	}
	many := make([]LiveWeather, MaxLiveWeathers+1)
	for name, bad := range map[string]LiveControls{
		"too many":  {Weathers: many},
		"commands":  {Commands: make([]string, MaxLiveActions+1)},
		"long cmd":  {Commands: []string{strings.Repeat("c", MaxLiveActionBytes+1)}},
		"long name": {Weathers: []LiveWeather{{0, strings.Repeat("n", MaxLiveWeatherNameBytes+1)}}},
		"bad id":    {Weathers: []LiveWeather{{MaxLiveWeatherID + 1, "x"}}},
		"negative":  {Weathers: []LiveWeather{{-1, "x"}}},
	} {
		if bad.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
		b := bad.Bounded()
		if err := b.Validate(); err != nil {
			t.Errorf("%s: Bounded still invalid: %v", name, err)
		}
	}
	b := LiveControls{Weathers: []LiveWeather{{0, strings.Repeat("n", MaxLiveWeatherNameBytes+1)}, {200, "x"}}}.Bounded()
	if len(b.Weathers) != 1 || len(b.Weathers[0].Name) != MaxLiveWeatherNameBytes {
		t.Fatalf("Bounded = %+v", b.Weathers)
	}
	if got := (LiveControls{Weathers: many}).Bounded(); len(got.Weathers) != MaxLiveWeathers {
		t.Fatalf("Bounded kept %d weathers", len(got.Weathers))
	}
}

// liveHook records the live commands the client ran.
type liveHook struct {
	mu    sync.Mutex
	calls []LiveCommand
	reply string
	err   error
}

func (h *liveHook) run(_ context.Context, c LiveCommand) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, c)
	return h.reply, h.err
}

func runLive(t *testing.T, hook func(context.Context, LiveCommand) (string, error), cmd Frame) (Frame, string) {
	t.Helper()
	cmd.Type, cmd.ID, cmd.Action = TypeCommand, "1", ActionLive
	url, _, results := configServer(t, []Frame{cmd})
	var logs syncBuffer
	c := configClient(url, nil)
	c.Live = hook
	c.Log = slog.New(slog.NewJSONHandler(&logs, nil))
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	go func() { _ = c.Run(ctx) }()
	select {
	case f := <-results:
		return f, logs.String()
	case <-time.After(5 * time.Second):
		t.Fatal("no result arrived")
		return Frame{}, ""
	}
}

func TestLiveCommandsReachTheHookWithTheReply(t *testing.T) {
	h := &liveHook{reply: "Time has been set."}
	res, logs := runLive(t, h.run, Frame{Live: &LiveCommand{Command: LiveSetTime, Time: "13:45"}})
	if !res.OK || res.Outcome != OutcomeConfirmed || res.Reply != "Time has been set." {
		t.Fatalf("result = %+v", res)
	}
	if len(h.calls) != 1 || h.calls[0].Time != "13:45" {
		t.Fatalf("calls = %+v", h.calls)
	}
	if !strings.Contains(logs, `"command":"settime"`) {
		t.Fatalf("log lacks the command: %s", logs)
	}
}

func TestLiveSayTextIsNeverLogged(t *testing.T) {
	h := &liveHook{reply: "ok"}
	_, logs := runLive(t, h.run, Frame{Live: &LiveCommand{Command: LiveSay, Text: "secret-plan-for-turn-one"}})
	if strings.Contains(logs, "secret-plan") {
		t.Fatalf("log has the broadcast text: %s", logs)
	}
}

func TestLiveCommandsRefusedByTheClient(t *testing.T) {
	for _, c := range []struct {
		name string
		hook bool
		err  error
		live *LiveCommand
		want string
	}{
		{"no hook", false, nil, &LiveCommand{Command: LiveSay, Text: "hi"}, "live controls are unavailable on this host"},
		{"no command", true, nil, nil, "live command has no command"},
		{"invalid", true, nil, &LiveCommand{Command: LiveSetTime, Time: "25:00"}, "the time must be HH:MM"},
		{"hook fails", true, errors.New("the server is not running"), &LiveCommand{Command: LiveSay, Text: "hi"}, "the server is not running"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := &liveHook{err: c.err}
			var hook func(context.Context, LiveCommand) (string, error)
			if c.hook {
				hook = h.run
			}
			res, _ := runLive(t, hook, Frame{Live: c.live})
			if res.OK || !strings.Contains(res.Error, c.want) {
				t.Fatalf("result = %+v, want error %q", res, c.want)
			}
			if c.err == nil && len(h.calls) != 0 {
				t.Fatalf("an invalid command reached the hook: %+v", h.calls)
			}
		})
	}
}

func TestLiveVerdictConfirmsOnlyTheServersSuccessText(t *testing.T) {
	for _, c := range []struct{ command, reply, want string }{
		{LiveSetTime, "Time has been set.", LiveConfirmed},
		{LiveSetTime, " Time has been set.\n", LiveConfirmed},
		{LiveSetWeather, "Weather configuration has been set.", LiveConfirmed},
		{LiveSetTime, "Weather configuration has been set.", LiveAnswered},
		{LiveSetTime, "Invalid time format. Usage: /settime 15:31", LiveRejected},
		{LiveSetWeather, "There is no weather configuration with this id.", LiveRejected},
		{LiveSay, "Unknown command", LiveRejected},
		{LiveSay, "", LiveAnswered},
		{LiveSetTime, "", LiveAnswered},
		{LiveSetWeather, "Something new", LiveAnswered},
	} {
		if got := LiveVerdict(c.command, c.reply); got != c.want {
			t.Errorf("LiveVerdict(%q, %q) = %q, want %q", c.command, c.reply, got, c.want)
		}
	}
}

func TestLiveRepliesSetTheResult(t *testing.T) {
	for _, c := range []struct {
		reply, outcome, err string
		ok                  bool
	}{
		{"There is no weather configuration with this id.", OutcomeRejected, "There is no weather configuration with this id.", false},
		{"Something else", OutcomeSent, "", true},
	} {
		h := &liveHook{reply: c.reply}
		res, _ := runLive(t, h.run, Frame{Live: &LiveCommand{Command: LiveSetWeather, Weather: intp(1)}})
		if res.OK != c.ok || res.Outcome != c.outcome || res.Error != c.err || res.Reply != c.reply {
			t.Errorf("reply %q: result = %+v", c.reply, res)
		}
	}
}
