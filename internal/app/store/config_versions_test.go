package store

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

// versionFixture is a server of a team and the user who owns it.
type versionFixture struct {
	s      *Store
	tenant int64
	user   User
	agent  string
}

func newVersionFixture(t *testing.T) versionFixture {
	t.Helper()
	s := migrated(t)
	owner := newUser(t, s, "alice")
	team := newTeam(t, s, "Squad", owner)
	if err := s.CreateAgent(context.Background(), Agent{ID: "srv-1", Name: "vm", SecretHash: []byte{1}, TenantID: team, CreatedAt: teamTestTime}); err != nil {
		t.Fatal(err)
	}
	return versionFixture{s: s, tenant: team, user: owner, agent: "srv-1"}
}

func (f versionFixture) record(t *testing.T, track string, at time.Time) ConfigVersion {
	t.Helper()
	v, err := f.s.RecordConfigVersion(context.Background(), ConfigVersion{
		AgentID: f.agent, TenantID: f.tenant, CreatedBy: f.user.ID, CreatedAt: at, OldVersion: "v1", Outcome: ConfigPending,
		Match: servercfg.Match{Name: "VanCity", Track: track, Cars: []string{"bmw"}, MaxClients: 4},
	})
	if err != nil {
		t.Fatalf("RecordConfigVersion: %v", err)
	}
	return v
}

func TestConfigVersionIsRecordedWithWhoWhenAndOutcome(t *testing.T) {
	f := newVersionFixture(t)
	at := time.Date(2026, 12, 13, 9, 30, 0, 0, time.UTC)
	f.record(t, "magione", at)

	list, err := f.s.ListConfigVersions(context.Background(), f.tenant, f.agent)
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %v, %v", list, err)
	}
	got := list[0]
	if got.CreatedBy != f.user.ID || got.CreatedByName != "alice" || !got.CreatedAt.Equal(at) ||
		got.OldVersion != "v1" || got.Outcome != ConfigPending || got.Match.Track != "magione" || got.Preset != "" {
		t.Fatalf("version = %+v", got)
	}
}

func TestStoredVersionHoldsOnlyAllowlistedFields(t *testing.T) {
	f := newVersionFixture(t)
	f.record(t, "magione", teamTestTime)
	var body string
	if err := f.s.db.QueryRowContext(context.Background(), `SELECT match_json FROM config_versions`).Scan(&body); err != nil {
		t.Fatal(err)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &keys); err != nil {
		t.Fatal(err)
	}
	for k := range keys {
		if strings.Contains(strings.ToLower(k), "pass") {
			t.Fatalf("stored match has a %q field", k)
		}
	}
}

// fillAll sets every field of v, recursively, to a non-zero value.
func fillAll(v reflect.Value) {
	switch v.Kind() {
	case reflect.String:
		v.SetString("x")
	case reflect.Int, reflect.Int64:
		v.SetInt(7)
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fillAll(v.Index(0))
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fillAll(v.Elem())
	case reflect.Struct:
		for i := range v.NumField() {
			fillAll(v.Field(i))
		}
	default:
		panic("fillAll: unhandled kind " + v.Kind().String())
	}
}

// A field added to servercfg.Match must be added to the stored shape on
// purpose: this fails until storedMatch maps it, so a secret cannot be stored
// by accident.
func TestEveryMatchFieldIsMappedOrTheTestFails(t *testing.T) {
	var m servercfg.Match
	fillAll(reflect.ValueOf(&m).Elem())
	if got := toStored(m).match(); !reflect.DeepEqual(got, m) {
		t.Fatalf("storedMatch drops a Match field:\n got %+v\nwant %+v", got, m)
	}
}

func TestRecordForAnotherTenantsServerIsRefused(t *testing.T) {
	f := newVersionFixture(t)
	other := newTeam(t, f.s, "Other", newUser(t, f.s, "bob"))
	_, err := f.s.RecordConfigVersion(context.Background(), ConfigVersion{AgentID: f.agent, TenantID: other, CreatedAt: teamTestTime, Outcome: ConfigApplied})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

func TestPruneKeepsPresetsAndTheNewestUnnamed(t *testing.T) {
	ctx := context.Background()
	f := newVersionFixture(t)
	first := f.record(t, "first", teamTestTime)
	if err := f.s.SetConfigPreset(ctx, f.tenant, f.agent, first.ID, "Thursday GT3"); err != nil {
		t.Fatal(err)
	}
	for i := range ConfigVersionLimit + 5 {
		f.record(t, "t", teamTestTime.Add(time.Duration(i)*time.Minute))
	}
	list, err := f.s.ListConfigVersions(ctx, f.tenant, f.agent)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != ConfigVersionLimit+1 {
		t.Fatalf("%d versions, want %d unnamed plus the preset", len(list), ConfigVersionLimit)
	}
	if last := list[len(list)-1]; last.ID != first.ID || last.Preset != "Thursday GT3" {
		t.Fatalf("oldest = %+v, want the preset kept", last)
	}
}

func TestClearedPresetStaysInTheHistoryUntilPruned(t *testing.T) {
	ctx := context.Background()
	f := newVersionFixture(t)
	first := f.record(t, "first", teamTestTime)
	if err := f.s.SetConfigPreset(ctx, f.tenant, f.agent, first.ID, "Keep"); err != nil {
		t.Fatal(err)
	}
	for range ConfigVersionLimit {
		f.record(t, "t", teamTestTime)
	}
	if err := f.s.ClearConfigPreset(ctx, f.tenant, f.agent, first.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := f.s.ConfigVersionByID(ctx, f.tenant, f.agent, first.ID); err != nil || got.Preset != "" {
		t.Fatalf("cleared version = %+v, %v; want it kept, unnamed", got, err)
	}
	f.record(t, "newer", teamTestTime)
	if _, err := f.s.ConfigVersionByID(ctx, f.tenant, f.agent, first.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want it pruned with the next record", err)
	}
	if err := f.s.ClearConfigPreset(ctx, f.tenant, f.agent, first.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("clearing a gone version = %v, want ErrNotFound", err)
	}
}

func TestAServerHoldsAtMostPresetLimitPresets(t *testing.T) {
	ctx := context.Background()
	f := newVersionFixture(t)
	var ids []int64
	for i := range PresetLimit + 1 {
		v := f.record(t, "t", teamTestTime)
		ids = append(ids, v.ID)
		err := f.s.SetConfigPreset(ctx, f.tenant, f.agent, v.ID, "preset "+strconv.Itoa(i))
		if want := i == PresetLimit; (err != nil) != want || (want && !errors.Is(err, ErrLimit)) {
			t.Fatalf("preset %d = %v", i, err)
		}
	}
	if err := f.s.SetConfigPreset(ctx, f.tenant, f.agent, ids[0], "renamed"); err != nil {
		t.Fatalf("renaming a preset at the limit = %v", err)
	}
	if err := f.s.ClearConfigPreset(ctx, f.tenant, f.agent, ids[1]); err != nil {
		t.Fatal(err)
	}
	if err := f.s.SetConfigPreset(ctx, f.tenant, f.agent, ids[PresetLimit], "after delete"); err != nil {
		t.Fatalf("naming after a delete = %v", err)
	}
}

func TestPresetNameIsNormalizedAndBounded(t *testing.T) {
	for name, want := range map[string]string{
		"  Thursday GT3 @ Spa \n": "Thursday GT3 @ Spa",
		"a\x00b\tc\u202ed":        "abcd",
		strings.Repeat("é", 64):   strings.Repeat("é", 64),
	} {
		if got, err := NormalizePresetName(name); err != nil || got != want {
			t.Errorf("NormalizePresetName(%q) = %q, %v; want %q", name, got, err, want)
		}
	}
	for _, bad := range []string{"", "   ", "\n\t", strings.Repeat("x", 65)} {
		if _, err := NormalizePresetName(bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("NormalizePresetName(%q) = %v, want ErrInvalid", bad, err)
		}
	}
}

func TestPresetNamesAreUniquePerServer(t *testing.T) {
	ctx := context.Background()
	f := newVersionFixture(t)
	a, b := f.record(t, "a", teamTestTime), f.record(t, "b", teamTestTime)
	if err := f.s.SetConfigPreset(ctx, f.tenant, f.agent, a.ID, "Spa"); err != nil {
		t.Fatal(err)
	}
	if err := f.s.SetConfigPreset(ctx, f.tenant, f.agent, b.ID, " spa "); !errors.Is(err, ErrConflict) {
		t.Fatalf("same name = %v, want ErrConflict", err)
	}
	if err := f.s.SetConfigPreset(ctx, f.tenant, f.agent, a.ID, "Été"); err != nil {
		t.Fatal(err)
	}
	if err := f.s.SetConfigPreset(ctx, f.tenant, f.agent, b.ID, "été"); !errors.Is(err, ErrConflict) {
		t.Fatalf("Été and été = %v, want ErrConflict", err)
	}
	if err := f.s.SetConfigPreset(ctx, f.tenant, f.agent, b.ID, "Spa"); err != nil {
		t.Fatalf("a freed name = %v", err)
	}
	if err := f.s.SetConfigPreset(ctx, f.tenant, f.agent, a.ID, "Spa 2"); err != nil {
		t.Fatalf("renaming = %v", err)
	}
	if err := f.s.SetConfigPreset(ctx, f.tenant, f.agent, b.ID, ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty name = %v, want ErrInvalid", err)
	}
}

func TestVersionsAreScopedToTheirTenantAndServer(t *testing.T) {
	ctx := context.Background()
	f := newVersionFixture(t)
	v := f.record(t, "a", teamTestTime)
	other := newTeam(t, f.s, "Other", newUser(t, f.s, "bob"))
	if _, err := f.s.ConfigVersionByID(ctx, other, f.agent, v.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another tenant read the version: %v", err)
	}
	if _, err := f.s.ConfigVersionByID(ctx, f.tenant, "srv-2", v.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another server read the version: %v", err)
	}
	if err := f.s.SetConfigPreset(ctx, other, f.agent, v.ID, "Mine now"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another tenant named the version: %v", err)
	}
	if list, _ := f.s.ListConfigVersions(ctx, other, f.agent); len(list) != 0 {
		t.Fatalf("another tenant listed %d versions", len(list))
	}
}

func outcomeOf(t *testing.T, f versionFixture, id int64) ConfigVersion {
	t.Helper()
	v, err := f.s.ConfigVersionByID(context.Background(), f.tenant, f.agent, id)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestSettleByVersionHashNotByClock(t *testing.T) {
	ctx := context.Background()
	f := newVersionFixture(t) // records start from version "v1"
	v := f.record(t, "a", teamTestTime.Add(24*time.Hour))

	// A report that still carries the old files' version settles nothing.
	if err := f.s.SettleConfigVersion(ctx, f.agent, "v1", false); err != nil {
		t.Fatal(err)
	}
	if got := outcomeOf(t, f, v.ID); got.Outcome != ConfigPending {
		t.Fatalf("outcome = %q, want still pending", got.Outcome)
	}
	if err := f.s.SettleConfigVersion(ctx, f.agent, "v2", false); err != nil {
		t.Fatal(err)
	}
	if got := outcomeOf(t, f, v.ID); got.Outcome != ConfigApplied || got.NewVersion != "v2" {
		t.Fatalf("version = %+v, want applied at v2", got)
	}
	// Settled once: a later report changes nothing.
	if err := f.s.SettleConfigVersion(ctx, f.agent, "v3", true); err != nil {
		t.Fatal(err)
	}
	if got := outcomeOf(t, f, v.ID); got.Outcome != ConfigApplied || got.NewVersion != "v2" {
		t.Fatalf("version = %+v, a settled version must stay", got)
	}
}

func TestSettleRestartFailureAfterFilesWereWrittenOrRolledBack(t *testing.T) {
	ctx := context.Background()
	f := newVersionFixture(t)
	written := f.record(t, "a", teamTestTime)
	if err := f.s.SettleConfigVersion(ctx, f.agent, "v2", true); err != nil {
		t.Fatal(err)
	}
	if got := outcomeOf(t, f, written.ID); got.Outcome != ConfigRestartFailed || got.NewVersion != "v2" {
		t.Fatalf("written = %+v", got)
	}
	rolledBack := f.record(t, "b", teamTestTime)
	if err := f.s.SettleConfigVersion(ctx, f.agent, "v1", true); err != nil {
		t.Fatal(err)
	}
	if got := outcomeOf(t, f, rolledBack.ID); got.Outcome != ConfigRestartFailed || got.NewVersion != "" {
		t.Fatalf("rolled back = %+v, want no new version", got)
	}
}

func TestOnlyTheNewestPendingVersionIsSettled(t *testing.T) {
	f := newVersionFixture(t)
	older, newer := f.record(t, "a", teamTestTime), f.record(t, "b", teamTestTime)
	if got := outcomeOf(t, f, older.ID); got.Outcome != ConfigApplied {
		t.Fatalf("older = %q, want it accepted when superseded", got.Outcome)
	}
	if err := f.s.SettleConfigVersion(context.Background(), f.agent, "v2", false); err != nil {
		t.Fatal(err)
	}
	if got := outcomeOf(t, f, newer.ID); got.NewVersion != "v2" || got.Outcome != ConfigApplied {
		t.Fatalf("newer = %+v", got)
	}
}

func TestAISurvivesAPresetAndAVersionWithoutItReadsAsNoAI(t *testing.T) {
	ctx := context.Background()
	f := newVersionFixture(t)
	record := func(m servercfg.Match, at time.Time) ConfigVersion {
		t.Helper()
		v, err := f.s.RecordConfigVersion(ctx, ConfigVersion{
			AgentID: f.agent, TenantID: f.tenant, CreatedBy: f.user.ID, CreatedAt: at, OldVersion: "v1", Outcome: ConfigPending, Match: m,
		})
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	withAI := servercfg.Match{Name: "Thursday GT3", Track: "magione", Cars: []string{"bmw"}, MaxClients: 8,
		AI: &servercfg.AISetup{Slots: 6, Difficulty: "Hard", Overtaking: true}}
	v := record(withAI, teamTestTime)
	if err := f.s.SetConfigPreset(ctx, f.tenant, f.agent, v.ID, "Thursday GT3 vs Hard AI"); err != nil {
		t.Fatal(err)
	}
	got, err := f.s.ConfigVersionByID(ctx, f.tenant, f.agent, v.ID)
	if err != nil || !reflect.DeepEqual(got.Match, withAI) {
		t.Fatalf("preset match = %+v, %v; want %+v", got.Match, err, withAI)
	}
	// A version stored before AI existed has no "ai" key.
	if _, err = f.s.db.ExecContext(ctx, `UPDATE config_versions SET match_json = ? WHERE id = ?`,
		`{"name":"Old","track":"magione","trackLayout":"","cars":["bmw"],"maxClients":4,"practice":null,"qualify":null,"race":null}`, v.ID); err != nil {
		t.Fatal(err)
	}
	old, err := f.s.ConfigVersionByID(ctx, f.tenant, f.agent, v.ID)
	if err != nil || old.Match.AI != nil || old.Match.Name != "Old" {
		t.Fatalf("old version = %+v, %v; want no AI", old.Match, err)
	}
}
