package web_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/web"
)

func TestPlatformLineForEachState(t *testing.T) {
	for name, tc := range map[string]struct {
		platform web.Platform
		state    string
		text     string
	}{
		"not configured": {web.Platform{State: web.PlatformOff}, "off", "Not configured. Start hostd with -agent"},
		"pairing":        {web.Platform{State: web.PlatformPairing, Code: "ABCD-EFGH", URL: "https://appd.example.com"}, "pairing", "Waiting for pairing. Enter code ABCD-EFGH in the portal."},
		"connected":      {web.Platform{State: web.PlatformConnected, URL: "https://appd.example.com"}, "connected", "Connected to https://appd.example.com"},
		"disconnected":   {web.Platform{State: web.PlatformDisconnected, URL: "https://appd.example.com"}, "disconnected", "Disconnected, retrying"},
		"pairing failed": {web.Platform{State: web.PlatformFailed, Reason: "agent URL must be https"}, "failed", "Pairing failed: agent URL must be https. Restart hostd to get a new code."},
		"unknown state":  {web.Platform{State: "bogus"}, "off", "Not configured."},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnvWith(t, web.Options{Platform: func() web.Platform { return tc.platform }})
			page := e.get("/").body
			for _, want := range []string{"<dt>Platform</dt>", tc.text, `data-platform-state="` + tc.state + `"`, `data-platform="` + tc.text} {
				if !strings.Contains(page, want) {
					t.Errorf("page lacks %q", want)
				}
			}
			var got struct{ Platform struct{ State, Text string } }
			if err := json.Unmarshal([]byte(e.get("/api/status").body), &got); err != nil {
				t.Fatal(err)
			}
			if got.Platform.State != tc.state || !strings.Contains(got.Platform.Text, tc.text) {
				t.Errorf("status platform = %+v", got.Platform)
			}
		})
	}
}

func TestPlatformLineWithoutProviderReadsNotConfigured(t *testing.T) {
	page := newEnv(t).get("/").body
	if !strings.Contains(page, "Not configured. Start hostd with -agent") {
		t.Fatal("no provider must read as not configured")
	}
}

func TestPlatformLineEscapesEverything(t *testing.T) {
	e := newEnvWith(t, web.Options{Platform: func() web.Platform {
		return web.Platform{State: web.PlatformPairing, Code: `<script>alert("x")</script>`}
	}})
	page := e.get("/").body
	if strings.Contains(page, "<script>alert") {
		t.Fatal("the pairing code was rendered unescaped")
	}
	if !strings.Contains(page, "&lt;script&gt;") {
		t.Fatal("the escaped code is missing")
	}
	e = newEnvWith(t, web.Options{Platform: func() web.Platform {
		return web.Platform{State: web.PlatformConnected, URL: `https://a.example/"><img src=x>`}
	}})
	if page = e.get("/").body; strings.Contains(page, `"><img src=x>`) {
		t.Fatal("the appd URL was rendered unescaped")
	}
}
