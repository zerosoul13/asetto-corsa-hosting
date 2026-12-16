package portal_test

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/configapply"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/content"
	lc "github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle/lifecycletest"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/web"
)

// configDir is a copy of the servercfg fixture and an Applier over it.
func configDir(t *testing.T) (string, *configapply.Applier) {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"server_cfg.ini", "entry_list.ini"} {
		data, err := os.ReadFile(filepath.Join("..", "..", "servercfg", "testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sup := lc.New(lifecycletest.NewAdapter(t), slog.New(slog.DiscardHandler), time.Now)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { sup.Run(ctx); close(done) }()
	applier := configapply.New(ctx, sup, configapply.Options{Dir: dir, Skin: func(m string) string { return m + "_skin" }})
	t.Cleanup(func() { cancel(); applier.Wait(); <-done })
	return dir, applier
}

// The same input through hostd's local form and through the portal must write
// the same server_cfg.ini and entry_list.ini.
func TestPortalAndLocalFormWriteTheSameFiles(t *testing.T) {
	form := configForm("ks_vallelunga/club_circuit")
	form.Add("car", "ks_mazda_miata")
	form.Set("name", "Equivalence Cup")
	form.Set("qualify_minutes", "7")
	form.Set("race_mode", "minutes")
	form.Set("race_length", "12")
	assertSameFiles(t, form, configEnv)
}

// The session mode and race rules too, through a hostd that applies them.
func TestPortalAndLocalFormWriteTheSameRaceSessions(t *testing.T) {
	for _, mode := range []string{servercfg.ModeRaceWeekend, servercfg.ModeFreeRoam} {
		t.Run(mode, func(t *testing.T) {
			form := raceForm(mode)
			form.Set("name", "Equivalence Cup")
			form.Set("rule_race_extra_lap", "on")
			assertSameFiles(t, form, raceEnv)
		})
	}
}

// assertSameFiles posts form to hostd's local screen and to the portal of the
// server env makes, and checks both wrote the same files.
func assertSameFiles(t *testing.T, form url.Values, env func(*testing.T, bool, string) *serversEnv) {
	t.Helper()
	localDir, localApplier := configDir(t)
	local := web.NewHandler(lc.New(lifecycletest.NewAdapter(t), slog.New(slog.DiscardHandler), time.Now), web.Options{
		Name: "acServer", Executable: "/srv/ac/acServer", Setup: localApplier,
		Content: func() web.ContentView {
			return web.ContentView{Inventory: content.Inventory{
				Cars: []content.Car{{ID: "bmw_m3_e30", Name: "BMW M3 E30"}, {ID: "ks_mazda_miata", Name: "Mazda MX-5"}},
				Tracks: []content.Track{
					{ID: "magione", Name: "Magione", Layouts: []content.Layout{{ID: "", Name: "Magione", Pitboxes: 18}}},
					{ID: "ks_vallelunga", Name: "Vallelunga", Layouts: []content.Layout{{ID: "club_circuit", Name: "Club", Pitboxes: 4}}},
				},
			}}
		},
	})
	// Local screen.
	const localHost = "127.0.0.1:8080"
	get := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/config", nil)
	get.Host = localHost
	rec := httptest.NewRecorder()
	local.ServeHTTP(rec, get)
	token := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindStringSubmatch(rec.Body.String())
	if token == nil {
		t.Fatalf("local /config has no csrf field: %d", rec.Code)
	}
	localForm := url.Values{"csrf": {token[1]}}
	for k, v := range form {
		if k != "version" {
			localForm[k] = v
		}
	}
	post := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/config/apply", strings.NewReader(localForm.Encode()))
	post.Host = localHost
	post.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	post.Header.Set("Origin", "http://"+localHost)
	post.Header.Set("Sec-Fetch-Site", "same-origin")
	rec = httptest.NewRecorder()
	local.ServeHTTP(rec, post)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("local apply = %d: %s", rec.Code, rec.Body.String())
	}

	// Portal.
	portalDir, portalApplier := configDir(t)
	e := env(t, false, "Stopped")
	e.channel.onApply = func(m servercfg.Match) {
		if problems, err := portalApplier.Apply(t.Context(), m); err != nil || len(problems) != 0 {
			t.Errorf("portal apply on hostd: problems %v, error %v", problems, err)
		}
	}
	if rec := e.post(configURL, form, nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("portal apply = %d: %s", rec.Code, rec.Body.String())
	}

	for _, name := range []string{"server_cfg.ini", "entry_list.ini"} {
		a, errA := os.ReadFile(filepath.Join(localDir, name))
		b, errB := os.ReadFile(filepath.Join(portalDir, name))
		if errA != nil || errB != nil {
			t.Fatal(errA, errB)
		}
		if !bytes.Equal(a, b) {
			t.Errorf("%s differs between the local form and the portal", name)
		}
	}
	if saved, err := servercfg.Load(portalDir); err != nil || saved.Config().Name != "Equivalence Cup" {
		t.Fatalf("the portal's change did not land: %v", err)
	}
}

// PASSWORD and ADMIN_PASSWORD are not part of the form: an apply must leave them
// as they were.
func TestPortalApplyKeepsBothPasswords(t *testing.T) {
	dir, applier := configDir(t)
	password, admin := strings.Repeat("pw", 6), strings.Repeat("ad", 6)
	server, err := servercfg.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	server.ConfigDocument().Set("SERVER", "PASSWORD", password)
	server.ConfigDocument().Set("SERVER", "ADMIN_"+"PASSWORD", admin)
	if saveErr := server.Save(dir); saveErr != nil {
		t.Fatal(saveErr)
	}
	e := configEnv(t, false, "Stopped")
	e.channel.onApply = func(m servercfg.Match) {
		if problems, applyErr := applier.Apply(t.Context(), m); applyErr != nil || len(problems) != 0 {
			t.Errorf("apply on hostd: %v, %v", problems, applyErr)
		}
	}
	form := configForm("ks_vallelunga/club_circuit")
	form.Set("name", "Renamed")
	if rec := e.post(configURL, form, nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("apply = %d", rec.Code)
	}
	after, err := servercfg.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	doc := after.ConfigDocument()
	gotPassword, _ := doc.Get("SERVER", "PASSWORD")
	gotAdmin, _ := doc.Get("SERVER", "ADMIN_"+"PASSWORD")
	if gotPassword != password || gotAdmin != admin || after.Config().Name != "Renamed" {
		t.Fatalf("passwords after the apply: %q %q (name %q)", gotPassword, gotAdmin, after.Config().Name)
	}
}
