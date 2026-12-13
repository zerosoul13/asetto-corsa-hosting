package portal_test

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/agents"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/portal"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

func versionURL(tenantID int64, server string, id int64, action string) string {
	return "/portal/servers/" + server + "/config/versions/" + strconv.FormatInt(id, 10) + "/" + action + "?tenant=" + strconv.FormatInt(tenantID, 10)
}

// versionsOf lists the stored versions of srv-1 in the signed-in tenant.
func versionsOf(t *testing.T, e *serversEnv) []store.ConfigVersion {
	t.Helper()
	list, err := e.db.ListConfigVersions(t.Context(), 1, "srv-1")
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// seedVersion stores a version of srv-1 as if it had been applied before.
func seedVersion(t *testing.T, e *serversEnv, tenantID int64, server string, m servercfg.Match) store.ConfigVersion {
	t.Helper()
	v, err := e.db.RecordConfigVersion(t.Context(), store.ConfigVersion{
		AgentID: server, TenantID: tenantID, Match: m, CreatedAt: time.Now(), OldVersion: "v-old", Outcome: store.ConfigApplied,
	})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// restoreForm is what the Restore and Apply preset buttons post: the config
// version of the page they were on.
func restoreForm() url.Values { return url.Values{"version": {cfgVersion}} }

func vallelungaMatch() servercfg.Match {
	m := configMatch()
	m.Track, m.TrackLayout, m.MaxClients = "ks_vallelunga", "club_circuit", 4
	return m
}

func TestApplyRecordsAVersionWithWhoWhenAndOutcome(t *testing.T) {
	e := configEnv(t, false, "Stopped")
	before := time.Now().Add(-time.Minute)
	if rec := e.post(configURL, configForm("ks_vallelunga/club_circuit"), nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("apply = %d", rec.Code)
	}
	list := versionsOf(t, e)
	if len(list) != 1 {
		t.Fatalf("%d versions, want 1", len(list))
	}
	got := list[0]
	if got.Outcome != store.ConfigPending || got.OldVersion != cfgVersion || got.CreatedBy == 0 || got.CreatedByName == "" ||
		got.CreatedAt.Before(before) || got.Match.Track != "ks_vallelunga" || got.Match.TrackLayout != "club_circuit" {
		t.Fatalf("version = %+v", got)
	}
	_, body := e.get(configURL, nil)
	for _, want := range []string{"History", "Vallelunga · Club, 1 car", "Sent, waiting for the host", got.CreatedByName, "Save as preset", "Restore"} {
		if !strings.Contains(body, want) {
			t.Errorf("history lacks %q", want)
		}
	}
}

func TestNoChangeAndRefusedAppliesAreNotVersions(t *testing.T) {
	e := configEnv(t, false, "Stopped")
	e.channel.answer(agents.Result{OK: true, Outcome: agent.OutcomeNoChange}, nil)
	e.post(configURL, configForm("magione"), nil)
	e.channel.answer(agents.Result{Outcome: "Rejected", Problems: []string{agent.StaleProblem}}, nil)
	e.post(configURL, configForm("magione"), nil)
	e.channel.answer(agents.Result{Outcome: "Rejected", Problems: []string{"CARS must not be empty"}}, nil)
	e.post(configURL, configForm("magione"), nil)
	if n := len(versionsOf(t, e)); n != 0 {
		t.Fatalf("%d versions recorded for applies that changed nothing", n)
	}
}

func TestStoredVersionsAndLogsNeverHoldAPassword(t *testing.T) {
	var logs syncBuffer
	ch := newFakeServers()
	e := &serversEnv{
		env:     newEnvFull(t, false, "", slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})), []portal.Option{portal.WithServers(ch)}),
		channel: ch,
	}
	e.addServer("srv-1", "vm-1", 1)
	e.channel.report("srv-1", "Stopped", time.Now())
	e.channel.reportInventory("srv-1", configInventory())
	e.channel.reportConfig("srv-1", agent.Config{Match: configMatch(), Version: cfgVersion, PasswordSet: true, AdminPasswordSet: true})
	e.channel.answer(agents.Result{OK: true, Outcome: "Applied"}, nil)
	form := configForm("magione")
	form.Set("password", "ignored")
	e.post(configURL, form, nil)

	stored, err := json.Marshal(versionsOf(t, e)[0].Match)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToLower(string(stored)), "pass") {
		t.Fatalf("a stored version mentions a password: %s", stored)
	}
	if strings.Contains(strings.ToLower(logs.String()), "pass") {
		t.Fatalf("a log line mentions a password: %s", logs.String())
	}
}

// syncBuffer is a log sink safe to read while handlers write.
type syncBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestMemberHasNoHistoryOrPresets(t *testing.T) {
	e := configEnv(t, true, "Stopped")
	v := seedVersion(t, e, 1, "srv-1", configMatch())
	_, body := e.get(configURL, nil)
	for _, bad := range []string{"History", "config/versions", "Restore", "Presets"} {
		if strings.Contains(body, bad) {
			t.Errorf("a member's page contains %q", bad)
		}
	}
	for _, action := range []string{"restore", "preset", "preset/delete"} {
		if rec := e.post(versionURL(1, "srv-1", v.ID, action), url.Values{"name": {"x"}}, nil); rec.Code != http.StatusForbidden {
			t.Errorf("member POST %s = %d, want 403", action, rec.Code)
		}
	}
	if len(e.channel.applied()) != 0 {
		t.Fatal("a member restored a version")
	}
}

func TestRestoreAppliesTheStoredMatchWithTheCurrentVersion(t *testing.T) {
	e := configEnv(t, false, "Stopped")
	v := seedVersion(t, e, 1, "srv-1", vallelungaMatch())
	rec := e.post(versionURL(1, "srv-1", v.ID, "restore"), restoreForm(), nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/portal/servers?tenant=1&applied=1" {
		t.Fatalf("restore = %d to %q", rec.Code, rec.Header().Get("Location"))
	}
	calls := e.channel.applied()
	if len(calls) != 1 || calls[0].Base != cfgVersion || calls[0].Match.Track != "ks_vallelunga" || calls[0].Match.TrackLayout != "club_circuit" {
		t.Fatalf("applies = %+v", calls)
	}
	if n := len(versionsOf(t, e)); n != 2 {
		t.Fatalf("%d versions, want the seed and the restore", n)
	}
}

func TestRestoreOfARunningServerAsksNamingThePlayers(t *testing.T) {
	e := configEnv(t, false, "Running")
	e.channel.reportPlayers("srv-1", 3, 18)
	v := seedVersion(t, e, 1, "srv-1", vallelungaMatch())
	rec := e.post(versionURL(1, "srv-1", v.ID, "restore"), restoreForm(), nil)
	body := rec.Body.String()
	for _, want := range []string{"Apply and restart now? 3 players will be dropped.", `name="players" value="3"`, `name="track" value="ks_vallelunga/club_circuit"`, `name="version" value="` + cfgVersion + `"`} {
		if !strings.Contains(body, want) {
			t.Errorf("confirmation lacks %q", want)
		}
	}
	if rec.Code != http.StatusOK || len(e.channel.applied()) != 0 {
		t.Fatalf("restore = %d, applies %d; a running server must be asked first", rec.Code, len(e.channel.applied()))
	}
	// The confirmation posts the carried form to the normal apply; a higher
	// count than the one shown asks again.
	e.channel.reportPlayers("srv-1", 5, 18)
	carried := configForm("ks_vallelunga/club_circuit")
	carried.Set("confirm", "1")
	carried.Set("players", "3")
	if rec := e.post(configURL, carried, nil); !strings.Contains(rec.Body.String(), "5 players will be dropped.") || len(e.channel.applied()) != 0 {
		t.Fatalf("a rise in players was not asked again (%d)", rec.Code)
	}
	carried.Set("players", "5")
	if rec := e.post(configURL, carried, nil); rec.Code != http.StatusSeeOther || len(e.channel.applied()) != 1 {
		t.Fatalf("confirmed apply = %d, applies %d", rec.Code, len(e.channel.applied()))
	}
}

func TestStaleRestoreIsRefused(t *testing.T) {
	e := configEnv(t, false, "Stopped")
	v := seedVersion(t, e, 1, "srv-1", vallelungaMatch())
	e.channel.answer(agents.Result{Outcome: "Rejected", Problems: []string{agent.StaleProblem}}, nil)
	rec := e.post(versionURL(1, "srv-1", v.ID, "restore"), restoreForm(), nil)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "the config changed on the host") {
		t.Fatalf("stale restore = %d", rec.Code)
	}
	if n := len(versionsOf(t, e)); n != 1 {
		t.Fatalf("%d versions, a refused restore must not add one", n)
	}
}

func TestRestoreOfTheSameMatchSaysNoChanges(t *testing.T) {
	e := configEnv(t, false, "Stopped")
	v := seedVersion(t, e, 1, "srv-1", configMatch())
	e.channel.answer(agents.Result{OK: true, Outcome: agent.OutcomeNoChange}, nil)
	rec := e.post(versionURL(1, "srv-1", v.ID, "restore"), restoreForm(), nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/portal/servers?tenant=1&unchanged=1" {
		t.Fatalf("restore = %d to %q, want the No changes redirect", rec.Code, rec.Header().Get("Location"))
	}
	if n := len(versionsOf(t, e)); n != 1 {
		t.Fatalf("%d versions, a no-change restore must not add one", n)
	}
}

func TestRestoreOfContentTheServerLostIsRefused(t *testing.T) {
	e := configEnv(t, false, "Stopped")
	m := configMatch()
	m.Track = "gone_track"
	v := seedVersion(t, e, 1, "srv-1", m)
	rec := e.post(versionURL(1, "srv-1", v.ID, "restore"), restoreForm(), nil)
	if rec.Code != http.StatusUnprocessableEntity || len(e.channel.applied()) != 0 {
		t.Fatalf("restore = %d, applies %d", rec.Code, len(e.channel.applied()))
	}
}

func TestPresetsAreNamedAppliedAndDeleted(t *testing.T) {
	e := configEnv(t, false, "Stopped")
	v := seedVersion(t, e, 1, "srv-1", vallelungaMatch())
	name := "  Thursday GT3 @ Spa\n"
	rec := e.post(versionURL(1, "srv-1", v.ID, "preset"), url.Values{"name": {name}}, nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/portal/servers/srv-1/config?tenant=1&preset=saved" {
		t.Fatalf("save preset = %d to %q", rec.Code, rec.Header().Get("Location"))
	}
	_, body := e.get("/portal/servers/srv-1/config?tenant=1&preset=saved", nil)
	for _, want := range []string{"Presets", "Thursday GT3 @ Spa", "Apply preset", "Delete preset", "Preset saved."} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if rec2 := e.post(versionURL(1, "srv-1", v.ID, "restore"), restoreForm(), nil); rec2.Code != http.StatusSeeOther || len(e.channel.applied()) != 1 {
		t.Fatalf("apply preset = %d, applies %d", rec2.Code, len(e.channel.applied()))
	}
	rec = e.post(versionURL(1, "srv-1", v.ID, "preset/delete"), restoreForm(), nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("delete preset = %d", rec.Code)
	}
	if _, body = e.get(configURL, nil); strings.Contains(body, "Apply preset") {
		t.Error("the preset is still offered after it was deleted")
	}
}

func TestPresetNameIsValidatedAndUnique(t *testing.T) {
	e := configEnv(t, false, "Stopped")
	a := seedVersion(t, e, 1, "srv-1", vallelungaMatch())
	b := seedVersion(t, e, 1, "srv-1", configMatch())
	for _, bad := range []string{"", "  \n", strings.Repeat("x", 65)} {
		if rec := e.post(versionURL(1, "srv-1", a.ID, "preset"), url.Values{"name": {bad}}, nil); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("name %q = %d, want 422", bad, rec.Code)
		}
	}
	e.post(versionURL(1, "srv-1", a.ID, "preset"), url.Values{"name": {"Spa"}}, nil)
	rec := e.post(versionURL(1, "srv-1", b.ID, "preset"), url.Values{"name": {"spa"}}, nil)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "already has that name") {
		t.Fatalf("duplicate name = %d", rec.Code)
	}
}

func TestAPresetOfAnotherTenantCannotBeUsed(t *testing.T) {
	e := configEnv(t, false, "Stopped")
	foreign := e.otherTenant()
	e.addServer("srv-foreign", "theirs", foreign)
	theirs := seedVersion(t, e, foreign, "srv-foreign", vallelungaMatch())
	if err := e.db.SetConfigPreset(t.Context(), foreign, "srv-foreign", theirs.ID, "Secret"); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"restore", "preset", "preset/delete"} {
		for _, target := range []string{
			versionURL(1, "srv-1", theirs.ID, action),             // their id through my server
			versionURL(1, "srv-foreign", theirs.ID, action),       // their server through my tenant
			versionURL(foreign, "srv-foreign", theirs.ID, action), // their tenant, which I am not in
		} {
			if rec := e.post(target, url.Values{"name": {"mine"}}, nil); rec.Code != http.StatusNotFound {
				t.Errorf("POST %s = %d, want 404", target, rec.Code)
			}
		}
	}
	if len(e.channel.applied()) != 0 {
		t.Fatal("another tenant's preset reached a server")
	}
	if got, _ := e.db.ConfigVersionByID(t.Context(), foreign, "srv-foreign", theirs.ID); got.Preset != "Secret" {
		t.Fatalf("their preset was changed to %q", got.Preset)
	}
}

func TestOpeningThePageNeverChangesAStoredVersion(t *testing.T) {
	e := configEnv(t, false, "Stopped")
	e.post(configURL, configForm("magione"), nil)
	e.channel.reportConfig("srv-1", agent.Config{Match: configMatch(), Version: "v-new", Last: &agent.ConfigOutcome{
		Phase: "RestartFailed", At: time.Now().Add(time.Hour),
	}})
	_, body := e.get(configURL, nil)
	if !strings.Contains(body, "Sent, waiting for the host") {
		t.Error("the history does not show the apply as waiting for the host")
	}
	if got := versionsOf(t, e)[0]; got.Outcome != store.ConfigPending || got.NewVersion != "" {
		t.Fatalf("a GET changed the version: %+v", got)
	}
}

func TestRestoreBasedOnAnOlderPageIsRefusedAsStale(t *testing.T) {
	e := configEnv(t, false, "Stopped")
	e.channel.mu.Lock()
	e.channel.strict = true
	e.channel.mu.Unlock()
	v := seedVersion(t, e, 1, "srv-1", vallelungaMatch())
	_, page := e.get(configURL, nil)
	if !strings.Contains(page, `name="version" value="`+cfgVersion+`"`) || !strings.Contains(page, "/restore?tenant=1") {
		t.Fatal("the restore form does not carry the page's config version")
	}
	// Another admin changes the config on the host after this page was shown.
	e.channel.reportConfig("srv-1", agent.Config{Match: configMatch(), Version: "v-changed", PasswordSet: true})
	rec := e.post(versionURL(1, "srv-1", v.ID, "restore"), restoreForm(), nil)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "the config changed on the host") {
		t.Fatalf("restore from the old page = %d, want 409 stale", rec.Code)
	}
	if n := len(versionsOf(t, e)); n != 1 {
		t.Fatalf("%d versions, a stale restore must not add one", n)
	}
	// A page loaded after the change carries the new version and goes through.
	fresh := url.Values{"version": {"v-changed"}}
	if rec := e.post(versionURL(1, "srv-1", v.ID, "restore"), fresh, nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("restore from a fresh page = %d", rec.Code)
	}
	if rec := e.post(versionURL(1, "srv-1", v.ID, "restore"), url.Values{}, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("restore without a version = %d, want 400", rec.Code)
	}
}

func TestAVersionOfAnotherServerOfTheSameTenantIs404(t *testing.T) {
	e := configEnv(t, false, "Stopped")
	e.addServer("srv-2", "vm-2", 1)
	other := seedVersion(t, e, 1, "srv-2", vallelungaMatch())
	for _, action := range []string{"restore", "preset", "preset/delete"} {
		if rec := e.post(versionURL(1, "srv-1", other.ID, action), url.Values{"version": {cfgVersion}, "name": {"x"}}, nil); rec.Code != http.StatusNotFound {
			t.Errorf("POST %s = %d, want 404", action, rec.Code)
		}
	}
	if len(e.channel.applied()) != 0 {
		t.Fatal("another server's version was applied")
	}
}

func TestMemberCannotReachTheHistoryRoutes(t *testing.T) {
	e := configEnv(t, true, "Stopped")
	v := seedVersion(t, e, 1, "srv-1", vallelungaMatch())
	for _, action := range []string{"restore", "preset", "preset/delete"} {
		if code, _ := e.get(versionURL(1, "srv-1", v.ID, action), nil); code != http.StatusNotFound {
			t.Errorf("member GET %s = %d, want 404", action, code)
		}
		if rec := e.post(versionURL(1, "srv-1", v.ID, action), url.Values{"version": {cfgVersion}, "name": {"x"}}, nil); rec.Code != http.StatusForbidden {
			t.Errorf("member POST %s = %d, want 403", action, rec.Code)
		}
	}
	if got, _ := e.db.ConfigVersionByID(t.Context(), 1, "srv-1", v.ID); got.Preset != "" || len(e.channel.applied()) != 0 {
		t.Fatal("a member changed a version")
	}
}

func TestCrossOriginVersionPostIsRefused(t *testing.T) {
	e := configEnv(t, false, "Stopped")
	v := seedVersion(t, e, 1, "srv-1", vallelungaMatch())
	rec := e.post(versionURL(1, "srv-1", v.ID, "restore"), restoreForm(), map[string]string{"Origin": "https://evil.example"})
	if rec.Code == http.StatusSeeOther || len(e.channel.applied()) != 0 {
		t.Fatalf("cross-origin restore = %d", rec.Code)
	}
}
