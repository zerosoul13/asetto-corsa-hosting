package main

import (
	"testing"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/web"
)

func TestPlatformStatusKeepsAppdsPublicURL(t *testing.T) {
	for name, tc := range map[string]struct {
		steps func(p *platformStatus)
		want  string
	}{
		"present":                {steps: func(p *platformStatus) { p.link(true); p.portal("http://localhost:8190") }, want: "http://localhost:8190"},
		"absent, older appd":     {steps: func(p *platformStatus) { p.link(true) }},
		"kept while down":        {steps: func(p *platformStatus) { p.link(true); p.portal("http://localhost:8190"); p.link(false) }, want: "http://localhost:8190"},
		"cleared by a new link":  {steps: func(p *platformStatus) { p.link(true); p.portal("http://localhost:8190"); p.link(false); p.link(true) }},
		"replaced by a new link": {steps: func(p *platformStatus) { p.link(true); p.portal("http://a"); p.link(true); p.portal("https://b") }, want: "https://b"},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPlatformStatus("http://127.0.0.1:8190")
			tc.steps(p)
			v := p.View()
			if v.PortalURL != tc.want || v.URL != "http://127.0.0.1:8190" {
				t.Errorf("view = %+v, want PortalURL %q", v, tc.want)
			}
		})
	}
	var off *platformStatus
	off.portal("http://localhost:8190") // a hostd without -agent ignores it
	if v := off.View(); v.State != web.PlatformOff || v.PortalURL != "" {
		t.Errorf("off view = %+v", v)
	}
}
