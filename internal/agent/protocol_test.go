package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/servercfg"
)

func TestCodecRoundTrip(t *testing.T) {
	var wire bytes.Buffer
	w := NewCodec(nil, &wire)
	want := Frame{Type: TypeCommand, ID: "c1", Action: ActionStart}
	if err := w.Write(want); err != nil {
		t.Fatal(err)
	}
	got, err := NewCodec(&wire, nil).Read()
	if err != nil || got.Type != want.Type || got.ID != want.ID || got.Action != want.Action {
		t.Fatalf("Read = %+v, %v; want %+v", got, err, want)
	}
}

func TestCodecRejectsOversizedFrame(t *testing.T) {
	line := `{"type":"status","state":"` + strings.Repeat("x", MaxFrameBytes) + `"}` + "\n"
	_, err := NewCodec(strings.NewReader(line), nil).Read()
	if !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("err = %v, want ErrFrameTooLarge", err)
	}
}

func TestCodecRejectsMalformedAndTypelessFrames(t *testing.T) {
	for _, in := range []string{"not json\n", "{}\n", `{"type":""}` + "\n"} {
		if _, err := NewCodec(strings.NewReader(in), nil).Read(); err == nil {
			t.Errorf("Read(%q) accepted", in)
		}
	}
}

func TestCodecReadsSuccessiveFramesAndEOF(t *testing.T) {
	r := NewCodec(strings.NewReader(`{"type":"heartbeat"}`+"\n"+`{"type":"status","state":"Running"}`+"\n"), nil)
	for _, want := range []string{TypeHeartbeat, TypeStatus} {
		f, err := r.Read()
		if err != nil || f.Type != want {
			t.Fatalf("Read = %+v, %v; want type %s", f, err, want)
		}
	}
	if _, err := r.Read(); err == nil {
		t.Fatal("expected EOF")
	}
}

func TestCodecRoundTripsApplyMatchAndProblems(t *testing.T) {
	match := &servercfg.Match{
		Name: "Race night", Track: "monza", TrackLayout: "gp", Cars: []string{"car-a"},
		MaxClients: 12, Practice: &servercfg.TimedSession{Name: "Practice", Minutes: 10, Open: true},
		Qualify: &servercfg.TimedSession{Name: "Qualify", Minutes: 15},
		Race:    &servercfg.RaceSession{Name: "Race", Laps: 5, Minutes: 20, WaitSeconds: 30, Open: true},
	}
	var wire bytes.Buffer
	if err := NewCodec(nil, &wire).Write(Frame{
		Type: TypeCommand, ID: "apply-1", Action: ActionApply, Match: match,
	}); err != nil {
		t.Fatal(err)
	}
	got, err := NewCodec(&wire, nil).Read()
	if err != nil {
		t.Fatal(err)
	}
	if got.Type != TypeCommand || got.ID != "apply-1" || got.Action != ActionApply || !reflect.DeepEqual(got.Match, match) {
		t.Fatalf("apply frame = %+v; want match %+v", got, match)
	}

	var result bytes.Buffer
	if writeErr := NewCodec(nil, &result).Write(Frame{Type: TypeResult, ID: "apply-1", Problems: []string{"invalid match"}}); writeErr != nil {
		t.Fatal(writeErr)
	}
	got, err = NewCodec(&result, nil).Read()
	if err != nil || !reflect.DeepEqual(got.Problems, []string{"invalid match"}) {
		t.Fatalf("result = %+v, %v; want validation problems", got, err)
	}
}

func TestCodecRejectsUnknownAndOversizedApplyPayloadFields(t *testing.T) {
	longTrack, _ := json.Marshal(strings.Repeat("x", 257))
	tests := map[string]string{
		"unknown field": `{"type":"command","action":"apply","match":{"Track":"monza","Unexpected":true}}`,
		"too many cars": `{"type":"command","action":"apply","match":{"Cars":[` + strings.TrimSuffix(strings.Repeat(`"",`, 65), ",") + `]}}`,
		"long string":   `{"type":"command","action":"apply","match":{"Track":` + string(longTrack) + `}}`,
	}
	for name, payload := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := NewCodec(strings.NewReader(payload+"\n"), nil).Read(); err == nil {
				t.Fatal("Read accepted an invalid apply payload")
			}
		})
	}
}
