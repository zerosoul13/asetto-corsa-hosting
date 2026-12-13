package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/agent"
)

// credentialFileName is the paired credential's name inside the state dir.
const credentialFileName = "agent-credential" //nolint:gosec // G101: a file name, not a credential

// defaultStateDir is systemd's StateDirectory= when the unit sets one (its
// value may list several directories, the first is ours), else a folder next
// to the game server, which the service account can already write.
func defaultStateDir(serverDir string) string {
	if dir, _, _ := strings.Cut(os.Getenv("STATE_DIRECTORY"), ":"); dir != "" {
		return dir
	}
	return filepath.Join(serverDir, ".hostd")
}

// loadPairingState decides between the credential stored by an earlier pairing
// and pairing now, and checks the state dir can be written before any pairing
// starts: a credential that cannot be saved would be lost with the process.
func (c *config) loadPairingState() error {
	dir := c.agentStateDir
	if dir == "" {
		dir = defaultStateDir(c.Dir)
	}
	c.agentStatePath = filepath.Join(dir, credentialFileName)
	cred, err := readAgentCredential(c.agentStatePath)
	switch {
	case err == nil:
		c.agentCredential = cred
		return nil
	case !errors.Is(err, os.ErrNotExist) && !errors.Is(err, errEmptyCredential):
		return fmt.Errorf("stored agent credential: %w", err)
	}
	if err = checkStateWritable(dir); err != nil {
		return fmt.Errorf("-agent-state-dir: %w", err)
	}
	c.agentPairing = true
	return nil
}

// checkStateWritable creates dir (mode 700) if needed and proves a file can
// be written in it.
func checkStateWritable(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".probe-*")
	if err != nil {
		return err
	}
	_ = f.Close()
	return os.Remove(f.Name())
}

// storeCredential writes cred to path with mode 0600, in a directory created
// 0700, by writing a temporary file in the same directory and renaming it, so
// a crash leaves the old file or the new one, never half of one.
func storeCredential(path, cred string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".agent-credential-*") // created 0600
	if err != nil {
		return err
	}
	_, werr := f.WriteString(cred + "\n")
	if werr == nil {
		werr = f.Sync()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(f.Name(), path)
	}
	if werr != nil {
		_ = os.Remove(f.Name())
	}
	return werr
}

// announcePairing returns the function that tells the operator what to enter
// in the portal. It prints to out, which a service manager captures in its
// journal, and never prints anything but the code.
func announcePairing(out io.Writer, log *slog.Logger) func(string, time.Duration) {
	return func(code string, valid time.Duration) {
		_, _ = fmt.Fprintf(out, "Pair this server: enter code %s in the portal, valid %s\n", code, humanDuration(valid))
		log.Info("waiting for the pairing code to be claimed", "valid", valid.String())
	}
}

// humanDuration says whole minutes as minutes and anything else in seconds.
func humanDuration(d time.Duration) string {
	secs := int(d / time.Second)
	if secs > 0 && secs%60 == 0 {
		return fmt.Sprintf("%d minutes", secs/60)
	}
	return fmt.Sprintf("%d seconds", secs)
}

// pairAndStore pairs with appd and keeps the credential it receives. If the
// credential cannot be saved it is still returned, so this run works, and the
// failure is logged loudly: after a restart the server must be paired again.
func pairAndStore(ctx context.Context, cfg config, log *slog.Logger) (string, error) {
	host, _ := os.Hostname()
	c := &agent.Client{URL: cfg.agentURL, Hostname: host, Log: log}
	out := cfg.out
	if out == nil {
		out = os.Stdout
	}
	announce := announcePairing(out, log)
	cred, err := c.Pair(ctx, func(code string, valid time.Duration) {
		cfg.platform.pairing(code)
		announce(code, valid)
	})
	if err != nil {
		return "", err
	}
	cfg.platform.link(false) // paired; the channel opens next
	if err = storeCredential(cfg.agentStatePath, cred); err != nil {
		log.Error("paired, but the credential could not be saved; this server will need pairing again after a restart", "path", cfg.agentStatePath, "error", err)
		return cred, nil
	}
	log.Info("paired; credential saved", "path", cfg.agentStatePath)
	return cred, nil
}
