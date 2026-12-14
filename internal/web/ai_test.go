package web_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/aidetect"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/configapply"
	lc "github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle/lifecycletest"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/web"
)

type fakeAI struct {
	mu    sync.Mutex
	cap   agent.AICapability
	err   error
	calls [][2]string
}

func (f *fakeAI) Capability() agent.AICapability {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cap
}

func (f *fakeAI) Copy(_ context.Context, track, layout string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, [2]string{track, layout})
	return f.err
}

func (f *fakeAI) copies() [][2]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([][2]string(nil), f.calls...)
}

// newAIEnv serves the screen over the servercfg fixture, whose match is the
// magione track with no layout.
func newAIEnv(t *testing.T, ai web.AIControl) *configEnv {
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
	applier := configapply.New(ctx, sup, configapply.Options{Dir: dir})
	t.Cleanup(func() { cancel(); applier.Wait(); <-done })
	h := web.NewHandler(sup, web.Options{
		Name: "acServer", Executable: "/srv/ac/acServer", Setup: applier, AI: ai,
		Content: func() web.ContentView { return web.ContentView{Inventory: testInventory} },
	})
	return &configEnv{env: &env{t: t, handler: h, sup: sup, adapter: a}, dir: dir, applier: applier}
}

func (e *configEnv) copyAI(form url.Values) response {
	e.t.Helper()
	return e.do(e.postFormReq("/ai/copy", form))
}

func TestAICardStates(t *testing.T) {
	ready := agent.AICapability{Available: true, ServerVersion: "0.0.54", Plugin: "0.7.0"}
	for _, tc := range []struct {
		name     string
		cap      agent.AICapability
		want     []string
		notWant  []string
		wantForm bool
	}{
		{"layout ready", withLayouts(ready, agent.AILayout{Track: "magione", Server: true, Game: true, Lines: 2}),
			[]string{"AI racing is available", "has an AI line on the server"}, []string{"has no AI line", "Copy AI line"}, false},
		{"missing on the server, in the game", withLayouts(ready, agent.AILayout{Track: "magione", Game: true}),
			[]string{"This layout has no AI line on the server.", "Copy AI line from your game install"}, []string{"AI is not available here"}, true},
		{"server line is for another layout", withLayouts(ready, agent.AILayout{Track: "magione", Game: true, Other: true}),
			[]string{"This layout has no AI line on the server.", "the server's AI line is for an unknown layout", "Copy AI line from your game install"}, nil, true},
		{"missing everywhere", withLayouts(ready, agent.AILayout{Track: "other", Server: true}),
			[]string{"This track has no AI line. AI is not available here."}, []string{"Copy AI line"}, false},
		{"other layout only", withLayouts(ready, agent.AILayout{Track: "magione", Layout: "gp", Game: true}),
			[]string{"This track has no AI line. AI is not available here."}, []string{"Copy AI line"}, false},
		{"plugin missing", agent.AICapability{Reason: "RubberbandPlugin not installed", ServerVersion: "0.0.54"},
			[]string{"AI racing is not available", "RubberbandPlugin not installed"}, []string{"AI racing is available"}, false},
		{"plugin missing but the game has the line", agent.AICapability{Reason: "RubberbandPlugin not installed", Layouts: []agent.AILayout{{Track: "magione", Game: true}}},
			[]string{"RubberbandPlugin not installed", "Copy AI line from your game install"}, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newAIEnv(t, &fakeAI{cap: tc.cap})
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
			if has := strings.Contains(body, `action="/ai/copy"`); has != tc.wantForm {
				t.Errorf("copy form present = %t, want %t", has, tc.wantForm)
			}
		})
	}
}

func withLayouts(c agent.AICapability, l ...agent.AILayout) agent.AICapability {
	c.Layouts = l
	return c
}

func TestNoAICardWithoutAnAIControl(t *testing.T) {
	e := newAIEnv(t, nil)
	if body := e.get("/").body; strings.Contains(body, "AI racing") || strings.Contains(body, "/ai/copy") {
		t.Fatal("the AI card shows without hostd AI support")
	}
	res := e.copyAI(url.Values{"track": {"magione"}})
	if res.code != 303 || !strings.Contains(res.header.Get("Location"), "notice=ai-off") {
		t.Fatalf("copy with no AI control = %d %s", res.code, res.header.Get("Location"))
	}
}

func TestAICopyPostsTheLayoutAndRedirectsWithANotice(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		key  string
	}{
		{"copied", nil, "ai-copied"},
		{"no source", aidetect.ErrNoSource, "ai-no-source"},
		{"exists", aidetect.ErrExists, "ai-exists"},
		{"unsafe", aidetect.ErrUnsafe, "ai-refused"},
		{"invalid", aidetect.ErrInvalidName, "ai-refused"},
		{"wrapped", fmt.Errorf("copy: %w", aidetect.ErrNoSource), "ai-no-source"},
		{"other", errors.New("disk full"), "ai-failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeAI{cap: withLayouts(agent.AICapability{Available: true}, agent.AILayout{Track: "ks_silverstone", Layout: "gp", Game: true}), err: tc.err}
			e := newAIEnv(t, f)
			res := e.copyAI(url.Values{"track": {"ks_silverstone"}, "layout": {"gp"}})
			if res.code != 303 || res.header.Get("Location") != "/?notice="+tc.key {
				t.Fatalf("response = %d %s, want /?notice=%s", res.code, res.header.Get("Location"), tc.key)
			}
			if got := f.copies(); len(got) != 1 || got[0] != [2]string{"ks_silverstone", "gp"} {
				t.Fatalf("copies = %v", got)
			}
			if page := e.get("/?notice=" + tc.key).body; strings.Contains(page, "disk full") {
				t.Fatal("the error text reached the page")
			}
		})
	}
}

func TestAICopyNeedsProofOfOrigin(t *testing.T) {
	f := &fakeAI{}
	e := newAIEnv(t, f)
	good := e.postFormReq("/ai/copy", url.Values{"track": {"magione"}})

	noToken := e.postFormReq("/ai/copy", url.Values{"track": {"magione"}, "csrf": {"stale"}})
	cross := e.postFormReq("/ai/copy", url.Values{"track": {"magione"}})
	cross.Header.Set("Sec-Fetch-Site", "cross-site")
	if res := e.do(noToken); res.code != 403 {
		t.Errorf("stale token = %d", res.code)
	}
	if res := e.do(cross); res.code != 403 {
		t.Errorf("cross-site = %d", res.code)
	}
	if len(f.copies()) != 0 {
		t.Fatal("a forged request copied")
	}
	if res := e.do(good); res.code != 303 {
		t.Errorf("good request = %d", res.code)
	}
}
