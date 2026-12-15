package reachability

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf16"
)

// NewFirewallChecker reads the Windows Firewall through PowerShell. program
// is the game server executable.
func NewFirewallChecker(program string) *FirewallChecker {
	return &FirewallChecker{Prober: powershellProber{program: program}, Program: program}
}

type powershellProber struct{ program string }

// Probe runs FirewallScript without a profile, prompts or elevation, and
// keeps at most maxFirewallBytes of its output. The script goes in as an
// encoded command so no quoting can alter it.
func (p powershellProber) Probe(ctx context.Context) ([]byte, error) {
	exe := "powershell.exe"
	if root := os.Getenv("SystemRoot"); root != "" {
		exe = filepath.Join(root, "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	}
	cmd := exec.CommandContext(ctx, exe, "-NoProfile", "-NonInteractive", "-EncodedCommand", encodeCommand(FirewallScript(p.program))) //nolint:gosec // G204: the executable is fixed and the script is built here.
	cmd.WaitDelay = 5 * time.Second
	out := &limitedBuffer{max: maxFirewallBytes}
	cmd.Stdout = out
	stderr := &limitedBuffer{max: 512}
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("PowerShell did not answer in time: %w", ctx.Err())
		}
		if msg := strings.TrimSpace(stderr.buf.String()); msg != "" {
			return nil, fmt.Errorf("%w: %s", err, msg)
		}
		return nil, err
	}
	if out.overflow {
		return nil, errors.New("PowerShell output is too large")
	}
	return out.buf.Bytes(), nil
}

// encodeCommand is the form -EncodedCommand takes: UTF-16LE, base64.
func encodeCommand(script string) string {
	units := utf16.Encode([]rune(script))
	raw := make([]byte, 0, len(units)*2)
	for _, u := range units {
		raw = append(raw, byte(u), byte(u>>8))
	}
	return base64.StdEncoding.EncodeToString(raw)
}

// newFirewallProber is the prober the RCON exposure guard reads rules with.
func newFirewallProber(program string) FirewallProber { return powershellProber{program: program} }
