package agent

import (
	"errors"
	"fmt"
	"strconv"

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
