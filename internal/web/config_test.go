package web_test

import (
	"bytes"
	"context"
	"errors"
	"html"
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

var testInventory = content.Inventory{
	Cars: []content.Car{
		{ID: "bmw_m3_e30", Name: "BMW M3 E30", Origin: content.Kunos},
		{ID: "ks_mazda_miata", Name: "Mazda MX-5", Origin: content.Kunos},
		{ID: "mod_car", Name: "Mod Car", Author: "Someone", Origin: content.ThirdParty},
		{ID: "rip_car", Name: "Ripped Car", Author: "Turn 10", Origin: content.DoNotShare},
	},
	Tracks: []content.Track{
		{ID: "gt_dragontrail", Name: "Dragon Trail", Origin: content.DoNotShare, Layouts: []content.Layout{{ID: "gardens", Name: "Gardens", Pitboxes: 20}}},
		{ID: "ks_vallelunga", Name: "Vallelunga", Origin: content.Kunos, Layouts: []content.Layout{
			{ID: "club_circuit", Name: "Vallelunga Club", Pitboxes: 4},
			{ID: "extended_circuit", Name: "Vallelunga Extended"},
		}},
		{ID: "magione", Name: "Magione", Origin: content.Kunos, Layouts: []content.Layout{{ID: "", Name: "Magione", Pitboxes: 18}}},
	},
}

// fixtureSecrets are the password values in servercfg/testdata.
var fixtureSecrets = []string{"REDACTED", "PASSWORD"}

type configEnv struct {
	*env
	dir     string
	applier *configapply.Applier
}

// newConfigEnv serves the screen with the match form over a copy of the
// servercfg fixture and testInventory.
func newConfigEnv(t *testing.T) *configEnv {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"server_cfg.ini", "entry_list.ini"} {
		if err := os.WriteFile(filepath.Join(dir, name), readFixture(t, name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	a := lifecycletest.NewAdapter(t)
	sup := lc.New(a, slog.New(slog.DiscardHandler), time.Now)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { sup.Run(ctx); close(done) }()
	extra, err := os.ReadFile(filepath.Join("..", "extracfg", "testdata", "extra_cfg.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "extra_cfg.yml"), extra, 0o600); err != nil {
		t.Fatal(err)
	}
	applier := configapply.New(ctx, sup, configapply.Options{
		Dir: dir, Skin: func(m string) string { return m + "_skin" },
		ParseExtra: configapply.ParseExtraFile, AICheck: func(string, string) string { return "" },
	})
	t.Cleanup(func() { cancel(); applier.Wait(); <-done })
	h := web.NewHandler(sup, web.Options{
		Name: "acServer", Executable: "/srv/ac/acServer",
		Setup:   applier,
		Content: func() web.ContentView { return web.ContentView{Inventory: testInventory} },
	})
	return &configEnv{env: &env{t: t, handler: h, sup: sup, adapter: a}, dir: dir, applier: applier}
}

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "servercfg", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func (e *configEnv) file(name string) []byte {
	e.t.Helper()
	data, err := os.ReadFile(filepath.Join(e.dir, name))
	if err != nil {
		e.t.Fatal(err)
	}
	return data
}

func (e *configEnv) saved() servercfg.Config {
	e.t.Helper()
	server, err := servercfg.Load(e.dir)
	if err != nil {
		e.t.Fatal(err)
	}
	return server.Config()
}

// validForm is the fixture's own match as the form submits it.
func validForm() url.Values {
	return url.Values{
		"name": {"VanCity"}, "track": {"magione"}, "car": {"bmw_m3_e30"}, "max_clients": {"18"},
		"practice_minutes": {"10"}, "practice_open": {"on"},
		"qualify_minutes": {"10"}, "qualify_open": {"on"},
		"race_mode": {"laps"}, "race_length": {"5"}, "race_wait": {"60"},
	}
}

func (e *configEnv) formToken() string {
	e.t.Helper()
	m := tokenRE.FindStringSubmatch(e.get("/config").body)
	if m == nil {
		e.t.Fatal("/config has no csrf field")
	}
	return m[1]
}

func (e *configEnv) postFormReq(path string, form url.Values) *http.Request {
	e.t.Helper()
	form = cloneValues(form)
	if form.Get("csrf") == "" {
		form.Set("csrf", e.formToken())
	}
	req := httptest.NewRequestWithContext(e.t.Context(), http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Host = host
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "http://"+host)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	return req
}

func (e *configEnv) apply(form url.Values) response {
	e.t.Helper()
	return e.do(e.postFormReq("/config/apply", form))
}

func cloneValues(v url.Values) url.Values {
	out := url.Values{}
	for k, vs := range v {
		out[k] = append([]string(nil), vs...)
	}
	return out
}

func with(form url.Values, key string, values ...string) url.Values {
	form = cloneValues(form)
	form[key] = values
	return form
}

func (e *configEnv) waitPhase(want configapply.Phase) {
	e.t.Helper()
	deadline := time.Now().Add(lifecycletest.Timeout)
	for e.applier.Report().Phase != want {
		if time.Now().After(deadline) {
			e.t.Fatalf("report = %+v, want %v", e.applier.Report(), want)
		}
		time.Sleep(time.Millisecond)
	}
}

func assertNoSecrets(t *testing.T, where, body string) {
	t.Helper()
	for _, secret := range fixtureSecrets {
		if strings.Contains(body, secret) {
			t.Errorf("%s contains %q", where, secret)
		}
	}
}

func TestConfigPageOffersOnlyInstalledContent(t *testing.T) {
	e := newConfigEnv(t)
	res := e.get("/config")
	if res.code != http.StatusOK {
		t.Fatalf("GET /config: %d", res.code)
	}
	page := res.body
	for _, want := range []string{
		`name="track" value="magione" checked`,
		`name="track" value="ks_vallelunga/club_circuit"`,
		`name="track" value="ks_vallelunga/extended_circuit"`,
		`name="track" value="gt_dragontrail/gardens"`,
		`name="car" value="bmw_m3_e30" checked`,
		`name="car" value="rip_car"`,
		`class="chip origin-badge tone-bad">Do not share</span>`,
		`name="name" value="VanCity" maxlength="64"`,
		`name="max_clients" value="18"`,
		"18 pit boxes",
		"Applying restarts the server if it is running. Everyone connected is disconnected and must rejoin.",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("/config lacks %q", want)
		}
	}
	if strings.Contains(page, `name="car" value="ks_mazda_miata" checked`) {
		t.Error("a car that is not in CARS is checked")
	}
	if got := len(regexp.MustCompile(`<input[^>]+type="text"`).FindAllString(page, -1)); got != 1 {
		t.Errorf("/config has %d free-text inputs, want only the server name", got)
	}
	assertNoSecrets(t, "/config", page)
	if !strings.Contains(e.get("/").body, `href="/config"`) {
		t.Error("the main page does not link to /config")
	}
}

func TestConfigApplyRejectsAnythingNotInstalled(t *testing.T) {
	cases := []struct {
		name string
		form url.Values
		want string
	}{
		{"unknown track", with(validForm(), "track", "nowhere"), `The track "nowhere" is not installed.`},
		{"unknown layout", with(validForm(), "track", "ks_vallelunga/reverse"), `The track "ks_vallelunga/reverse" is not installed.`},
		{"layout missing", with(validForm(), "track", "ks_vallelunga"), `The track "ks_vallelunga" is not installed.`},
		{"no track", with(validForm(), "track"), "Choose a track."},
		{"unknown car", with(validForm(), "car", "bmw_m3_e30", "../../etc"), `The car "../../etc" is not installed.`},
		{"no car", with(validForm(), "car"), "Choose at least one car."},
		{"more players than pit boxes", with(with(validForm(), "track", "ks_vallelunga/club_circuit"), "max_clients", "5"), "Vallelunga Club has 4 pit boxes. Choose at most 4 players."},
		{"players out of range", with(with(validForm(), "track", "ks_vallelunga/extended_circuit"), "max_clients", "65"), "Max players must be a whole number from 1 to 64."},
		{"bad minutes", with(validForm(), "practice_minutes", "-1"), "Practice minutes must be a whole number from 0 to 240."},
		{"no session", with(with(with(validForm(), "practice_minutes", "0"), "qualify_minutes", "0"), "race_length", "0"), "Choose at least one session: give practice, qualify or the race a length above 0."},
		{"bad race mode", with(validForm(), "race_mode", "hours"), "Choose whether the race lasts a number of laps or minutes."},
		{"empty name", with(validForm(), "name", "\x01 \t"), "The server name must not be empty."},
		{"long name", with(validForm(), "name", strings.Repeat("x", 65)), "The server name must be at most 64 characters."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newConfigEnv(t)
			res := e.apply(tc.form)
			if res.code != http.StatusUnprocessableEntity {
				t.Fatalf("code = %d, want 422", res.code)
			}
			if body := html.UnescapeString(res.body); !strings.Contains(body, tc.want) {
				t.Fatalf("body lacks %q", tc.want)
			}
			assertNoSecrets(t, "422 page", res.body)
			if !bytes.Equal(e.file("server_cfg.ini"), readFixture(t, "server_cfg.ini")) {
				t.Fatal("server_cfg.ini changed")
			}
			if _, err := os.Stat(filepath.Join(e.dir, "server_cfg.ini.bak")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("a rejected apply left a backup: %v", err)
			}
		})
	}
}

func TestConfigPostsNeedProofOfOrigin(t *testing.T) {
	cases := []struct {
		name string
		edit func(*http.Request, url.Values)
		code int
	}{
		{"wrong token", func(r *http.Request, f url.Values) {}, http.StatusForbidden},
		{"cross-site", func(r *http.Request, f url.Values) { r.Header.Set("Sec-Fetch-Site", "cross-site") }, http.StatusForbidden},
		{"foreign origin", func(r *http.Request, f url.Values) {
			r.Header.Del("Sec-Fetch-Site")
			r.Header.Set("Origin", "https://evil.example")
		}, http.StatusForbidden},
		{"rebound host", func(r *http.Request, f url.Values) {
			r.Host = "evil.example:8080"
			r.Header.Set("Origin", "http://evil.example:8080")
		}, http.StatusMisdirectedRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newConfigEnv(t)
			for _, path := range []string{"/config/apply", "/config/restore"} {
				form := with(validForm(), "track", "ks_vallelunga/extended_circuit")
				if tc.name == "wrong token" {
					form.Set("csrf", "not-the-token")
				}
				req := e.postFormReq(path, form)
				tc.edit(req, form)
				if res := e.do(req); res.code != tc.code {
					t.Fatalf("%s: code = %d, want %d", path, res.code, tc.code)
				}
			}
			if !bytes.Equal(e.file("server_cfg.ini"), readFixture(t, "server_cfg.ini")) {
				t.Fatal("server_cfg.ini changed")
			}
		})
	}
}

func TestConfigApplyWhileStoppedSaves(t *testing.T) {
	e := newConfigEnv(t)
	form := with(with(validForm(), "track", "ks_vallelunga/extended_circuit"), "name", "Van\x00City\n Night")
	form = with(form, "car", "bmw_m3_e30", "rip_car")
	res := e.apply(form)
	if res.code != http.StatusSeeOther || res.header.Get("Location") != "/?notice=config-saved" {
		t.Fatalf("apply: %d to %q", res.code, res.header.Get("Location"))
	}
	got := e.saved()
	if got.Track != "ks_vallelunga" || got.TrackLayout != "extended_circuit" || got.Name != "VanCity Night" ||
		strings.Join(got.Cars, ";") != "bmw_m3_e30;rip_car" {
		t.Fatalf("saved %+v", got.Match)
	}
	if !bytes.Equal(e.file("server_cfg.ini.bak"), readFixture(t, "server_cfg.ini")) {
		t.Fatal("server_cfg.ini.bak is not the previous file")
	}
	page := e.get("/?notice=config-saved").body
	for _, want := range []string{"Match config saved.", "Match config saved. Start the server to use it."} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if e.sup.Status().Gen != 0 {
		t.Fatal("applying while stopped started the server")
	}
}

func TestConfigApplyWhileRunningRestartsAndPausesLifecycleButtons(t *testing.T) {
	e := newConfigEnv(t)
	p := e.running()
	res := e.apply(with(validForm(), "track", "ks_vallelunga/extended_circuit"))
	if res.code != http.StatusSeeOther || res.header.Get("Location") != "/?notice=config-restarting" {
		t.Fatalf("apply: %d to %q", res.code, res.header.Get("Location"))
	}
	<-p.Terminated()

	s := e.status()
	if s.Actions.Start || s.Actions.Stop || s.Actions.Retry || s.PollSeconds != 1 {
		t.Fatalf("status during the restart: actions %+v, poll %d; want none and the active poll", s.Actions, s.PollSeconds)
	}
	page := e.get("/").body
	if !strings.Contains(page, "Applying the new match config. The server is restarting; everyone connected must rejoin.") {
		t.Error("page does not say the restart is in progress")
	}
	if r := e.postJSONCode("stop"); r.code == http.StatusOK || !strings.Contains(r.body, "A match config change is in progress.") {
		t.Fatalf("stop during the restart: %d %s", r.code, r.body)
	}
	if again := e.apply(validForm()); again.code != http.StatusConflict {
		t.Fatalf("second apply during the restart: %d, want 409", again.code)
	}

	p.Exit(lc.ExitInfo{Code: 0, At: time.Now()})
	e.adapter.NextLaunch(t).Succeed().ReportReady()
	e.waitPhase(configapply.Restarted)
	if page := e.get("/").body; !strings.Contains(page, "The server restarted with the new match config.") {
		t.Error("page does not say the restart finished")
	}
	if got := e.saved(); got.Track != "ks_vallelunga" {
		t.Fatalf("TRACK = %q", got.Track)
	}
}

func TestFailedRestartOffersRestore(t *testing.T) {
	e := newConfigEnv(t)
	p := e.running()
	e.apply(with(validForm(), "track", "ks_vallelunga/extended_circuit"))
	<-p.Terminated()
	p.Exit(lc.ExitInfo{Code: 0, At: time.Now()})
	e.adapter.NextLaunch(t).Fail(errors.New("track not found"))
	e.waitPhase(configapply.RestartFailed)

	page := e.get("/").body
	for _, want := range []string{
		"The server did not come back with the new match config.",
		`action="/config/restore"`, "Restore previous config",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	res := e.do(e.postFormReq("/config/restore", url.Values{}))
	if res.code != http.StatusSeeOther || res.header.Get("Location") != "/?notice=config-restored" {
		t.Fatalf("restore: %d to %q", res.code, res.header.Get("Location"))
	}
	if !bytes.Equal(e.file("server_cfg.ini"), readFixture(t, "server_cfg.ini")) ||
		!bytes.Equal(e.file("entry_list.ini"), readFixture(t, "entry_list.ini")) {
		t.Fatal("restore did not bring back the previous files")
	}
	page = e.get("/").body
	if !strings.Contains(page, "Previous match config restored. The server failed; use Retry to start it with this config.") {
		t.Error("page does not say the restore happened")
	}
	if strings.Contains(page, `action="/config/restore"`) {
		t.Error("restore is still offered after restoring")
	}
}

func TestConfigScreensNeverShowSecrets(t *testing.T) {
	e := newConfigEnv(t)
	e.apply(with(validForm(), "track", "ks_vallelunga/extended_circuit"))
	for _, path := range []string{"/", "/config", "/api/status", "/api/content"} {
		assertNoSecrets(t, path, e.get(path).body)
	}
	if !bytes.Contains(e.file("server_cfg.ini"), []byte("PASSWORD=REDACTED")) {
		t.Fatal("the save dropped the passwords")
	}
}

func TestConfigPageExplainsWhatIsMissing(t *testing.T) {
	e := newEnv(t)
	if page := e.get("/config").body; !strings.Contains(page, "Start hostd with -server-cfg") {
		t.Errorf("without a config: %s", page)
	}
	if res := e.do(e.postReq("/config/apply", e.token())); res.code != http.StatusServiceUnavailable {
		t.Errorf("POST /config/apply without a config: %d, want 503", res.code)
	}
}

// Submitting the form twice, as a replayed or double-clicked confirmation does,
// saves once; the second changes nothing and restarts nothing.
func TestConfigApplyOfAnUnchangedMatchSavesAndRestartsNothing(t *testing.T) {
	e := newConfigEnv(t)
	form := with(validForm(), "name", "Replay Cup")
	if res := e.apply(form); res.code != http.StatusSeeOther || res.header.Get("Location") != "/?notice=config-saved" {
		t.Fatalf("first apply: %d to %q", res.code, res.header.Get("Location"))
	}
	saved := e.file("server_cfg.ini")
	res := e.apply(form)
	if res.code != http.StatusSeeOther || res.header.Get("Location") != "/?notice=config-unchanged" {
		t.Fatalf("second apply: %d to %q", res.code, res.header.Get("Location"))
	}
	if !bytes.Equal(e.file("server_cfg.ini"), saved) || e.applier.Busy() || e.sup.Status().Gen != 0 {
		t.Fatal("an unchanged apply wrote the file or touched the server")
	}
	if page := e.get("/?notice=config-unchanged").body; !strings.Contains(page, "No changes") {
		t.Error("the screen does not say there were no changes")
	}
}

func TestSavingTheLocalFormKeepsAI(t *testing.T) {
	e := newConfigEnv(t)
	m, err := e.applier.Current()
	if err != nil {
		t.Fatal(err)
	}
	m.MaxClients, m.AI = 10, &servercfg.AISetup{Slots: 2, Difficulty: "Hard"}
	if problems, applyErr := e.applier.Apply(t.Context(), m); applyErr != nil || len(problems) != 0 {
		t.Fatalf("seed AI: %v, %v", problems, applyErr)
	}
	form := with(validForm(), "max_clients", "10")
	form = with(form, "name", "Renamed")
	if res := e.apply(form); res.code != http.StatusSeeOther {
		t.Fatalf("apply = %d", res.code)
	}
	got, err := e.applier.Current()
	if err != nil || got.Name != "Renamed" || got.AI == nil || got.AI.Slots != 2 || got.AI.Difficulty != "Hard" {
		t.Fatalf("after the local form: %+v, %v; want AI still on", got, err)
	}
}
