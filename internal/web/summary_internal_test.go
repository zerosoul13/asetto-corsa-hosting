package web

import (
	"slices"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/content"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

func TestPortalViewForEachPlatformState(t *testing.T) {
	beat := time.Date(2026, 12, 16, 9, 0, 15, 0, time.UTC)
	for name, tc := range map[string]struct {
		in             Platform
		state, tone    string
		link, host     string
		plainHTTP      bool
		keepsHeartbeat bool
		code, reason   string
	}{
		"off":              {in: Platform{State: PlatformOff}, state: "off", tone: "idle"},
		"unknown is off":   {in: Platform{State: "bogus", URL: "https://appd.example"}, state: "off", tone: "idle"},
		"connected":        {in: Platform{State: PlatformConnected, URL: "https://appd.example", LastHeartbeat: beat}, state: "connected", tone: "ok", link: "https://appd.example/portal/servers", host: "appd.example", keepsHeartbeat: true},
		"trailing slash":   {in: Platform{State: PlatformConnected, URL: "https://user:secret@appd.example/base/?q=1#f"}, state: "connected", tone: "ok", link: "https://appd.example/base/portal/servers", host: "appd.example"},
		"tailnet http":     {in: Platform{State: PlatformDisconnected, URL: "http://box.tail1.ts.net:8090"}, state: "disconnected", tone: "bad", link: "http://box.tail1.ts.net:8090/portal/servers", host: "box.tail1.ts.net:8090", plainHTTP: true},
		"loopback http":    {in: Platform{State: PlatformConnected, URL: "http://127.0.0.1:8190"}, state: "connected", tone: "ok", link: "http://127.0.0.1:8190/portal/servers", host: "127.0.0.1:8190"},
		"pairing":          {in: Platform{State: PlatformPairing, URL: "https://appd.example", Code: "ABCD-EFGH"}, state: "pairing", tone: "busy", link: "https://appd.example/portal/servers", host: "appd.example", code: "ABCD-EFGH"},
		"failed":           {in: Platform{State: PlatformFailed, URL: "https://appd.example", Reason: "code\n expired"}, state: "failed", tone: "bad", link: "https://appd.example/portal/servers", host: "appd.example", reason: "code expired"},
		"no host, no link": {in: Platform{State: PlatformConnected, URL: "not a url"}, state: "connected", tone: "ok"},
		// issue #217: appd's public URL wins over the URL hostd dials, which
		// appd refuses sign-ins from.
		"public url":               {in: Platform{State: PlatformConnected, URL: "http://127.0.0.1:8190", PortalURL: "http://localhost:8190"}, state: "connected", tone: "ok", link: "http://localhost:8190/portal/servers", host: "localhost:8190"},
		"public url, https":        {in: Platform{State: PlatformConnected, URL: "http://box.tail1.ts.net:8090", PortalURL: "https://portal.example/base/"}, state: "connected", tone: "ok", link: "https://portal.example/base/portal/servers", host: "portal.example"},
		"public url, disconnected": {in: Platform{State: PlatformDisconnected, URL: "http://127.0.0.1:8190", PortalURL: "http://localhost:8190"}, state: "disconnected", tone: "bad", link: "http://localhost:8190/portal/servers", host: "localhost:8190"},
		"public url, off":          {in: Platform{State: PlatformOff, PortalURL: "http://localhost:8190"}, state: "off", tone: "idle"},
		"public url unusable":      {in: Platform{State: PlatformConnected, URL: "http://127.0.0.1:8190", PortalURL: "javascript:alert(1)"}, state: "connected", tone: "ok", link: "http://127.0.0.1:8190/portal/servers", host: "127.0.0.1:8190"},
	} {
		t.Run(name, func(t *testing.T) {
			v := newPortalView(tc.in)
			if v.State != tc.state || v.Tone != tc.tone || v.Link != tc.link || v.Host != tc.host || v.PlainHTTP != tc.plainHTTP || v.Code != tc.code || v.Reason != tc.reason {
				t.Errorf("view = %+v", v)
			}
			if got := !v.LastHeartbeat.IsZero(); got != tc.keepsHeartbeat {
				t.Errorf("heartbeat kept = %v, want %v", got, tc.keepsHeartbeat)
			}
		})
	}
}

func TestMatchViewNamesContentAndNeverGuesses(t *testing.T) {
	inv := content.Inventory{
		Cars:   []content.Car{{ID: "ks_mazda_miata", Name: "Mazda MX-5 NA"}},
		Tracks: []content.Track{{ID: "ks_nurburgring", Name: "Nürburgring", Layouts: []content.Layout{{ID: "gp", Name: "Grand Prix"}, {ID: "sprint", Name: "Sprint"}}}},
	}
	m := servercfg.Match{
		Name: "Cup", Track: "ks_nurburgring", TrackLayout: "gp", Cars: []string{"ks_mazda_miata", "mod_car"}, MaxClients: 12,
		Practice: &servercfg.TimedSession{Minutes: 1}, Qualify: &servercfg.TimedSession{Minutes: 10},
		Race: &servercfg.RaceSession{Laps: 1},
		AI:   &servercfg.AISetup{Slots: 3, Difficulty: "hard", Overtaking: true},
	}
	v := newMatchView(m, inv)
	want := matchView{
		Known: true, Name: "Cup", Track: named{"ks_nurburgring", "Nürburgring"}, Layout: named{"gp", "Grand Prix"},
		Cars:  []named{{"ks_mazda_miata", "Mazda MX-5 NA"}, {"mod_car", ""}},
		Slots: "12", Sessions: []string{"Practice: 1 minute", "Qualifying: 10 minutes", "Race: 1 lap"},
		AIOn: true, AI: "3 AI cars, hard difficulty, overtaking",
	}
	if v.Name != want.Name || v.Track != want.Track || v.Layout != want.Layout || !slices.Equal(v.Cars, want.Cars) || v.Slots != want.Slots || !slices.Equal(v.Sessions, want.Sessions) || v.AIOn != want.AIOn || v.AI != want.AI || !v.Known {
		t.Fatalf("view = %+v\nwant %+v", v, want)
	}

	bare := newMatchView(servercfg.Match{Track: "unknown_track", Race: &servercfg.RaceSession{Minutes: 20}, AI: &servercfg.AISetup{Slots: 1, Difficulty: "easy"}}, content.Inventory{})
	if bare.Track.Name != "" || bare.Slots != unknown || !slices.Equal(bare.Sessions, []string{"Race: 20 minutes"}) || bare.AI != "1 AI car, easy difficulty" {
		t.Fatalf("bare view = %+v", bare)
	}
	if off := newMatchView(servercfg.Match{Race: &servercfg.RaceSession{}, AI: &servercfg.AISetup{}}, inv); off.AIOn || off.AI != "" || !slices.Equal(off.Sessions, []string{"Race"}) {
		t.Fatalf("AI with no slots must read Off; got %+v", off)
	}
	if v := newMatchView(servercfg.Match{Track: "ks_nurburgring"}, inv); v.Layout.Name != "" {
		t.Fatalf("no layout must not borrow a name: %+v", v.Layout)
	}
}

func TestSummaryValuesAreRealOrUnknown(t *testing.T) {
	for _, tc := range []struct {
		name, got, want string
	}{
		{"players unknown", players(3, 18, false), unknown},
		{"players known", players(3, 18, true), "3 of 18"},
		{"players empty", players(0, 8, true), "0 of 8"},
		{"session unknown", sessionName(""), unknown},
		{"session", sessionName("race"), "Race"},
		{"plugin absent", pluginVersion(""), "Not installed"},
		{"plugin unreadable", pluginVersion("unknown"), unknown},
		{"plugin", pluginVersion("1.2.0"), "1.2.0"},
		{"empty", orUnknown(""), unknown},
		{"value", orUnknown("v1"), "v1"},
	} {
		if tc.got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, tc.got, tc.want)
		}
	}
}
