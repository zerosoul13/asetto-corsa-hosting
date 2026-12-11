package process_test

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"regexp"
	"sync"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/process"
)

func TestNewRejectsInvalidConfig(t *testing.T) {
	abs, err := filepath.Abs("acServer")
	if err != nil {
		t.Fatal(err)
	}
	for name, cfg := range map[string]process.Config{
		"empty path":     {},
		"relative path":  {Path: "acServer"},
		"negative grace": {Path: abs, StopGrace: -time.Second},
		"negative ready timeout": {
			Path: abs, ReadyPattern: regexp.MustCompile("ready"), ReadyTimeout: -time.Second,
		},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := process.New(cfg); err == nil {
				t.Fatal("New accepted an invalid config")
			}
		})
	}
}

func TestLaunchReportsExitCode(t *testing.T) {
	before := time.Now()
	h := launch(t, helper(t, 0, "exit", "3"))
	e := waitExit(t, h)
	after := time.Now()

	if e.Code != 3 || e.Err != nil {
		t.Fatalf("exit = %d (%v), want 3 (nil)", e.Code, e.Err)
	}
	if e.At.Before(before) || e.At.After(after) {
		t.Fatalf("exit at %v, want within [%v, %v]", e.At, before, after)
	}
}

func TestLaunchMissingExecutable(t *testing.T) {
	a, err := process.New(process.Config{Path: filepath.Join(t.TempDir(), "missing")})
	if err != nil {
		t.Fatal(err)
	}
	h, err := a.Launch(context.Background())
	if !errors.Is(err, fs.ErrNotExist) || h != nil {
		t.Fatalf("Launch = %v, %v; want nil, fs.ErrNotExist", h, err)
	}
}

// A missing executable would fail with fs.ErrNotExist if Launch tried to start
// it, so context.Canceled shows Launch gave up before starting anything.
func TestLaunchCancelledContextStartsNothing(t *testing.T) {
	a, err := process.New(process.Config{Path: filepath.Join(t.TempDir(), "missing")})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	h, err := a.Launch(ctx)
	if !errors.Is(err, context.Canceled) || h != nil {
		t.Fatalf("Launch = %v, %v; want nil, context.Canceled", h, err)
	}
}

func TestWaitIsRepeatableAndConcurrent(t *testing.T) {
	h := launch(t, helper(t, 0, "exit", "7"))

	const callers = 8
	exits := make(chan lifecycle.ExitInfo, callers)
	var wg sync.WaitGroup
	for range callers {
		wg.Add(1)
		go func() { defer wg.Done(); exits <- h.Wait() }()
	}
	wg.Wait()
	close(exits)

	first := waitExit(t, h)
	if first.Code != 7 {
		t.Fatalf("exit code = %d, want 7", first.Code)
	}
	for e := range exits {
		if e != first {
			t.Fatalf("Wait = %+v, another call = %+v", e, first)
		}
	}
	if again := h.Wait(); again != first {
		t.Fatalf("repeat Wait = %+v, want %+v", again, first)
	}
}

func TestTerminateIsIdempotent(t *testing.T) {
	out := newReadiness()
	cfg := helper(t, time.Hour, "serve")
	cfg.Stdout = out
	h := launch(t, cfg)
	out.wait(t)

	if err := h.Terminate(); err != nil {
		t.Fatalf("first Terminate: %v", err)
	}
	if err := h.Terminate(); err != nil {
		t.Fatalf("second Terminate: %v", err)
	}
	waitExit(t, h)
}

func TestTerminateAfterExitIsHarmless(t *testing.T) {
	h := launch(t, helper(t, 0, "exit", "0"))
	want := waitExit(t, h)

	if err := h.Terminate(); err != nil {
		t.Fatalf("Terminate after exit: %v", err)
	}
	if got := h.Wait(); got != want {
		t.Fatalf("Wait after Terminate = %+v, want %+v", got, want)
	}
}
