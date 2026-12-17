package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"runtime"
	"strings"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
)

// validateAgentFlags checks -agent and loads its credential. An explicit
// credential comes only from a file, like the admin password, so it never
// shows up in ps or a unit file. Without one, hostd uses the credential it
// stored the last time it paired, or pairs now.
func (c *config) validateAgentFlags() error {
	if c.agentURL == "" {
		return c.noAgentChecks()
	}
	if err := agent.ValidateURL(c.agentURL); err != nil {
		return fmt.Errorf("-agent: %w", err)
	}
	if c.agentCredentialFile == "" {
		return c.loadPairingState()
	}
	if c.agentStateDir != "" {
		return errors.New("-agent-state-dir is for pairing and cannot be combined with -agent-credential-file")
	}
	cred, err := readAgentCredential(c.agentCredentialFile)
	c.agentCredential = cred
	return err
}

// noAgentChecks refuses the agent flags that mean nothing without -agent.
func (c *config) noAgentChecks() error {
	if c.agentCredentialFile != "" {
		return errors.New("-agent-credential-file needs -agent")
	}
	if c.agentStateDir != "" {
		return errors.New("-agent-state-dir needs -agent")
	}
	return nil
}

// readAgentCredential returns the credential in path with one trailing
// newline trimmed. On Unix the file must not be accessible by group or others.
func readAgentCredential(path string) (string, error) {
	f, err := os.Open(path) //nolint:gosec // G304: the operator names this file with -agent-credential-file
	if err != nil {
		return "", fmt.Errorf("-agent-credential-file: %w", err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("-agent-credential-file: %w", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("-agent-credential-file %s has permissions %04o; it must not be accessible by group or others (chmod 600)", path, info.Mode().Perm())
	}
	b, err := io.ReadAll(io.LimitReader(f, 4096))
	if err != nil {
		return "", fmt.Errorf("-agent-credential-file: %w", err)
	}
	cred := strings.TrimSpace(string(b))
	if cred == "" {
		return "", fmt.Errorf("-agent-credential-file %s is empty: %w", path, errEmptyCredential)
	}
	return cred, nil
}

// errEmptyCredential marks a credential file with nothing in it.
var errEmptyCredential = errors.New("no credential in the file")

// startAgent dials appd in the background when -agent is set, pairing first
// when hostd has no credential yet, and returns the function that stops it and
// waits.
func startAgent(ctx context.Context, cfg config, sup agent.Controller, applier agent.ConfigApplier, inventory func() (agent.Inventory, bool), log *slog.Logger) (stop func()) {
	if cfg.agentURL == "" {
		return func() {}
	}
	agentCtx, end := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); runAgent(agentCtx, cfg, sup, applier, inventory, log) }()
	return func() { end(); <-done }
}

// runAgent pairs if needed, then keeps the agent channel up until ctx ends.
func runAgent(ctx context.Context, cfg config, sup agent.Controller, applier agent.ConfigApplier, inventory func() (agent.Inventory, bool), log *slog.Logger) {
	credential := cfg.agentCredential
	if cfg.agentPairing {
		var err error
		if credential, err = pairAndStore(ctx, cfg, log); err != nil {
			if ctx.Err() == nil {
				log.Error("pairing failed", "error", err)
				cfg.platform.failed(err)
			}
			return
		}
	}
	ag := &agent.Client{URL: cfg.agentURL, Credential: credential, Controller: sup, Applier: applier, Inventory: inventory, Join: cfg.join, Players: cfg.players, Session: cfg.session, Roster: cfg.roster, Config: cfg.config, AICopy: cfg.aiCopy, Live: cfg.liveRun, OnLink: cfg.platform.link, OnHeartbeat: cfg.platform.heartbeat, OnPortal: cfg.platform.portal, Log: log}
	_ = ag.Run(ctx)
}

var _ agent.Controller = (*lifecycle.Supervisor)(nil)
