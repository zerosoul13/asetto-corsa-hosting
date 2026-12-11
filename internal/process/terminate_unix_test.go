//go:build unix

package process_test

import (
	"runtime"
	"testing"
	"time"
)

func TestTerminateStopsGracefully(t *testing.T) {
	baseline := runtime.NumGoroutine()
	out := newReadiness()
	cfg := helper(t, time.Hour, "serve")
	cfg.Stdout = out
	h := launch(t, cfg)
	out.wait(t)

	if err := h.Terminate(); err != nil {
		t.Fatalf("Terminate: %v", err)
	}
	if e := waitExit(t, h); e.Code != 0 || e.Err != nil {
		t.Fatalf("exit = %d (%v), want 0 (nil)", e.Code, e.Err)
	}

	// The kill timer is armed for an hour; it must end with the process.
	deadline := time.Now().Add(timeout)
	for runtime.NumGoroutine() > baseline {
		if time.Now().After(deadline) {
			t.Fatalf("goroutines = %d after exit, want %d", runtime.NumGoroutine(), baseline)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestTerminateKillsAfterGrace(t *testing.T) {
	const grace = 200 * time.Millisecond
	out := newReadiness()
	cfg := helper(t, grace, "stubborn")
	cfg.Stdout = out
	h := launch(t, cfg)
	out.wait(t)

	start := time.Now()
	if err := h.Terminate(); err != nil {
		t.Fatalf("Terminate: %v", err)
	}
	if took := time.Since(start); took >= grace {
		t.Fatalf("Terminate blocked for %v", took)
	}
	if err := h.Terminate(); err != nil {
		t.Fatalf("second Terminate: %v", err)
	}

	e := waitExit(t, h)
	if e.Code != -1 || e.Err == nil {
		t.Fatalf("exit = %d (%v), want -1 with a signal error", e.Code, e.Err)
	}
	if took := e.At.Sub(start); took < grace {
		t.Fatalf("killed after %v, want at least %v", took, grace)
	}
}
