package agent

import (
	"bytes"
	"reflect"
	"strings"
	"testing"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

func TestRaceSessionsCapabilityRoundTripsOnTheConfigFrame(t *testing.T) {
	cfg := sampleConfig()
	cfg.RaceSessions = true
	var wire bytes.Buffer
	if err := NewCodec(nil, &wire).Write(Frame{Type: TypeConfig, Config: &cfg}); err != nil {
		t.Fatal(err)
	}
	got, err := NewCodec(&wire, nil).Read()
	if err != nil || got.Config == nil || !got.Config.RaceSessions {
		t.Fatalf("read = %+v, %v", got.Config, err)
	}
}

// An older appd reads a config without the field as no race sessions.
func TestConfigWithoutRaceSessionsWritesNoField(t *testing.T) {
	cfg := sampleConfig()
	var wire bytes.Buffer
	if err := NewCodec(nil, &wire).Write(Frame{Type: TypeConfig, Config: &cfg}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(wire.String(), "race_sessions") {
		t.Fatalf("wire has race_sessions: %s", wire.String())
	}
}

// An older hostd decodes the apply match strictly: a match without a mode and
// rules must carry neither field, and one with them must round-trip.
func TestApplyMatchCarriesModeAndRulesOnlyWhenSet(t *testing.T) {
	match := servercfg.Match{Name: "n", Track: "monza", Cars: []string{"car"}}
	var wire bytes.Buffer
	if err := NewCodec(nil, &wire).Write(Frame{Type: TypeCommand, ID: "c", Action: ActionApply, Match: &match}); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"mode"`, `"raceRules"`} {
		if strings.Contains(wire.String(), field) {
			t.Fatalf("wire has %s: %s", field, wire.String())
		}
	}

	match.Mode = servercfg.ModeFreeRoam
	match.Rules = &servercfg.RaceRules{RaceOpen: 1, ExtraLap: true, StartRule: 1, PitWindowStart: 2, PitWindowEnd: 4}
	wire.Reset()
	if err := NewCodec(nil, &wire).Write(Frame{Type: TypeCommand, ID: "c", Action: ActionApply, Match: &match}); err != nil {
		t.Fatal(err)
	}
	got, err := NewCodec(&wire, nil).Read()
	if err != nil || got.Match == nil || !reflect.DeepEqual(*got.Match, match) {
		t.Fatalf("read = %+v, %v; want %+v", got.Match, err, match)
	}
}

func TestValidateMatchBoundsTheMode(t *testing.T) {
	m := servercfg.Match{Mode: strings.Repeat("m", MaxMatchStringBytes+1)}
	if err := ValidateMatch(m); err == nil {
		t.Fatal("ValidateMatch accepted an oversized mode")
	}
}
