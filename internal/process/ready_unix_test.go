//go:build unix

package process_test

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/process"
)

var serverReady = regexp.MustCompile(`^SERVER READY$`)

// output is a concurrency-safe Stdout or Stderr writer that keeps every byte
// and closes Seen once the output contains want.
type output struct {
	mu   sync.Mutex
	b    strings.Builder
	want string
	seen chan struct{}
	once sync.Once
}

func newOutput(want string) *output { return &output{want: want, seen: make(chan struct{})} }

func (o *output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.b.Write(p)
	if strings.Contains(o.b.String(), o.want) {
		o.once.Do(func() { close(o.seen) })
	}
	return len(p), nil
}

func (o *output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.b.String()
}

func isClosed(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

// settleGoroutines fails the test unless the goroutine count returns to
// baseline.
func settleGoroutines(t *testing.T, baseline int) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for runtime.NumGoroutine() > baseline {
		if time.Now().After(deadline) {
			t.Fatalf("goroutines = %d after exit, want %d", runtime.NumGoroutine(), baseline)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestReadyOnlyAfterMatchingLine(t *testing.T) {
	baseline := runtime.NumGoroutine()
	release := filepath.Join(t.TempDir(), "release")
	if err := syscall.Mkfifo(release, 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr := newOutput("booting\r\n"), newOutput("warming up\n")
	cfg := helper(t, time.Hour, "boot", release)
	cfg.Stdout, cfg.Stderr = stdout, stderr
	cfg.ReadyPattern = serverReady
	h := launch(t, cfg)

	closedWithin(t, stdout.seen, "boot line on stdout")
	closedWithin(t, stderr.seen, "boot line on stderr")
	if isClosed(h.Ready()) {
		t.Fatal("Ready closed before a line matched")
	}

	// Opening the FIFO blocks until the helper opens it; closing it releases
	// the helper.
	f, err := os.OpenFile(release, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	closedWithin(t, h.Ready(), "Ready after the matching line")

	if err := h.Terminate(); err != nil {
		t.Fatal(err)
	}
	if e := waitExit(t, h); e.Code != 0 || e.Err != nil {
		t.Fatalf("exit = %d (%v), want 0 (nil)", e.Code, e.Err)
	}
	if got, want := stdout.String(), "booting\r\ntail without newline"; got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
	if got, want := stderr.String(), "warming up\nSERVER READY\r\n"; got != want {
		t.Fatalf("stderr = %q, want %q", got, want)
	}
	settleGoroutines(t, baseline)
}

func TestHugeLineDoesNotWedgeTheProbe(t *testing.T) {
	stdout := newOutput("SERVER READY\n")
	cfg := helper(t, time.Hour, "flood")
	cfg.Stdout = stdout
	cfg.ReadyPattern = serverReady
	h := launch(t, cfg)

	closedWithin(t, h.Ready(), "Ready after a 1 MiB line")
	closedWithin(t, stdout.seen, "ready line on stdout")
	if want := strings.Repeat("x", 1<<20) + "\nSERVER READY\n"; stdout.String() != want {
		t.Fatalf("stdout has %d bytes, want the %d written", len(stdout.String()), len(want))
	}
}

func TestNotReadyInTimeIsKilled(t *testing.T) {
	const readyTimeout = 300 * time.Millisecond
	baseline := runtime.NumGoroutine()
	cfg := helper(t, time.Hour, "serve") // prints "ready", which does not match
	cfg.ReadyPattern = serverReady
	cfg.ReadyTimeout = readyTimeout
	start := time.Now()
	h := launch(t, cfg)

	e := waitExit(t, h)
	if !errors.Is(e.Err, process.ErrNotReady) || e.Code != -1 {
		t.Fatalf("exit = %d (%v), want -1 with ErrNotReady", e.Code, e.Err)
	}
	if got, want := e.Err.Error(), "not ready within 0.3s"; got != want {
		t.Fatalf("exit error = %q, want %q", got, want)
	}
	if took := e.At.Sub(start); took < readyTimeout {
		t.Fatalf("killed after %v, want at least %v", took, readyTimeout)
	}
	if isClosed(h.Ready()) {
		t.Fatal("Ready closed for a process that never matched")
	}
	settleGoroutines(t, baseline)
}

// A grandchild that inherits the output pipe must not keep Wait from
// returning after the process itself has exited.
func TestWaitReturnsWhileAGrandchildHoldsTheOutput(t *testing.T) {
	cfg := helper(t, time.Hour, "orphan")
	cfg.Stdout = newOutput(".")
	h := launch(t, cfg)

	if e := waitExit(t, h); e.Code != 0 {
		t.Fatalf("exit code = %d, want 0", e.Code)
	}
}

func TestReadyIsClosedAtOnceWithoutAPattern(t *testing.T) {
	cfg := helper(t, time.Hour, "serve")
	h := launch(t, cfg)
	if !isClosed(h.Ready()) {
		t.Fatal("Ready not closed for a process with no readiness probe")
	}
}

func closedWithin(t *testing.T, c <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-c:
	case <-time.After(timeout):
		t.Fatalf("%s did not happen", what)
	}
}
