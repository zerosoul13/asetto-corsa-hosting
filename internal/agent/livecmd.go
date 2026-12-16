package agent

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/rcon"
)

// ActionLive runs one live admin command on the running game server over
// hostd's loopback RCON: the frame's Live names it and carries its typed
// arguments. hostd answers with a result whose Reply is AssettoServer's text.
// appd sends it only to a hostd whose config reports live controls.
const ActionLive = "live"

// The live commands a portal may send. They are a subset of rcon.Actions.
const (
	LiveSetTime    = "settime"
	LiveSetWeather = "setweather"
	LiveSay        = "say"
)

// LiveCommands are the live commands hostd runs from the agent channel, as a
// hostd that runs them lists them in LiveControls.Commands.
var LiveCommands = []string{LiveSetTime, LiveSetWeather, LiveSay}

// What a live command's reply says of it.
const (
	// LiveConfirmed: the reply is AssettoServer's own success text.
	LiveConfirmed = "confirmed"
	// LiveAnswered: the server answered with text that neither confirms nor
	// refuses the command, or with nothing, as say does.
	LiveAnswered = "answered"
	// LiveRejected: the reply is AssettoServer's usage or error text.
	LiveRejected = "rejected"
)

// liveSuccess is AssettoServer 0.0.54's success reply to each command
// (AdminModule.cs). say replies nothing: it is never confirmed.
var liveSuccess = map[string]string{
	LiveSetTime:    "Time has been set.",
	LiveSetWeather: "Weather configuration has been set.",
}

// liveErrorPrefixes start AssettoServer 0.0.54's usage and error replies,
// such as "Invalid time format. Usage: /settime 15:31" and "There is no
// weather configuration with this id.", and the command framework's own.
var liveErrorPrefixes = []string{"Invalid ", "There is no ", "Unknown command", "Usage:", "Error", "Failed", "Could not"}

// LiveVerdict says what reply means for command: LiveConfirmed only for the
// server's exact success text, LiveRejected for its known error texts, and
// LiveAnswered for anything else. Only a confirmed command counts as done.
func LiveVerdict(command, reply string) string {
	reply = strings.TrimSpace(reply)
	if want, ok := liveSuccess[command]; ok && reply == want {
		return LiveConfirmed
	}
	for _, p := range liveErrorPrefixes {
		if strings.HasPrefix(reply, p) {
			return LiveRejected
		}
	}
	return LiveAnswered
}

// MaxLiveReplyBytes bounds the reply text a live command's result carries.
const MaxLiveReplyBytes = 512

// LiveCommand is a live admin command with typed arguments, never free text
// that hostd would pass to RCON as it is. Exactly the field its Command uses
// is set: Time for settime, Weather for setweather, Text for say.
type LiveCommand struct {
	Command string `json:"command"`
	Time    string `json:"time,omitempty"`    // settime: HH:MM, 24-hour
	Weather *int   `json:"weather,omitempty"` // setweather: the n of a [WEATHER_n] section
	Text    string `json:"text,omitempty"`    // say: up to rcon.MaxSayLen characters
}

// ErrLiveCommand is wrapped by every reason a live command is refused before
// it is sent.
var ErrLiveCommand = errors.New("invalid live command")

// RCON checks c and builds the allowlisted RCON command it stands for. appd
// calls it before sending and hostd again before running, so neither trusts
// the other. Whether a weather id is configured is checked by the caller,
// against the server's [WEATHER_n] sections.
func (c LiveCommand) RCON() (rcon.Command, error) {
	switch c.Command {
	case LiveSetTime:
		if c.Weather != nil || c.Text != "" {
			return rcon.Command{}, fmt.Errorf("%w: settime takes only a time", ErrLiveCommand)
		}
		h, m, err := ParseClock(c.Time)
		if err != nil {
			return rcon.Command{}, err
		}
		return rcon.SetTime(h, m)
	case LiveSetWeather:
		if c.Weather == nil || c.Time != "" || c.Text != "" {
			return rcon.Command{}, fmt.Errorf("%w: setweather takes only a weather id", ErrLiveCommand)
		}
		return rcon.SetWeather(*c.Weather)
	case LiveSay:
		if c.Weather != nil || c.Time != "" {
			return rcon.Command{}, fmt.Errorf("%w: say takes only a text", ErrLiveCommand)
		}
		return rcon.Say(c.Text)
	}
	return rcon.Command{}, fmt.Errorf("%w: unknown command", ErrLiveCommand)
}

// ParseClock reads a 24-hour time written exactly HH:MM, such as 13:45.
func ParseClock(s string) (hour, minute int, err error) {
	bad := fmt.Errorf("%w: the time must be HH:MM, from 00:00 to 23:59", ErrLiveCommand)
	if len(s) != len("15:04") || s[2] != ':' || !digits(s[:2]) || !digits(s[3:]) {
		return 0, 0, bad
	}
	hour, _ = strconv.Atoi(s[:2])
	minute, _ = strconv.Atoi(s[3:])
	if hour > 23 || minute > 59 {
		return 0, 0, bad
	}
	return hour, minute, nil
}

func digits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// Describe is the command as one line for an audit record or a log: the
// command name and its argument, such as "settime 13:45" or "say Hello".
func (c LiveCommand) Describe() string {
	switch c.Command {
	case LiveSetTime:
		return c.Command + " " + c.Time
	case LiveSetWeather:
		if c.Weather != nil {
			return c.Command + " " + strconv.Itoa(*c.Weather)
		}
	case LiveSay:
		return c.Command + " " + c.Text
	}
	return c.Command
}
