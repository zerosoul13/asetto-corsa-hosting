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

// validateAgentFlags checks -agent and loads its credential. The credential
// comes only from a file, like the admin password, so it never shows up in ps
// or a unit file.
func (c *config) validateAgentFlags() error {
	if c.agentURL == "" {
		if c.agentCredentialFile != "" {
			return errors.New("-agent-credential-file needs -agent")
		}
		return nil
	}
	if err := agent.ValidateURL(c.agentURL); err != nil {
		return fmt.Errorf("-agent: %w", err)
	}
	if c.agentCredentialFile == "" {
		return errors.New("-agent-credential-file is required with -agent")
	}
	cred, err := readAgentCredential(c.agentCredentialFile)
	c.agentCredential = cred
	return err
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
		return "", fmt.Errorf("-agent-credential-file %s is empty", path)
	}
	return cred, nil
}

// startAgent dials appd in the background when -agent is set and returns the
// function that stops it and waits.
func startAgent(ctx context.Context, cfg config, sup agent.Controller, applier agent.ConfigApplier, log *slog.Logger) (stop func()) {
	if cfg.agentURL == "" {
		return func() {}
	}
	ag := &agent.Client{URL: cfg.agentURL, Credential: cfg.agentCredential, Controller: sup, Applier: applier, Log: log}
	agentCtx, end := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { _ = ag.Run(agentCtx); close(done) }()
	return func() { end(); <-done }
}

var _ agent.Controller = (*lifecycle.Supervisor)(nil)
