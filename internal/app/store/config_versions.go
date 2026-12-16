package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

const (
	// ConfigVersionLimit is how many unnamed versions a server keeps; the oldest
	// are pruned past it. Presets are never pruned.
	ConfigVersionLimit = 50
	// PresetNameLimit bounds a preset name, in characters.
	PresetNameLimit = 64
	// PresetLimit is how many presets a server may have.
	PresetLimit = 20
)

// ErrLimit means a bound on how many rows of a kind may exist is reached.
var ErrLimit = errors.New("store: limit reached")

// The outcomes a config version can record.
const (
	ConfigPending       = "pending" // sent; the host has not reported how it ended
	ConfigApplied       = "applied"
	ConfigRestartFailed = "restart_failed"
	ConfigRejected      = "rejected"
	ConfigNoChange      = "no_change"
)

// ConfigVersion is one applied match config of one server. The match holds no
// secrets, and neither does this record.
type ConfigVersion struct {
	ID        int64
	AgentID   string
	TenantID  int64
	Match     servercfg.Match
	CreatedBy int64 // 0 when the user is gone
	// CreatedByName is a display hint for the list, empty when the user is gone.
	CreatedByName string
	CreatedAt     time.Time
	OldVersion    string
	NewVersion    string // empty until the host reported the new version
	Outcome       string
	Preset        string // empty when the version is not a preset
}

// storedMatch is what a version keeps of a match: an explicit allowlist of
// fields, so a secret added to servercfg.Match later is not stored by accident.
// A test fails when Match gains a field this does not map.
type storedMatch struct {
	Name        string       `json:"name"`
	Track       string       `json:"track"`
	TrackLayout string       `json:"trackLayout"`
	Cars        []string     `json:"cars"`
	MaxClients  int          `json:"maxClients"`
	Practice    *storedTimed `json:"practice"`
	Qualify     *storedTimed `json:"qualify"`
	Race        *storedRace  `json:"race"`
	AI          *storedAI    `json:"ai,omitempty"`
	Mode        string       `json:"mode,omitempty"`
	Rules       *storedRules `json:"raceRules,omitempty"`
}

// storedRules is servercfg.RaceRules; a version saved before them has none.
// The conversions fail to compile when RaceRules gains a field.
type storedRules struct {
	RaceOpen            int  `json:"raceOpen"`
	OverTimeSeconds     int  `json:"overTimeSeconds"`
	ResultScreenSeconds int  `json:"resultScreenSeconds"`
	ReversedGrid        int  `json:"reversedGrid"`
	ExtraLap            bool `json:"extraLap"`
	QualifyWaitPercent  int  `json:"qualifyWaitPercent"`
	StartRule           int  `json:"startRule"`
	PitWindowStart      int  `json:"pitWindowStart"`
	PitWindowEnd        int  `json:"pitWindowEnd"`
}

type storedAI struct {
	Slots      int    `json:"slots"`
	Difficulty string `json:"difficulty"`
	Overtaking bool   `json:"overtaking"`
}

type storedTimed struct {
	Name    string `json:"name"`
	Minutes int    `json:"minutes"`
	Open    bool   `json:"open"`
}

type storedRace struct {
	Name        string `json:"name"`
	Laps        int    `json:"laps"`
	Minutes     int    `json:"minutes"`
	WaitSeconds int    `json:"waitSeconds"`
	Open        bool   `json:"open"`
}

func toStoredRules(r *servercfg.RaceRules) *storedRules {
	if r == nil {
		return nil
	}
	out := storedRules(*r)
	return &out
}

func (r *storedRules) rules() *servercfg.RaceRules {
	if r == nil {
		return nil
	}
	out := servercfg.RaceRules(*r)
	return &out
}

func toStored(m servercfg.Match) storedMatch {
	out := storedMatch{Name: m.Name, Track: m.Track, TrackLayout: m.TrackLayout, Cars: m.Cars, MaxClients: m.MaxClients, Mode: m.Mode, Rules: toStoredRules(m.Rules)}
	if p := m.Practice; p != nil {
		out.Practice = &storedTimed{Name: p.Name, Minutes: p.Minutes, Open: p.Open}
	}
	if q := m.Qualify; q != nil {
		out.Qualify = &storedTimed{Name: q.Name, Minutes: q.Minutes, Open: q.Open}
	}
	if r := m.Race; r != nil {
		out.Race = &storedRace{Name: r.Name, Laps: r.Laps, Minutes: r.Minutes, WaitSeconds: r.WaitSeconds, Open: r.Open}
	}
	if a := m.AI; a != nil {
		out.AI = &storedAI{Slots: a.Slots, Difficulty: a.Difficulty, Overtaking: a.Overtaking}
	}
	return out
}

func (m storedMatch) match() servercfg.Match {
	out := servercfg.Match{Name: m.Name, Track: m.Track, TrackLayout: m.TrackLayout, Cars: m.Cars, MaxClients: m.MaxClients, Mode: m.Mode, Rules: m.Rules.rules()}
	if p := m.Practice; p != nil {
		out.Practice = &servercfg.TimedSession{Name: p.Name, Minutes: p.Minutes, Open: p.Open}
	}
	if q := m.Qualify; q != nil {
		out.Qualify = &servercfg.TimedSession{Name: q.Name, Minutes: q.Minutes, Open: q.Open}
	}
	if r := m.Race; r != nil {
		out.Race = &servercfg.RaceSession{Name: r.Name, Laps: r.Laps, Minutes: r.Minutes, WaitSeconds: r.WaitSeconds, Open: r.Open}
	}
	if a := m.AI; a != nil {
		out.AI = &servercfg.AISetup{Slots: a.Slots, Difficulty: a.Difficulty, Overtaking: a.Overtaking}
	}
	return out
}

// NormalizePresetName trims a preset name and drops control and format
// characters, so a name cannot carry a line break or hide text direction. It is
// ErrInvalid when nothing, or more than PresetNameLimit characters, is left.
func NormalizePresetName(name string) (string, error) {
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(name, ""))
	name = strings.TrimSpace(name)
	if n := utf8.RuneCountInString(name); n == 0 || n > PresetNameLimit {
		return "", fmt.Errorf("%w: a preset name must contain 1 to %d characters", ErrInvalid, PresetNameLimit)
	}
	return name, nil
}

// RecordConfigVersion stores one applied config for a server of the tenant and
// prunes the server's unnamed versions to ConfigVersionLimit. The server must
// belong to the tenant, else it is ErrNotFound. The returned version carries
// its id.
func (s *Store) RecordConfigVersion(ctx context.Context, v ConfigVersion) (ConfigVersion, error) {
	body, err := json.Marshal(toStored(v.Match))
	if err != nil {
		return ConfigVersion{}, fmt.Errorf("encode config version: %w", err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ConfigVersion{}, fmt.Errorf("begin config version: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err = requireTenantServer(ctx, tx, v.TenantID, v.AgentID); err != nil {
		return ConfigVersion{}, err
	}
	if v.ID, err = insertConfigVersion(ctx, tx, v, string(body)); err != nil {
		return ConfigVersion{}, err
	}
	if err = pruneConfigVersions(ctx, tx, v.AgentID); err != nil {
		return ConfigVersion{}, err
	}
	if err = tx.Commit(); err != nil {
		return ConfigVersion{}, fmt.Errorf("commit config version: %w", err)
	}
	return v, nil
}

// insertConfigVersion supersedes the server's older pending versions and
// inserts v, returning its id. An older pending version whose outcome never
// came is accepted by the host as far as we know; only the newest can still be
// settled.
func insertConfigVersion(ctx context.Context, tx *sql.Tx, v ConfigVersion, body string) (int64, error) {
	var by any
	if v.CreatedBy != 0 {
		by = v.CreatedBy
	}
	if _, err := tx.ExecContext(ctx, `UPDATE config_versions SET outcome = 'applied' WHERE agent_id = ? AND outcome = 'pending'`, v.AgentID); err != nil {
		return 0, fmt.Errorf("supersede pending config version: %w", err)
	}
	var id int64
	if err := tx.QueryRowContext(ctx, `
		INSERT INTO config_versions (agent_id, tenant_id, match_json, created_by, created_at, old_version, new_version, outcome)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
		v.AgentID, v.TenantID, body, by, v.CreatedAt.Unix(), v.OldVersion, v.NewVersion, v.Outcome).Scan(&id); err != nil {
		return 0, fmt.Errorf("record config version: %w", err)
	}
	return id, nil
}

// requireTenantServer is ErrNotFound unless the server belongs to the tenant.
func requireTenantServer(ctx context.Context, tx *sql.Tx, tenantID int64, agentID string) error {
	var owned bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM agents WHERE id = ? AND tenant_id = ?)`,
		agentID, tenantID).Scan(&owned); err != nil {
		return fmt.Errorf("check config version server: %w", err)
	}
	if !owned {
		return ErrNotFound
	}
	return nil
}

// pruneConfigVersions deletes a server's oldest unnamed versions past the limit.
func pruneConfigVersions(ctx context.Context, tx *sql.Tx, agentID string) error {
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM config_versions
		WHERE agent_id = ? AND preset IS NULL AND id NOT IN (
			SELECT id FROM config_versions WHERE agent_id = ? AND preset IS NULL ORDER BY id DESC LIMIT ?)`,
		agentID, agentID, ConfigVersionLimit); err != nil {
		return fmt.Errorf("prune config versions: %w", err)
	}
	return nil
}

const configVersionColumns = `v.id, v.agent_id, v.tenant_id, v.match_json, COALESCE(v.created_by, 0),
	COALESCE(NULLIF(u.name, ''), NULLIF(u.email, ''), u.subject, ''), v.created_at, v.old_version, v.new_version,
	v.outcome, COALESCE(v.preset, '')`

func scanConfigVersion(row rowScanner) (ConfigVersion, error) {
	var v ConfigVersion
	var body string
	var at int64
	if err := row.Scan(&v.ID, &v.AgentID, &v.TenantID, &body, &v.CreatedBy, &v.CreatedByName, &at,
		&v.OldVersion, &v.NewVersion, &v.Outcome, &v.Preset); err != nil {
		return ConfigVersion{}, err
	}
	var m storedMatch
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		return ConfigVersion{}, fmt.Errorf("decode config version %d: %w", v.ID, err)
	}
	v.Match = m.match()
	v.CreatedAt = time.Unix(at, 0).UTC()
	return v, nil
}

// ListConfigVersions returns a server's versions of the tenant, newest first.
// A server of another tenant has none.
func (s *Store) ListConfigVersions(ctx context.Context, tenantID int64, agentID string) ([]ConfigVersion, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+configVersionColumns+`
		FROM config_versions v LEFT JOIN users u ON u.id = v.created_by
		WHERE v.tenant_id = ? AND v.agent_id = ? ORDER BY v.id DESC`, tenantID, agentID)
	if err != nil {
		return nil, fmt.Errorf("list config versions: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []ConfigVersion
	for rows.Next() {
		v, err := scanConfigVersion(rows)
		if err != nil {
			return nil, fmt.Errorf("scan config version: %w", err)
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// ConfigVersionByID returns one version, only when it belongs to that server of
// that tenant. Any other id is ErrNotFound, so one tenant never reaches
// another's presets.
func (s *Store) ConfigVersionByID(ctx context.Context, tenantID int64, agentID string, id int64) (ConfigVersion, error) {
	v, err := scanConfigVersion(s.db.QueryRowContext(ctx, `SELECT `+configVersionColumns+`
		FROM config_versions v LEFT JOIN users u ON u.id = v.created_by
		WHERE v.id = ? AND v.tenant_id = ? AND v.agent_id = ?`, id, tenantID, agentID))
	if errors.Is(err, sql.ErrNoRows) {
		return ConfigVersion{}, ErrNotFound
	}
	if err != nil {
		return ConfigVersion{}, fmt.Errorf("read config version: %w", err)
	}
	return v, nil
}

// SettleConfigVersion records how the host says the newest pending version of
// a server ended. version is the config version the host reports now. A success
// settles it only when that version differs from the one the apply started
// from, so a report of an older apply settles nothing; a failed restart settles
// it either way, because the host may have rolled the files back. It matches by
// version hash and uses no clock.
func (s *Store) SettleConfigVersion(ctx context.Context, agentID, version string, failed bool) error {
	const newest = `WHERE id = (SELECT MAX(id) FROM config_versions WHERE agent_id = ? AND outcome = 'pending')`
	var err error
	if failed {
		_, err = s.db.ExecContext(ctx, `UPDATE config_versions
			SET new_version = CASE WHEN ? <> old_version THEN ? ELSE '' END, outcome = 'restart_failed' `+newest,
			version, version, agentID)
	} else {
		_, err = s.db.ExecContext(ctx, `UPDATE config_versions SET new_version = ?, outcome = 'applied' `+newest+` AND old_version <> ?`,
			version, agentID, version)
	}
	if err != nil {
		return fmt.Errorf("settle config version: %w", err)
	}
	return nil
}

// SetConfigPreset names a version of a server of the tenant so it is kept and
// can be applied in one click. The name is normalized; an empty one is
// ErrInvalid, one the server already uses (ignoring case) is ErrConflict, and a
// server that already has PresetLimit presets is ErrLimit. An unknown version
// is ErrNotFound.
func (s *Store) SetConfigPreset(ctx context.Context, tenantID int64, agentID string, id int64, name string) error {
	name, err := NormalizePresetName(name)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin config preset: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err = requirePresetRoom(ctx, tx, agentID, id); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `UPDATE config_versions SET preset = ?, preset_key = ? WHERE id = ? AND tenant_id = ? AND agent_id = ?`,
		name, strings.ToLower(name), id, tenantID, agentID)
	switch {
	case err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed"):
		return ErrConflict
	case err != nil:
		return fmt.Errorf("name config preset: %w", err)
	}
	if err = affectedOne(res); err != nil {
		return err
	}
	return tx.Commit()
}

// requirePresetRoom is ErrLimit when naming version id would exceed PresetLimit.
func requirePresetRoom(ctx context.Context, tx *sql.Tx, agentID string, id int64) error {
	var presets int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM config_versions WHERE agent_id = ? AND preset IS NOT NULL AND id <> ?`,
		agentID, id).Scan(&presets); err != nil {
		return fmt.Errorf("count config presets: %w", err)
	}
	if presets >= PresetLimit {
		return ErrLimit
	}
	return nil
}

// ClearConfigPreset removes a version's preset name. The version stays in the
// history as an unnamed one, and is pruned like any other the next time a
// version is recorded.
func (s *Store) ClearConfigPreset(ctx context.Context, tenantID int64, agentID string, id int64) error {
	res, err := s.db.ExecContext(ctx, `UPDATE config_versions SET preset = NULL, preset_key = NULL
		WHERE id = ? AND tenant_id = ? AND agent_id = ? AND preset IS NOT NULL`, id, tenantID, agentID)
	if err != nil {
		return fmt.Errorf("clear config preset: %w", err)
	}
	return affectedOne(res)
}

func affectedOne(res sql.Result) error {
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("rows affected: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}
