package agent

import (
	"log/slog"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

// Bounds on a config frame. hostd checks them before sending and appd enforces
// them on receipt, so neither side trusts the other.
const (
	// MaxVersionBytes bounds a config version (a hex SHA-256 is 64).
	MaxVersionBytes = 128
	// MaxConfigDetailBytes bounds the free text of the last apply outcome.
	MaxConfigDetailBytes = 512
)

// StaleProblem is the problem a result carries when an apply named a
// base_version that is no longer the version on the host.
const StaleProblem = "stale: the config changed on the host; reload and try again"

// OutcomeNoChange is the result outcome of an apply that matched the files
// already on disk: nothing was written and nothing restarted.
const OutcomeNoChange = "NoChange"

// RestartRefusedProblem is the problem a result carries when an apply was not
// allowed to restart the server but would have, because it started or began
// starting after the sender looked.
const RestartRefusedProblem = "The server started; review and confirm again."

// Config is what hostd reports of its server config: the current match, the
// version of the files it was read from, whether the two passwords are set (the
// passwords themselves never travel here) and how the last apply ended.
type Config struct {
	Match            servercfg.Match `json:"match"`
	Version          string          `json:"version"`
	PasswordSet      bool            `json:"password_set"`
	AdminPasswordSet bool            `json:"admin_password_set"`
	Last             *ConfigOutcome  `json:"last,omitempty"`
	// AI says whether the server can race AI. Absent from an older hostd,
	// which appd treats as not available.
	AI *AICapability `json:"ai,omitempty"`
	// Live says whether hostd can run admin commands on the server. Absent
	// from an older hostd, and from one not asked to offer live controls.
	Live *LiveControls `json:"live_controls,omitempty"`
	// RaceSessions says hostd reads and applies the match's session mode and
	// race rules. An older hostd leaves it out and refuses an apply match that
	// carries them, so appd sends them only when this is true.
	RaceSessions bool `json:"race_sessions,omitempty"`
	// RaceControls says hostd runs the race_now and practice commands. An
	// older hostd leaves it out and answers them as unsupported, so appd offers
	// them only when this is true.
	RaceControls bool `json:"race_controls,omitempty"`
	// SessionsAside says race_now set practice or qualifying aside, which the
	// practice command puts back.
	SessionsAside bool `json:"sessions_aside,omitempty"`
}

// ConfigOutcome is how the last config change ended on the host.
type ConfigOutcome struct {
	Phase   string    `json:"phase"` // a configapply phase name, such as Restarting or Restarted
	Restore bool      `json:"restore,omitempty"`
	Detail  string    `json:"detail,omitempty"`
	At      time.Time `json:"at,omitzero"`
}

// LogValue keeps the match out of logs; it holds no secret, but there is no
// reason to log a whole server setup either.
func (c Config) LogValue() slog.Value {
	return slog.GroupValue(slog.String("version", ClipString(c.Version)), slog.Int("cars", len(c.Match.Cars)))
}

// Validate reports whether c meets every bound.
func (c Config) Validate() error {
	if len(c.Version) > MaxVersionBytes {
		return errConfigVersion
	}
	if c.AI != nil {
		if err := c.AI.Validate(); err != nil {
			return err
		}
	}
	if c.Live != nil {
		if err := c.Live.Validate(); err != nil {
			return err
		}
	}
	return ValidateMatch(c.Match)
}

type configError string

func (e configError) Error() string { return string(e) }

const errConfigVersion = configError("agent: config version too long")

// Bounded returns a copy of c with the outcome's text clipped.
func (c Config) Bounded() Config {
	if c.Last != nil {
		last := *c.Last
		last.Phase, last.Detail = ClipString(last.Phase), clipTo(last.Detail, MaxConfigDetailBytes)
		c.Last = &last
	}
	if c.AI != nil {
		ai := c.AI.Bounded()
		c.AI = &ai
	}
	if c.Live != nil {
		live := c.Live.Bounded()
		c.Live = &live
	}
	return c
}
