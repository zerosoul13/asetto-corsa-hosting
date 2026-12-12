package main

import (
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle/lifecycletest"
)

func writeCredentialFile(t *testing.T, content string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "agent-credential")
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReadAgentCredential(t *testing.T) {
	cred := strings.Repeat("ab", 4) + "." + strings.Repeat("cd", 22)
	got, err := readAgentCredential(writeCredentialFile(t, cred+"\n", 0o600))
	if err != nil || got != cred {
		t.Fatalf("got %q, %v; want %q", got, err, cred)
	}
	for _, in := range []string{cred + "\r\n", "  " + cred + " \t\n"} {
		if got, err = readAgentCredential(writeCredentialFile(t, in, 0o600)); err != nil || got != cred {
			t.Fatalf("%q: got %q, %v; want %q", in, got, err, cred)
		}
	}
	for _, in := range []string{"\n", "\r\n", "  \n", ""} {
		if _, err = readAgentCredential(writeCredentialFile(t, in, 0o600)); err == nil || !strings.Contains(err.Error(), "empty") {
			t.Fatalf("%q: error = %v, want one saying the file is empty", in, err)
		}
	}
	if _, err = readAgentCredential(filepath.Join(t.TempDir(), "absent")); err == nil {
		t.Fatal("a missing file must be refused")
	}
}

func TestReadAgentCredentialRefusesSharedFile(t *testing.T) {
	if os.PathSeparator == '\\' {
		t.Skip("file modes are not enforced on Windows")
	}
	cred := strings.Repeat("x", 40)
	_, err := readAgentCredential(writeCredentialFile(t, cred, 0o644))
	if err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("error = %v, want one asking for chmod 600", err)
	}
	if err != nil && strings.Contains(err.Error(), cred) {
		t.Fatal("error leaks the credential")
	}
}

// A container secret is mounted 0400 and owned by the non-root user hostd runs
// as (issue #129); Docker and Podman default to 0444, which hostd must refuse.
func TestReadAgentCredentialContainerSecretModes(t *testing.T) {
	if os.PathSeparator == '\\' {
		t.Skip("file modes are not enforced on Windows")
	}
	cred := strings.Repeat("z", 40)
	got, err := readAgentCredential(writeCredentialFile(t, cred, 0o400))
	if err != nil || got != cred {
		t.Fatalf("mode 0400: got %q, %v; want the credential", got, err)
	}
	path := writeCredentialFile(t, cred, 0o600)
	if chmodErr := os.Chmod(path, 0o444); chmodErr != nil {
		t.Fatal(chmodErr)
	}
	_, err = readAgentCredential(path)
	if err == nil || !strings.Contains(err.Error(), "0444") || !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("mode 0444: error = %v, want the permissions message naming 0444 and chmod 600", err)
	}
}

func TestParseConfigAgentFlags(t *testing.T) {
	base := []string{"-server-path", "/srv/ac/acServer"}
	credFile := writeCredentialFile(t, strings.Repeat("y", 40), 0o600)

	c, err := parseConfig(append(base, "-agent", "https://appd.example.com", "-agent-credential-file", credFile), io.Discard)
	if err != nil || c.agentURL != "https://appd.example.com" || c.agentCredential != strings.Repeat("y", 40) {
		t.Fatalf("got %+v, %v", c, err)
	}
	if c, err = parseConfig(base, io.Discard); err != nil || c.agentURL != "" {
		t.Fatalf("agent mode must be off by default: %+v, %v", c, err)
	}
	for name, args := range map[string][]string{
		"no credential file": {"-agent", "https://appd.example.com"},
		"credential only":    {"-agent-credential-file", credFile},
		"plain http":         {"-agent", "http://appd.example.com", "-agent-credential-file", credFile},
	} {
		if _, err := parseConfig(append(base, args...), io.Discard); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// With -agent set, startAgent runs the client in the background; its stop
// function must end it promptly even while appd is unreachable and the
// client is backing off.
func TestStartAgentRunsUntilStopped(t *testing.T) {
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close() // nothing listens: every dial is refused
	sup := lifecycle.New(lifecycletest.NewAdapter(t), slog.New(slog.DiscardHandler), time.Now)
	cfg := config{agentURL: "http://" + addr, agentCredential: strings.Repeat("ab", 4) + "." + strings.Repeat("cd", 22)}
	stop := startAgent(t.Context(), cfg, sup, nil, slog.New(slog.DiscardHandler))
	done := make(chan struct{})
	go func() { stop(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("stop did not return")
	}
}

func TestStartAgentIsANoOpWithoutAgentURL(t *testing.T) {
	stop := startAgent(t.Context(), config{}, nil, nil, slog.New(slog.DiscardHandler))
	stop() // must not block or panic
}
