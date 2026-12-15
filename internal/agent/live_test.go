package agent

import (
	"bytes"
	"reflect"
	"strings"
	"testing"
)

func TestLiveControlsRoundTripsOnTheConfigFrame(t *testing.T) {
	cfg := sampleConfig()
	cfg.Live = &LiveControls{Available: true, Actions: []string{"settime", "say"}}
	var wire bytes.Buffer
	if err := NewCodec(nil, &wire).Write(Frame{Type: TypeConfig, Config: &cfg}); err != nil {
		t.Fatal(err)
	}
	got, err := NewCodec(&wire, nil).Read()
	if err != nil || got.Config == nil || !reflect.DeepEqual(got.Config.Live, cfg.Live) {
		t.Fatalf("read = %+v, %v", got.Config, err)
	}
}

func TestConfigWithoutLiveControlsWritesNoField(t *testing.T) {
	cfg := sampleConfig()
	var wire bytes.Buffer
	if err := NewCodec(nil, &wire).Write(Frame{Type: TypeConfig, Config: &cfg}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(wire.String(), "live_controls") {
		t.Fatalf("wire has live_controls: %s", wire.String())
	}
}

func TestLiveControlsValidateAndBound(t *testing.T) {
	long := strings.Repeat("x", MaxLiveReasonBytes+1)
	many := make([]string, MaxLiveActions+1)
	for i := range many {
		many[i] = "a"
	}
	bad := []LiveControls{
		{Reason: long},
		{Actions: many},
		{Actions: []string{strings.Repeat("a", MaxLiveActionBytes+1)}},
	}
	for i, l := range bad {
		if l.Validate() == nil {
			t.Errorf("case %d: Validate accepted %+v", i, l)
		}
		cfg := sampleConfig()
		cfg.Live = &l
		if cfg.Validate() == nil {
			t.Errorf("case %d: Config.Validate accepted it", i)
		}
		cfg = cfg.Bounded()
		if err := cfg.Validate(); err != nil {
			t.Errorf("case %d: Bounded is still invalid: %v", i, err)
		}
	}
	ok := LiveControls{Available: true, Actions: []string{"say"}}
	if ok.Validate() != nil {
		t.Error("Validate rejected a good capability")
	}
}
