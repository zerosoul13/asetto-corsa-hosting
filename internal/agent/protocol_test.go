package agent

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestCodecRoundTrip(t *testing.T) {
	var wire bytes.Buffer
	w := NewCodec(nil, &wire)
	want := Frame{Type: TypeCommand, ID: "c1", Action: ActionStart}
	if err := w.Write(want); err != nil {
		t.Fatal(err)
	}
	got, err := NewCodec(&wire, nil).Read()
	if err != nil || got != want {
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
