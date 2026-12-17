// Package agent is the protocol of the agent channel: the one authenticated
// connection a hostd opens to appd. Status and heartbeats flow up, commands
// flow down. The package also holds the hostd side that keeps the connection.
//
// Transport: hostd sends an HTTP/1.1 request with "Upgrade: asetto-agent/1"
// and its credential as a Bearer token; appd answers 101 and both sides then
// exchange newline-delimited JSON frames on that one connection. The VM's
// identity comes from the credential, never from a frame.
package agent

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

const (
	// Protocol is the Upgrade token that names this protocol and its version.
	Protocol = "asetto-agent/1"
	// Path is where appd serves the channel.
	Path = "/agent/v1/connect"
	// MaxFrameBytes bounds one frame so a peer cannot exhaust memory.
	MaxFrameBytes = 64 << 10
	// MaxIDLen bounds a command id.
	MaxIDLen = 64
	// MaxApplyCars bounds cars in an apply command.
	MaxApplyCars = 64
	// MaxMatchStringBytes bounds each string in an apply match.
	MaxMatchStringBytes = 256
)

// Frame types. Up (hostd to appd): heartbeat, status, result. Down: command, ack.
const (
	TypeHeartbeat = "heartbeat"
	TypeStatus    = "status"
	TypeResult    = "result"
	TypeCommand   = "command"
	TypeAck       = "ack"
	// TypeInventory is an up frame: one part of the installed cars and tracks.
	TypeInventory = "inventory"
	// TypeJoin is an up frame: what a player needs to join the running server.
	TypeJoin = "join"
	// TypeConfig is an up frame: the server's current match config.
	TypeConfig = "config"
	// TypeWelcome is a down frame appd sends once, right after the upgrade:
	// PublicURL, where people open the portal. An older appd sends none, and
	// an older hostd ignores it like any frame that is not a command.
	TypeWelcome = "welcome"
)

// Command actions.
const (
	ActionStart = "start"
	ActionStop  = "stop"
	ActionApply = "apply"
	// ActionCopyAI copies one layout's AI lines from the game install into
	// the server's content folder; Track and Layout name it.
	ActionCopyAI = "copy_ai"
	// ActionRaceNow restarts the running server straight into its race, or
	// into the race again when it already runs the race alone.
	ActionRaceNow = "race_now"
	// ActionPractice restarts the running server at its first session, with
	// the practice and qualifying that race_now set aside put back.
	ActionPractice = "practice"
)

// The sessions a status frame can name in Session.
const (
	SessionPractice = "practice"
	SessionQualify  = "qualify"
	SessionRace     = "race"
)

// Frame is the one message shape; Type decides which fields matter.
type Frame struct {
	Type     string           `json:"type"`
	ID       string           `json:"id,omitempty"`       // command and result: correlates the two
	Action   string           `json:"action,omitempty"`   // command
	State    string           `json:"state,omitempty"`    // status: the lifecycle state name
	OK       bool             `json:"ok,omitempty"`       // result: the supervisor accepted the command
	Outcome  string           `json:"outcome,omitempty"`  // result: Applied, NoOp or Rejected
	Error    string           `json:"error,omitempty"`    // result: why it was not accepted
	Match    *servercfg.Match `json:"match,omitempty"`    // command: apply payload
	Problems []string         `json:"problems,omitempty"` // result: match validation problems

	Batch  string           `json:"batch,omitempty"`  // inventory: one scan's id; parts of one batch share it
	Part   int              `json:"part,omitempty"`   // inventory: this part's index, from 0
	Parts  int              `json:"parts,omitempty"`  // inventory: how many parts the batch has
	Cars   []InventoryCar   `json:"cars,omitempty"`   // inventory: a slice of the cars
	Tracks []InventoryTrack `json:"tracks,omitempty"` // inventory: a slice of the tracks

	Join *Join `json:"join,omitempty"` // join: how to join the running server

	// Players and MaxPlayers ride on a status frame while the server is
	// Running and its player count is known; both are absent otherwise.
	Players    *int `json:"players,omitempty"`     // status: connected players
	MaxPlayers *int `json:"max_players,omitempty"` // status: player slots
	// Session rides on a status frame while the server is Running and its
	// current session is known: SessionPractice, SessionQualify or
	// SessionRace. Absent otherwise, and from a hostd that does not read it.
	Session string `json:"session,omitempty"`
	// Roster rides on a status frame while the server is Running and its
	// connected players are known, even when nobody is. Absent otherwise, and
	// from a hostd that does not read them.
	Roster *Roster `json:"roster,omitempty"`

	Config      *Config `json:"config,omitempty"`       // config: the server's current match config
	BaseVersion string  `json:"base_version,omitempty"` // command apply: the config version the sender read
	// AllowRestart on an apply command says whether it may restart a running
	// server. appd always sends it. Absent (a local or older sender) means
	// allowed, as before: that sender asked the person first.
	AllowRestart *bool `json:"allow_restart,omitempty"`

	Track  string `json:"track,omitempty"`  // command copy_ai: the track id
	Layout string `json:"layout,omitempty"` // command copy_ai: the layout id, "" for a single-layout track

	// PublicURL on a welcome frame is appd's -public-url: the address its
	// portal accepts sign-ins on, which may differ from the URL hostd dials.
	// Absent when appd has none, and from an older appd.
	PublicURL string `json:"public_url,omitempty"`

	// Live on a live command is the admin command to run, with its typed
	// arguments; hostd checks it again before it reaches RCON.
	Live *LiveCommand `json:"live,omitempty"`
	// Reply on the result of a live command is AssettoServer's answer, such
	// as "Time has been set.", at most MaxLiveReplyBytes.
	Reply string `json:"reply,omitempty"`
}

// LogValue logs a frame's envelope only: a join frame carries the server
// password, and a structured handler would otherwise encode all of it.
func (f Frame) LogValue() slog.Value {
	return slog.GroupValue(slog.String("type", ClipString(f.Type)), slog.String("id", ClipString(f.ID)), slog.String("state", ClipString(f.State)))
}

// UnmarshalJSON decodes apply matches strictly so a misspelled field or an
// oversized value cannot reach the config applier.
func (f *Frame) UnmarshalJSON(data []byte) error {
	var wire struct {
		Type     string          `json:"type"`
		ID       string          `json:"id"`
		Action   string          `json:"action"`
		State    string          `json:"state"`
		OK       bool            `json:"ok"`
		Outcome  string          `json:"outcome"`
		Error    string          `json:"error"`
		Match    json.RawMessage `json:"match"`
		Problems []string        `json:"problems"`

		Batch  string           `json:"batch"`
		Part   int              `json:"part"`
		Parts  int              `json:"parts"`
		Cars   []InventoryCar   `json:"cars"`
		Tracks []InventoryTrack `json:"tracks"`

		Join json.RawMessage `json:"join"`

		Players    *int            `json:"players"`
		MaxPlayers *int            `json:"max_players"`
		Session    string          `json:"session"`
		Roster     json.RawMessage `json:"roster"`

		Config       json.RawMessage `json:"config"`
		BaseVersion  string          `json:"base_version"`
		AllowRestart *bool           `json:"allow_restart"`

		Track  string `json:"track"`
		Layout string `json:"layout"`

		PublicURL string `json:"public_url"`

		Live  json.RawMessage `json:"live"`
		Reply string          `json:"reply"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	*f = Frame{
		Type: wire.Type, ID: wire.ID, Action: wire.Action, State: wire.State,
		OK: wire.OK, Outcome: wire.Outcome, Error: wire.Error, Problems: wire.Problems,
		Batch: wire.Batch, Part: wire.Part, Parts: wire.Parts, Cars: wire.Cars, Tracks: wire.Tracks,
		Players: wire.Players, MaxPlayers: wire.MaxPlayers, Session: wire.Session, BaseVersion: wire.BaseVersion, AllowRestart: wire.AllowRestart,
		Track: wire.Track, Layout: wire.Layout, PublicURL: wire.PublicURL, Reply: wire.Reply,
	}
	if len(f.Reply) > MaxLiveReplyBytes {
		return errLiveReply
	}
	if err := decodeStrict(wire.Live, "live command", &f.Live); err != nil {
		return err
	}
	// Like a config frame, a status frame is a report: a newer hostd may add
	// fields to a player, while types and bounds are still enforced.
	if err := decodeNested(wire.Roster, "player list", &f.Roster, false); err != nil {
		return err
	}
	if f.Roster != nil {
		if err := f.Roster.Validate(); err != nil {
			return err
		}
	}

	if len(f.BaseVersion) > MaxVersionBytes {
		return errConfigVersion
	}
	if err := decodeStrict(wire.Join, "join", &f.Join); err != nil {
		return err
	}
	// A config frame is a report, not a command: a newer hostd may add fields,
	// so unknown ones are ignored, while types and bounds are still enforced.
	if err := decodeNested(wire.Config, "config", &f.Config, false); err != nil {
		return err
	}
	if f.Config != nil {
		if err := f.Config.Validate(); err != nil {
			return err
		}
	}
	return f.decodeTail(wire.Match)
}

// decodeTail checks the copy_ai target and decodes the apply match.
func (f *Frame) decodeTail(match json.RawMessage) error {
	if tooLong(f.Track, f.Layout) {
		return errAIBound
	}
	return f.decodeMatch(match)
}

// decodeStrict decodes a nested JSON object into *dst, refusing unknown
// fields. An absent or null value leaves *dst nil.
func decodeStrict[T any](raw json.RawMessage, what string, dst **T) error {
	return decodeNested(raw, what, dst, true)
}

// decodeNested is decodeStrict, refusing unknown fields only when strict.
func decodeNested[T any](raw json.RawMessage, what string, dst **T, strict bool) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	if trimmed[0] != '{' {
		return fmt.Errorf("agent: %s must be a JSON object", what)
	}
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	if strict {
		decoder.DisallowUnknownFields()
	}
	var v T
	if err := decoder.Decode(&v); err != nil {
		var typeErr *json.UnmarshalTypeError
		if errors.As(err, &typeErr) {
			// Its text quotes the offending value, which may be a secret.
			return fmt.Errorf("agent: invalid %s: field %q has the wrong type", what, ClipString(typeErr.Field))
		}
		return fmt.Errorf("agent: invalid %s: %w", what, err)
	}
	*dst = &v
	return nil
}

func (f *Frame) decodeMatch(raw json.RawMessage) error {
	var match *servercfg.Match
	if err := decodeStrict(raw, "apply match", &match); err != nil || match == nil {
		return err
	}
	if err := ValidateMatch(*match); err != nil {
		return err
	}
	f.Match = match
	return nil
}

// ValidateMatch enforces the size bounds an apply match must meet to cross the
// channel; hostd refuses a frame that breaks them.
func ValidateMatch(match servercfg.Match) error {
	if len(match.Cars) > MaxApplyCars {
		return fmt.Errorf("agent: apply match has more than %d cars", MaxApplyCars)
	}
	stringsToCheck := []string{match.Name, match.Track, match.TrackLayout, match.Mode}
	stringsToCheck = append(stringsToCheck, match.Cars...)
	if match.Practice != nil {
		stringsToCheck = append(stringsToCheck, match.Practice.Name)
	}
	if match.Qualify != nil {
		stringsToCheck = append(stringsToCheck, match.Qualify.Name)
	}
	if match.Race != nil {
		stringsToCheck = append(stringsToCheck, match.Race.Name)
	}
	for _, value := range stringsToCheck {
		if len(value) > MaxMatchStringBytes {
			return fmt.Errorf("agent: apply match string exceeds %d bytes", MaxMatchStringBytes)
		}
	}
	return nil
}

const errLiveReply = configError("agent: live reply too long")

// ErrBadFrame means a line was not a usable frame: bad JSON or no type. The
// stream is still in sync, so a reader may skip it and read on.
var ErrBadFrame = errors.New("agent: bad frame")

// ErrFrameTooLarge means a peer sent a frame over MaxFrameBytes.
var ErrFrameTooLarge = errors.New("agent: frame too large")

// Codec reads and writes frames. Write is safe for concurrent use; Read is for
// one goroutine.
type Codec struct {
	scan *bufio.Scanner
	mu   sync.Mutex
	w    io.Writer
}

// NewCodec returns a Codec over r and w. Either may be nil if unused.
func NewCodec(r io.Reader, w io.Writer) *Codec {
	c := &Codec{w: w}
	if r != nil {
		c.scan = bufio.NewScanner(r)
		c.scan.Buffer(make([]byte, 0, 4096), MaxFrameBytes)
	}
	return c
}

// Read returns the next frame, or the error that ended the stream.
func (c *Codec) Read() (Frame, error) {
	if !c.scan.Scan() {
		if err := c.scan.Err(); err != nil {
			if errors.Is(err, bufio.ErrTooLong) {
				return Frame{}, ErrFrameTooLarge
			}
			return Frame{}, err
		}
		return Frame{}, io.EOF
	}
	var f Frame
	if err := json.Unmarshal(c.scan.Bytes(), &f); err != nil {
		return Frame{}, fmt.Errorf("%w: %w", ErrBadFrame, err)
	}
	if f.Type == "" {
		return Frame{}, fmt.Errorf("%w: no type", ErrBadFrame)
	}
	return f, nil
}

// Write sends one frame in a single Write call.
func (c *Codec) Write(f Frame) error {
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if len(b) > MaxFrameBytes {
		return ErrFrameTooLarge
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	_, err = c.w.Write(b)
	return err
}
