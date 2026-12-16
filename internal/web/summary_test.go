package web_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/configapply"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/web"
)

// staticSetup is a Setup that reports one match, or fails to read it.
type staticSetup struct {
	match  servercfg.Match
	err    error
	report configapply.Report
}

func (s staticSetup) Current() (servercfg.Match, error) { return s.match, s.err }
func (staticSetup) Apply(context.Context, servercfg.Match) ([]string, error) {
	return nil, errors.New("not in this test")
}
func (staticSetup) Restore(context.Context) error { return errors.New("not in this test") }
func (s staticSetup) Report() configapply.Report  { return s.report }
func (staticSetup) Busy() bool                    { return false }

func TestPortalBannerLinksThePairedPortal(t *testing.T) {
	e := newEnvWith(t, web.Options{Platform: func() web.Platform {
		return web.Platform{State: web.PlatformConnected, URL: "https://appd.example.com"}
	}})
	page := e.get("/").body
	for _, want := range []string{
		"Manage this server in your portal",
		`href="https://appd.example.com/portal/servers"`,
		`data-portal-state="connected"`,
		"(opens in a new tab)",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(page, "-agent https://your-portal-address") {
		t.Error("a paired hostd must not show the pairing steps")
	}
}

func TestPortalBannerShowsPairingStepsWhenUnpaired(t *testing.T) {
	page := newEnv(t).get("/").body
	for _, want := range []string{"Manage this server in your portal", "not paired with a portal yet", "-agent https://your-portal-address", "Add server"} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(page, "/portal/servers") {
		t.Error("an unpaired hostd has no portal to link")
	}
}

func TestPortalBannerShowsThePairingCode(t *testing.T) {
	page := newEnvWith(t, web.Options{Platform: func() web.Platform {
		return web.Platform{State: web.PlatformPairing, URL: "https://appd.example.com", Code: "ABCD-EFGH"}
	}}).get("/").body
	if !strings.Contains(page, `<span class="num">ABCD-EFGH</span>`) || !strings.Contains(page, `data-portal-state="pairing"`) {
		t.Fatal("pairing must show the code in the banner")
	}
}

// field finds the dd after a dt on the page, tags stripped.
func field(t *testing.T, page, dt string) string {
	t.Helper()
	_, after, ok := strings.Cut(page, "<dt>"+dt+"</dt>")
	if !ok {
		t.Fatalf("page has no %q field", dt)
	}
	dd, _, _ := strings.Cut(after, "</dd>")
	var b strings.Builder
	in := false
	for _, r := range dd {
		switch {
		case r == '<':
			in = true
		case r == '>':
			in = false
		case !in:
			b.WriteRune(r)
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

func TestStatusFieldsRenderRealDataOrUnknown(t *testing.T) {
	beat := time.Date(2026, 12, 16, 9, 0, 15, 0, time.UTC)
	known := web.Options{
		Version: "v0.6.0",
		Players: func() (int, int, bool) { return 3, 18, true },
		Session: func() string { return "race" },
		Setup: staticSetup{match: servercfg.Match{
			Name: "Friday Cup", Track: "magione", Cars: []string{"ks_mazda_miata"}, MaxClients: 18,
			Race: &servercfg.RaceSession{Laps: 5}, AI: &servercfg.AISetup{Slots: 4, Difficulty: "hard"},
		}},
		AI:           &fakeAI{cap: agent.AICapability{ServerVersion: "0.0.54", Plugin: "1.0.0.0"}},
		ServerErrors: func() []web.LogLine { return []web.LogLine{{At: beat, Text: "[09:00:15 ERR] boom"}} },
		Platform: func() web.Platform {
			return web.Platform{State: web.PlatformConnected, URL: "https://appd.example.com", Since: beat, LastHeartbeat: beat}
		},
	}
	for name, tc := range map[string]struct {
		opts web.Options
		want map[string]string // dt to its text
		has  []string
	}{
		"everything known": {
			opts: known,
			want: map[string]string{
				"Players": "3 of 18", "Session": "Race", "Track": "magione", "Car": "ks_mazda_miata",
				"Player slots": "18", "Sessions": "Race: 5 laps", "AI opponents": "On 4 AI cars, hard difficulty",
				"hostd": "v0.6.0", "AssettoServer": "0.0.54", "RubberbandPlugin": "1.0.0.0",
				"Portal": "appd.example.com", "Connected": "since 09:00:15 UTC", "Last heartbeat": "at 09:00:15 UTC",
			},
			has: []string{"Friday Cup", "[09:00:15 ERR] boom"},
		},
		"nothing known": {
			opts: web.Options{},
			want: map[string]string{
				"Players": "Unknown", "Session": "Unknown", "hostd": "Unknown", "AssettoServer": "Unknown",
				"RubberbandPlugin": "Unknown", "Portal": "None", "Address": "Unknown",
			},
			has: []string{"hostd does not know where server_cfg.ini is", "hostd was started without a server config"},
		},
		"players unknown hides the session": {
			opts: web.Options{Players: func() (int, int, bool) { return 0, 0, false }, Session: func() string { return "race" }},
			want: map[string]string{"Players": "Unknown", "Session": "Unknown"},
		},
		"config unreadable": {
			opts: web.Options{Setup: staticSetup{err: errors.New("server_cfg.ini: permission denied")}},
			has:  []string{"Could not read the server config: server_cfg.ini: permission denied"},
		},
		"no errors yet": {
			opts: web.Options{ServerErrors: func() []web.LogLine { return nil }},
			has:  []string{"No errors since hostd started."},
		},
		"config change outcome": {
			opts: web.Options{Setup: staticSetup{report: configapply.Report{Phase: configapply.Restarted, At: beat}}},
			has:  []string{"The server restarted with the new match config.", `datetime="2026-12-16T09:00:15Z"`},
		},
	} {
		t.Run(name, func(t *testing.T) {
			page := newEnvWith(t, tc.opts).get("/").body
			for dt, want := range tc.want {
				if got := field(t, page, dt); got != want && !strings.HasPrefix(got, want) {
					t.Errorf("%s = %q, want %q", dt, got, want)
				}
			}
			for _, want := range tc.has {
				if !strings.Contains(page, want) {
					t.Errorf("page lacks %q", want)
				}
			}
		})
	}
}

func TestStatusAPICarriesPlayersSessionAndHeartbeat(t *testing.T) {
	beat := time.Date(2026, 12, 16, 9, 0, 15, 0, time.UTC)
	e := newEnvWith(t, web.Options{
		Players: func() (int, int, bool) { return 2, 8, true },
		Session: func() string { return "qualify" },
		Platform: func() web.Platform {
			return web.Platform{State: web.PlatformConnected, URL: "https://a.example", LastHeartbeat: beat}
		},
	})
	var got struct {
		Players, Session string
		Platform         struct{ LastHeartbeat time.Time }
	}
	if err := json.Unmarshal([]byte(e.get("/api/status").body), &got); err != nil {
		t.Fatal(err)
	}
	if got.Players != "2 of 8" || got.Session != "Qualify" || !got.Platform.LastHeartbeat.Equal(beat) {
		t.Fatalf("status = %+v", got)
	}
}

func TestMatchFormSitsBehindTheAdvancedDisclosure(t *testing.T) {
	page := newEnvWith(t, web.Options{Setup: staticSetup{}}).get("/").body
	adv := strings.Index(page, "Advanced (offline fallback)")
	link := strings.Index(page, `href="/config"`)
	if adv < 0 || link < adv || !strings.Contains(page, `<details class="advanced"`) {
		t.Fatalf("the match setup link must sit inside the Advanced disclosure (advanced at %d, link at %d)", adv, link)
	}
}
