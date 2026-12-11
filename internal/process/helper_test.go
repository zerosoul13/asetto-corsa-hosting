package process_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/process"
)

// timeout bounds every wait in these tests.
const timeout = 5 * time.Second

const helperEnv = "GO_WANT_HELPER_PROCESS"

// helperLifetime bounds a blocking helper, so one orphaned by a crashed test
// binary does not outlive the run.
const helperLifetime = time.Minute

// TestHelperProcess is the child process the other tests launch. It does
// nothing unless helperEnv is set. Modes:
//
//	exit N    exit with code N
//	serve     print "ready", then exit 0 on SIGTERM
//	stubborn  ignore SIGTERM, print "ready", then block
//	boot F    print boot lines, read file F (a FIFO the test writes to release
//	          it), print "SERVER READY" and a partial line, then serve
//	flood     print a 1 MiB line, then "SERVER READY", then serve
//	orphan    start a grandchild that keeps stdout open, then exit 0
//	drip      write to stdout every 10ms until the write fails
//
// A blocking mode exits 101 after helperLifetime.
func TestHelperProcess(t *testing.T) {
	if os.Getenv(helperEnv) != "1" {
		return
	}
	args := os.Args
	for len(args) > 0 && args[0] != "--" {
		args = args[1:]
	}
	args = args[1:]

	switch args[0] {
	case "exit":
		code, _ := strconv.Atoi(args[1])
		os.Exit(code)
	case "serve":
		term := armTerm()
		fmt.Println("ready")
		serve(term)
	case "boot":
		term := armTerm()
		fmt.Print("booting\r\n")
		fmt.Fprint(os.Stderr, "warming up\n")
		if _, err := os.ReadFile(args[1]); err != nil {
			os.Exit(102)
		}
		fmt.Fprint(os.Stderr, "SERVER READY\r\n")
		fmt.Print("tail without newline")
		serve(term)
	case "flood":
		term := armTerm()
		fmt.Println(strings.Repeat("x", 1<<20))
		fmt.Println("SERVER READY")
		serve(term)
	case "orphan":
		exe, _ := os.Executable()
		grandchild := exec.CommandContext(context.Background(), exe, "-test.run=^TestHelperProcess$", "--", "drip")
		grandchild.Stdout = os.Stdout
		if err := grandchild.Start(); err != nil {
			os.Exit(102)
		}
		os.Exit(0)
	case "drip":
		// Ends with SIGPIPE once the pipe's reader is gone.
		for range helperLifetime / (10 * time.Millisecond) {
			fmt.Print(".")
			time.Sleep(10 * time.Millisecond)
		}
		os.Exit(101)
	case "stubborn":
		signal.Ignore(syscall.SIGTERM)
		fmt.Println("ready")
		time.Sleep(helperLifetime)
		os.Exit(101)
	}
	os.Exit(100)
}

// serve exits 0 on SIGTERM, or 101 after helperLifetime.
// armTerm catches SIGTERM. A mode calls it before printing anything the
// test waits for, so a Terminate sent right after that output cannot find
// the default handler and kill the helper with a signal.
func armTerm() <-chan os.Signal {
	term := make(chan os.Signal, 1)
	signal.Notify(term, syscall.SIGTERM)
	return term
}

func serve(term <-chan os.Signal) {
	select {
	case <-term:
		os.Exit(0)
	case <-time.After(helperLifetime):
		os.Exit(101)
	}
}

// helper returns a Config that launches this test binary in the given mode.
func helper(t *testing.T, grace time.Duration, mode ...string) process.Config {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return process.Config{
		Path:      exe,
		Args:      append([]string{"-test.run=^TestHelperProcess$", "--"}, mode...),
		Env:       append(os.Environ(), helperEnv+"=1", "GORACE=atexit_sleep_ms=0"),
		StopGrace: grace,
	}
}

// launch starts cfg and stops the process when the test ends.
func launch(t *testing.T, cfg process.Config) lifecycle.Handle {
	t.Helper()
	a, err := process.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	h, err := a.Launch(context.Background())
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	t.Cleanup(func() {
		h.Terminate()
		h.Wait()
	})
	return h
}

// waitExit returns the process's exit, failing the test if it takes too long.
func waitExit(t *testing.T, h lifecycle.Handle) lifecycle.ExitInfo {
	t.Helper()
	exited := make(chan lifecycle.ExitInfo, 1)
	go func() { exited <- h.Wait() }()
	select {
	case e := <-exited:
		return e
	case <-time.After(timeout):
		t.Fatal("process did not exit")
		return lifecycle.ExitInfo{}
	}
}

// readiness is a Stdout writer that closes Ready on the child's first output.
type readiness struct {
	once  sync.Once
	ready chan struct{}
}

func newReadiness() *readiness { return &readiness{ready: make(chan struct{})} }

func (r *readiness) Write(p []byte) (int, error) {
	r.once.Do(func() { close(r.ready) })
	return len(p), nil
}

func (r *readiness) wait(t *testing.T) {
	t.Helper()
	select {
	case <-r.ready:
	case <-time.After(timeout):
		t.Fatal("helper never reported ready")
	}
}
