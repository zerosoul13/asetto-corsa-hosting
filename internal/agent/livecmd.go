package agent

import (
	"errors"
	"fmt"
	"slices"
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
	LiveKick       = "kick"
)

// LiveCommands are the live commands hostd runs from the agent channel, as a
// hostd that runs them lists them in LiveControls.Commands. A hostd built
// before kick lists only the first three. There is no ban: AssettoServer
// 0.0.54's ban is permanent and has no unban, so hostd refuses one.
var LiveCommands = []string{LiveSetTime, LiveSetWeather, LiveSay, LiveKick}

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

// liveSuccess is the success reply to each command: AssettoServer 0.0.54's
// own text (AdminModule.cs) for settime and setweather, and hostd's for kick,
// whose server reply carries the player's Steam ID and never leaves the host
// (see KickReply). say replies nothing: it is never confirmed.
var liveSuccess = map[string]string{
	LiveSetTime:    "Time has been set.",
	LiveSetWeather: "Weather configuration has been set.",
	LiveKick:       "Player kicked.",
}

// kickSuccessPrefix starts AssettoServer 0.0.54's reply to a kick it carried
// out: "Steam profile of <name>: https://steamcommunity.com/...".
const kickSuccessPrefix = "Steam profile of "

// kickRefusals start AssettoServer 0.0.54's replies to a kick it did not
// carry out: an administrator, the console itself, or an empty slot.
var kickRefusals = []string{"You cannot ", "This player is not connected."}

// KickReply is what hostd passes on of the server's reply to a kick.
// The success reply names the player's Steam profile, which must not reach
// appd: it becomes hostd's own success text. A known refusal is passed on as
// it is; any other text is dropped, because it may quote the Steam ID too.
func KickReply(reply string) string {
	reply = strings.TrimSpace(reply)
	switch {
	case strings.HasPrefix(reply, kickSuccessPrefix):
		return liveSuccess[LiveKick]
	case slices.ContainsFunc(kickRefusals, func(p string) bool { return strings.HasPrefix(reply, p) }):
		line, _, _ := strings.Cut(reply, "\n")
		return strings.TrimSpace(line)
	}
	return ""
}

// liveErrorPrefixes start AssettoServer 0.0.54's usage and error replies,
// such as "Invalid time format. Usage: /settime 15:31" and "There is no
// weather configuration with this id.", and the command framework's own.
var liveErrorPrefixes = []string{"Invalid ", "There is no ", "Unknown command", "Usage:", "Error", "Failed", "Could not", "You cannot ", "This player is not connected."}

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
// that hostd would pass to RCON as it is. Exactly the fields its Command uses
// are set: Time for settime, Weather for setweather, Text for say, Slot and
// Name for kick.
type LiveCommand struct {
	Command string `json:"command"`
	Time    string `json:"time,omitempty"`    // settime: HH:MM, 24-hour
	Weather *int   `json:"weather,omitempty"` // setweather: the n of a [WEATHER_n] section
	Text    string `json:"text,omitempty"`    // say: up to rcon.MaxSayLen characters
	// Slot is the car slot (session id) of the player to kick, and
	// Name the name the person confirmed, as the roster showed it. hostd
	// refuses when the slot no longer holds a player of that name.
	Slot *int   `json:"slot,omitempty"`
	Name string `json:"name,omitempty"`
}

// ErrLiveCommand is wrapped by every reason a live command is refused before
// it is sent.
var ErrLiveCommand = errors.New("invalid live command")

// RCON checks c and builds the allowlisted RCON command it stands for. appd
// calls it before sending and hostd again before running, so neither trusts
// the other. Whether a weather id is configured is checked by the caller,
// against the server's [WEATHER_n] sections.
func (c LiveCommand) RCON() (rcon.Command, error) {
	if !slices.Contains(LiveCommands, c.Command) {
		return rcon.Command{}, fmt.Errorf("%w: unknown command", ErrLiveCommand) // ban among them: 0.0.54 has no unban
	}
	if c.Command != LiveKick && (c.Slot != nil || c.Name != "") {
		return rcon.Command{}, fmt.Errorf("%w: %s takes no player", ErrLiveCommand, c.Command)
	}
	switch c.Command {
	case LiveKick:
		return c.kickCommand()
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

// kickCommand checks a kick and builds it: the slot alone, never the name,
// which AssettoServer would match loosely against every player.
func (c LiveCommand) kickCommand() (rcon.Command, error) {
	if c.Weather != nil || c.Time != "" || c.Text != "" || c.Slot == nil {
		return rcon.Command{}, fmt.Errorf("%w: %s takes only a player", ErrLiveCommand, c.Command)
	}
	if c.Name == "" || c.Name != CleanPlayerText(c.Name, MaxPlayerNameRunes) {
		return rcon.Command{}, fmt.Errorf("%w: %s needs the player's name as listed", ErrLiveCommand, c.Command)
	}
	if *c.Slot < 0 || *c.Slot > MaxPlayerSlot {
		return rcon.Command{}, fmt.Errorf("%w: slot %d is out of range", ErrLiveCommand, *c.Slot)
	}
	return rcon.Kick(*c.Slot)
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
	case LiveKick:
		if c.Slot != nil {
			return c.Command + " " + strconv.Itoa(*c.Slot) + " " + c.Name
		}
	}
	return c.Command
}
