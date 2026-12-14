package agent

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

func sampleAI() *AICapability {
	return &AICapability{
		Available: true, ServerVersion: "0.0.54", Plugin: "0.7.0",
		Layouts: []AILayout{
			{Track: "magione", Server: true, Game: true, Lines: 2},
			{Track: "ks_silverstone", Layout: "gp", Game: true, Other: true},
		},
	}
}

func TestAICapabilityRoundTripsOnTheConfigFrame(t *testing.T) {
	cfg := sampleConfig()
	cfg.AI = sampleAI()
	var wire bytes.Buffer
	if err := NewCodec(nil, &wire).Write(Frame{Type: TypeConfig, Config: &cfg}); err != nil {
		t.Fatal(err)
	}
	got, err := NewCodec(&wire, nil).Read()
	if err != nil || got.Config == nil || !reflect.DeepEqual(got.Config.AI, cfg.AI) {
		t.Fatalf("read = %+v, %v", got.Config, err)
	}
}

func TestConfigWithoutAIDecodesWithNilAI(t *testing.T) {
	// An older hostd sends no "ai" field.
	f, err := NewCodec(strings.NewReader(`{"type":"config","config":{"version":"v"}}`+"\n"), nil).Read()
	if err != nil || f.Config == nil || f.Config.AI != nil {
		t.Fatalf("read = %+v, %v", f.Config, err)
	}
	var wire bytes.Buffer
	cfg := sampleConfig()
	if err := NewCodec(nil, &wire).Write(Frame{Type: TypeConfig, Config: &cfg}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(wire.String(), `"ai"`) {
		t.Fatalf("a config with no AI wrote an ai field: %s", wire.String())
	}
}

func TestAICapabilityDecodeIsBoundedAndTolerant(t *testing.T) {
	many := strings.Repeat(`{"track":"t"},`, MaxAILayouts) + `{"track":"t"}`
	for name, line := range map[string]string{
		"not an object":  `{"type":"config","config":{"ai":"yes"}}`,
		"wrong type":     `{"type":"config","config":{"ai":{"available":"yes"}}}`,
		"layouts string": `{"type":"config","config":{"ai":{"layouts":"x"}}}`,
		"too many":       `{"type":"config","config":{"ai":{"layouts":[` + many + `]}}}`,
		"long reason":    `{"type":"config","config":{"ai":{"reason":"` + strings.Repeat("r", MaxAIReasonBytes+1) + `"}}}`,
		"long track":     `{"type":"config","config":{"ai":{"layouts":[{"track":"` + strings.Repeat("t", MaxAIStringBytes+1) + `"}]}}}`,
		"long version":   `{"type":"config","config":{"ai":{"server_version":"` + strings.Repeat("v", MaxAIStringBytes+1) + `"}}}`,
		"negative lines": `{"type":"config","config":{"ai":{"layouts":[{"track":"t","lines":-1}]}}}`,
		"huge lines":     `{"type":"config","config":{"ai":{"layouts":[{"track":"t","lines":9999}]}}}`,
	} {
		if _, err := NewCodec(strings.NewReader(line+"\n"), nil).Read(); !errors.Is(err, ErrBadFrame) {
			t.Errorf("%s: err = %v, want ErrBadFrame", name, err)
		}
	}
	line := `{"type":"config","config":{"ai":{"available":true,"future":1,"layouts":[{"track":"t","new":2}]}}}`
	f, err := NewCodec(strings.NewReader(line+"\n"), nil).Read()
	if err != nil || f.Config.AI == nil || !f.Config.AI.Available || len(f.Config.AI.Layouts) != 1 {
		t.Fatalf("unknown fields: %+v, %v", f.Config, err)
	}
}

func TestConfigBoundedClipsAI(t *testing.T) {
	c := sampleConfig()
	c.AI = &AICapability{
		Reason: strings.Repeat("é", 400), ServerVersion: strings.Repeat("v", 200), Plugin: strings.Repeat("p", 200),
	}
	for i := range MaxAILayouts + 10 {
		c.AI.Layouts = append(c.AI.Layouts, AILayout{Track: strings.Repeat("t", 200), Layout: strings.Repeat("l", 200), Lines: i - 5})
	}
	b := c.Bounded()
	if err := b.Validate(); err != nil {
		t.Fatalf("bounded config does not validate: %v", err)
	}
	if len(b.AI.Layouts) != MaxAILayouts || len(b.AI.Reason) > MaxAIReasonBytes || len(b.AI.Layouts[0].Track) > MaxAIStringBytes {
		t.Fatalf("not clipped: %d layouts, reason %d", len(b.AI.Layouts), len(b.AI.Reason))
	}
	for _, l := range b.AI.Layouts {
		if l.Lines < 0 || l.Lines > MaxAILines {
			t.Fatalf("lines %d out of range", l.Lines)
		}
	}
	if len(c.AI.Layouts) != MaxAILayouts+10 || len(c.AI.Reason) != 800 {
		t.Fatal("Bounded changed the original")
	}
}

func TestCopyAICommandRoundTrips(t *testing.T) {
	var wire bytes.Buffer
	if err := NewCodec(nil, &wire).Write(Frame{Type: TypeCommand, ID: "1", Action: ActionCopyAI, Track: "ks_silverstone", Layout: "gp"}); err != nil {
		t.Fatal(err)
	}
	got, err := NewCodec(&wire, nil).Read()
	if err != nil || got.Action != ActionCopyAI || got.Track != "ks_silverstone" || got.Layout != "gp" {
		t.Fatalf("read = %+v, %v", got, err)
	}
	long := `{"type":"command","action":"copy_ai","track":"` + strings.Repeat("t", MaxAIStringBytes+1) + `"}`
	if _, err := NewCodec(strings.NewReader(long+"\n"), nil).Read(); !errors.Is(err, ErrBadFrame) {
		t.Fatalf("long track: err = %v, want ErrBadFrame", err)
	}
}

func TestCopyAICommandRunsTheHookAndReportsTheConfigAgain(t *testing.T) {
	cmd := Frame{Type: TypeCommand, ID: "c1", Action: ActionCopyAI, Track: "magione"}
	url, configs, results := configServer(t, []Frame{cmd})
	var mu sync.Mutex
	var got [2]string
	copied := false
	c := configClient(url, func() (Config, bool) {
		mu.Lock()
		defer mu.Unlock()
		cfg := sampleConfig()
		cfg.AI = &AICapability{Available: true, Layouts: []AILayout{{Track: "magione", Server: copied}}}
		return cfg, true
	})
	c.AICopy = func(_ context.Context, track, layout string) error {
		mu.Lock()
		defer mu.Unlock()
		got, copied = [2]string{track, layout}, true
		return nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	go func() { _ = c.Run(ctx) }()

	select {
	case r := <-results:
		if !r.OK || r.ID != "c1" {
			t.Fatalf("result = %+v", r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no result")
	}
	mu.Lock()
	defer mu.Unlock()
	if got != [2]string{"magione", ""} {
		t.Fatalf("hook got %v", got)
	}
	_ = configs
}

func TestCopyAICommandWithoutAHookOrWithAnErrorFails(t *testing.T) {
	for name, hook := range map[string]func(context.Context, string, string) error{
		"no hook": nil,
		"error":   func(context.Context, string, string) error { return errors.New("no AI line to copy") },
	} {
		url, _, results := configServer(t, []Frame{{Type: TypeCommand, ID: "c1", Action: ActionCopyAI, Track: "magione"}})
		c := configClient(url, nil)
		c.AICopy = hook
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		go func() { _ = c.Run(ctx) }()
		select {
		case r := <-results:
			if r.OK || r.Error == "" {
				t.Errorf("%s: result = %+v, want a failure with a reason", name, r)
			}
		case <-time.After(5 * time.Second):
			t.Errorf("%s: no result", name)
		}
		cancel()
	}
}

func TestBoundedKeepsOtherAndTheFlags(t *testing.T) {
	in := AICapability{Layouts: []AILayout{{Track: "t", Layout: "l", Server: true, Game: true, Other: true, Lines: 3}}}
	if got := in.Bounded().Layouts[0]; got != in.Layouts[0] {
		t.Fatalf("Bounded changed a clean layout: %+v", got)
	}
}

func TestCopyAICommandRefusesBadNamesAndABusyApplier(t *testing.T) {
	for name, tc := range map[string]struct {
		track, layout string
		busy          bool
	}{
		"parent":       {"../x", "", false},
		"drive":        {"C:", "", false},
		"layout drive": {"magione", "C:", false},
		"slash":        {"a/b", "", false},
		"empty track":  {"", "", false},
		"busy":         {"magione", "", true},
	} {
		url, _, results := configServer(t, []Frame{{Type: TypeCommand, ID: "c1", Action: ActionCopyAI, Track: tc.track, Layout: tc.layout}})
		c := configClient(url, nil)
		called := false
		c.AICopy = func(context.Context, string, string) error { called = true; return nil }
		c.Applier = busyApplier{tc.busy}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		go func() { _ = c.Run(ctx) }()
		select {
		case r := <-results:
			if r.OK || r.Error == "" {
				t.Errorf("%s: result = %+v, want a refusal", name, r)
			}
		case <-time.After(5 * time.Second):
			t.Errorf("%s: no result", name)
		}
		cancel()
		if called {
			t.Errorf("%s: the copy ran", name)
		}
	}
}

type busyApplier struct{ busy bool }

func (busyApplier) Apply(context.Context, servercfg.Match) ([]string, error) { return nil, nil }
func (b busyApplier) Busy() bool                                             { return b.busy }

func TestBusyIgnoresNilAndNonReporters(t *testing.T) {
	var nilApplier *busyPtr
	for _, v := range []any{nil, nilApplier, struct{}{}, busyApplier{false}} {
		if Busy(v) {
			t.Errorf("Busy(%T) = true", v)
		}
	}
	if !Busy(busyApplier{true}) {
		t.Error("a busy applier was not busy")
	}
}

type busyPtr struct{}

func (*busyPtr) Busy() bool { panic("called on nil") }
