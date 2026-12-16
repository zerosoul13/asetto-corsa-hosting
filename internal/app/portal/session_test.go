package portal_test

import (
	"strings"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

// weekendConfig is a race weekend with practice, qualifying and a race.
func weekendConfig() agent.Config {
	c := raceConfig()
	c.Match.Qualify = &servercfg.TimedSession{Name: "Qualify", Minutes: 10, Open: true}
	return c
}

func TestCardShowsTheCurrentSessionOnlyWhileRunningAndKnown(t *testing.T) {
	raceOnly := raceConfig()
	raceOnly.Match.Practice = nil
	freeRoam := raceConfig()
	freeRoam.Match.Mode, freeRoam.Match.Race = servercfg.ModeFreeRoam, nil
	practiceAndRace := weekendConfig()
	practiceAndRace.Match.Qualify = nil
	// The arrows are hidden from screen readers, which hear "then" instead.
	const then = `<span aria-hidden="true"> → </span><span class="sr-only"> then </span>`
	const order = "Order: Practice" + then + "Qualifying" + then + "Race"
	for _, c := range []struct {
		name      string
		state     string
		session   string // "" reports none, as an older hostd
		cfg       *agent.Config
		wantNow   string // "" means no session line
		wantOrder bool
	}{
		{"practice in a weekend", "Running", agent.SessionPractice, ptr(weekendConfig()), "Practice", true},
		{"qualifying in a weekend", "Running", agent.SessionQualify, ptr(weekendConfig()), "Qualifying", true},
		{"race in a weekend", "Running", agent.SessionRace, ptr(weekendConfig()), "Race", true},
		{"current session not in the order", "Running", agent.SessionQualify, &practiceAndRace, "Qualifying", false},
		{"race without a config", "Running", agent.SessionRace, nil, "Race", false},
		{"race only", "Running", agent.SessionRace, &raceOnly, "Race", false},
		{"free roam", "Running", agent.SessionPractice, &freeRoam, "Practice", false},
		{"older hostd", "Running", "", ptr(weekendConfig()), "", false},
		{"stopped", "Stopped", agent.SessionRace, ptr(weekendConfig()), "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newServersEnv(t, true) // a member reads it too
			e.addServer("srv-1", "vm-1", 1)
			e.channel.report("srv-1", c.state, time.Now())
			if c.session != "" {
				e.channel.reportSession("srv-1", c.session)
			}
			if c.cfg != nil {
				e.channel.reportConfig("srv-1", *c.cfg)
			}
			_, page := e.get("/portal/servers", nil)
			fragment := e.getRec("/portal/servers/status?tenant=1", map[string]string{"HX-Request": "true"}).Body.String()
			for _, body := range []string{page, fragment} {
				hasLine := strings.Contains(body, `class="session-now"`)
				if hasLine != (c.wantNow != "") || c.wantNow != "" && !strings.Contains(body, "Session: <strong>"+c.wantNow+"</strong>") {
					t.Fatalf("session line, want %q: %s", c.wantNow, body)
				}
				if got := strings.Contains(body, "Order:"); got != c.wantOrder || got && !strings.Contains(body, order) {
					t.Fatalf("session order shown = %t, want %t: %s", got, c.wantOrder, body)
				}
			}
		})
	}
}
