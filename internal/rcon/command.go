package rcon

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// MaxSayLen is the longest allowed say text in runes.
	MaxSayLen = 200

	maxSetTimeHour   = 23
	maxSetTimeMinute = 59
	maxSetWeatherID  = 99
	maxSessionID     = 255
)

// ErrInvalidArgument is wrapped by command validation errors.
var ErrInvalidArgument = errors.New("rcon: invalid argument")

// Actions lists the only commands this package can build.
var Actions = []string{"settime", "setweather", "say", "kick", "ban", "whois"}

// Command is an allowlisted RCON command.
type Command struct {
	name string
	args []string
}

// String renders the command without a leading slash.
func (c Command) String() string {
	if len(c.args) == 0 {
		return c.name
	}
	return c.name + " " + strings.Join(c.args, " ")
}

// Name is the command action.
func (c Command) Name() string {
	return c.name
}

// SetTime builds "settime HH:MM".
func SetTime(hour, minute int) (Command, error) {
	if hour < 0 || hour > maxSetTimeHour {
		return Command{}, fmt.Errorf("%w: hour %d is out of range", ErrInvalidArgument, hour)
	}
	if minute < 0 || minute > maxSetTimeMinute {
		return Command{}, fmt.Errorf("%w: minute %d is out of range", ErrInvalidArgument, minute)
	}
	return Command{
		name: "settime",
		args: []string{fmt.Sprintf("%02d:%02d", hour, minute)},
	}, nil
}

// SetWeather builds "setweather <id>".
func SetWeather(id int) (Command, error) {
	if id < 0 || id > maxSetWeatherID {
		return Command{}, fmt.Errorf("%w: weather id %d is out of range", ErrInvalidArgument, id)
	}
	return Command{name: "setweather", args: []string{strconv.Itoa(id)}}, nil
}

// Say builds "say <text>" after trimming surrounding spaces. Text with
// control, format, line-breaking or command-separator characters is refused.
func Say(text string) (Command, error) {
	for _, r := range text {
		switch {
		case r < 0x20 || r == 0x7f || unicode.IsControl(r) || unicode.In(r, unicode.Cf):
			return Command{}, fmt.Errorf("%w: text contains a control or format character", ErrInvalidArgument)
		case r != ' ' && unicode.IsSpace(r):
			return Command{}, fmt.Errorf("%w: text contains a line break or special space", ErrInvalidArgument)
		case r == ';' || r == '|':
			return Command{}, fmt.Errorf("%w: text contains a forbidden character", ErrInvalidArgument)
		}
	}
	trimmed := strings.Trim(text, " ")
	if trimmed == "" {
		return Command{}, fmt.Errorf("%w: text is empty", ErrInvalidArgument)
	}
	if strings.HasPrefix(trimmed, "/") {
		return Command{}, fmt.Errorf("%w: text must not start with '/'", ErrInvalidArgument)
	}
	if utf8.RuneCountInString(trimmed) > MaxSayLen {
		return Command{}, fmt.Errorf("%w: text exceeds %d characters", ErrInvalidArgument, MaxSayLen)
	}
	return Command{name: "say", args: []string{trimmed}}, nil
}

// Kick builds "kick <session id>".
func Kick(sessionID int) (Command, error) {
	return sessionCommand("kick", sessionID)
}

// Ban builds "ban <session id>".
func Ban(sessionID int) (Command, error) {
	return sessionCommand("ban", sessionID)
}

// Whois builds "whois <session id>".
func Whois(sessionID int) (Command, error) {
	return sessionCommand("whois", sessionID)
}

func sessionCommand(name string, sessionID int) (Command, error) {
	if sessionID < 0 || sessionID > maxSessionID {
		return Command{}, fmt.Errorf("%w: session id %d is out of range", ErrInvalidArgument, sessionID)
	}
	return Command{name: name, args: []string{strconv.Itoa(sessionID)}}, nil
}
