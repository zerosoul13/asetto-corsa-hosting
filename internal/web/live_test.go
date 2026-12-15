package web_test

import (
	"strings"
	"testing"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/web"
)

func TestLiveControlsCard(t *testing.T) {
	for _, tc := range []struct {
		name    string
		live    func() agent.LiveControls
		want    []string
		notWant []string
	}{
		{"off by default: no card", nil, nil, []string{"Live controls"}},
		{"available lists the actions", func() agent.LiveControls {
			return agent.LiveControls{Available: true, Actions: []string{"settime", "say"}}
		}, []string{"Live controls are on", "settime", "say"}, []string{"Live controls off"}},
		{"nothing to say: no card", func() agent.LiveControls { return agent.LiveControls{} }, nil, []string{"Live controls"}},
		{"unavailable says why", func() agent.LiveControls {
			return agent.LiveControls{Reason: "Live controls off: RCON port 8082 is reachable from the tailnet (no Windows Firewall block rule)"}
		}, []string{"Live controls off: RCON port 8082 is reachable from the tailnet"}, []string{"Live controls are on"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnvWith(t, web.Options{Name: "acServer", Executable: "/srv/ac/acServer", Live: tc.live})
			body := e.get("/").body
			for _, s := range tc.want {
				if !strings.Contains(body, s) {
					t.Errorf("page lacks %q", s)
				}
			}
			for _, s := range tc.notWant {
				if strings.Contains(body, s) {
					t.Errorf("page has %q", s)
				}
			}
		})
	}
}
