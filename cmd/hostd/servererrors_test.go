package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestServerErrorsKeepErrorLinesNewestFirst(t *testing.T) {
	errs := newServerErrors()
	at := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	errs.now = func() time.Time { return at }
	var out bytes.Buffer
	w := errs.writer(&out, false)
	input := "[09:00:00 INF] Starting update loop\n" +
		"[09:00:01 ERR] first\n" +
		"\x1b[31m[09:00:02 FTL] second\x1b[0m\n" +
		"[09:00:03 WRN] not an error\n" +
		"ERR] no bracket\n" +
		"plain text ERR line\n" +
		"[09:00:04 ERR] split "
	if _, err := w.Write([]byte(input)); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("across writes\n")); err != nil {
		t.Fatal(err)
	}
	if out.String() != input+"across writes\n" {
		t.Fatalf("passed through %q", out.String())
	}
	got := errs.Recent()
	want := []string{"[09:00:04 ERR] split across writes", "[09:00:02 FTL] second", "[09:00:01 ERR] first"}
	if len(got) != len(want) {
		t.Fatalf("got %d lines: %+v", len(got), got)
	}
	for i, l := range got {
		if l.Text != want[i] || !l.At.Equal(at) {
			t.Errorf("line %d = %+v, want %q at %v", i, l, want[i], at)
		}
	}
}

func TestServerErrorsFromStderrKeepEveryLineAndOnlyTheLastFive(t *testing.T) {
	errs := newServerErrors()
	w := errs.writer(&bytes.Buffer{}, true)
	for i := range 7 {
		_, _ = w.Write([]byte("crash " + string(rune('a'+i)) + "\n"))
	}
	_, _ = w.Write([]byte("   \n"))
	got := errs.Recent()
	if len(got) != keptServerErrors || got[0].Text != "crash g" || got[4].Text != "crash c" {
		t.Fatalf("got %+v", got)
	}
}

func TestServerErrorsBoundLongLines(t *testing.T) {
	errs := newServerErrors()
	w := errs.writer(&bytes.Buffer{}, true)
	_, _ = w.Write([]byte(strings.Repeat("x", maxErrorLine+10) + "\n"))
	_, _ = w.Write([]byte(strings.Repeat("y", maxInviteLine+1) + "\nkept\n"))
	got := errs.Recent()
	if len(got) != 2 || got[0].Text != "kept" || []rune(got[1].Text)[maxErrorLine] != '…' || len([]rune(got[1].Text)) != maxErrorLine+1 {
		t.Fatalf("got %d lines; first %q", len(got), got[0].Text)
	}
}

type shortWriter struct{}

func (shortWriter) Write(p []byte) (int, error) { return len(p) / 2, errors.New("short") }

func TestServerErrorsScanOnlyWhatWasWritten(t *testing.T) {
	errs := newServerErrors()
	w := errs.writer(shortWriter{}, true)
	n, err := w.Write([]byte("lost\nalso lost\n"))
	if n != 7 || err == nil {
		t.Fatalf("n, err = %d, %v", n, err)
	}
	if got := errs.Recent(); len(got) != 1 || got[0].Text != "lost" {
		t.Fatalf("got %+v", got)
	}
}
