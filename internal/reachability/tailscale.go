package reachability

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"runtime"
)

// RunFunc runs a command and returns its stdout.
type RunFunc func(ctx context.Context, name string, args ...string) ([]byte, error)

// TailscaleCLI reads this host's observed Tailscale status.
type TailscaleCLI struct {
	Path string
	// Socket is the tailscaled socket to talk to, passed as --socket=<path>.
	// Empty uses the CLI's default. A container with a Tailscale sidecar sets
	// it to the socket in the shared volume.
	Socket string
	Run    RunFunc
}

// Status runs tailscale status --json and reports its observed tailnet state.
func (t TailscaleCLI) Status(ctx context.Context) (Tailnet, error) {
	if err := ctx.Err(); err != nil {
		return Tailnet{}, err
	}

	path := t.Path
	if path == "" {
		var ok bool
		path, ok = findTailscale()
		if err := ctx.Err(); err != nil {
			return Tailnet{}, err
		}
		if !ok {
			return Tailnet{Reason: "Tailscale is not installed or not on PATH"}, nil
		}
	}

	run := t.Run
	if run == nil {
		run = runCommand
	}
	data, err := run(ctx, path, t.statusArgs()...)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return Tailnet{}, ctxErr
	}
	if err != nil {
		return Tailnet{
			Reason: fmt.Sprintf("Unable to read Tailscale status: %v", err),
		}, nil
	}

	tailnet, err := ParseStatus(data)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return Tailnet{}, ctxErr
	}
	if err != nil {
		return Tailnet{
			Reason: fmt.Sprintf("Unable to parse Tailscale status: %v", err),
		}, nil
	}
	return tailnet, nil
}

// statusArgs puts --socket, a global flag, before the status subcommand.
func (t TailscaleCLI) statusArgs() []string {
	if t.Socket == "" {
		return []string{"status", "--json"}
	}
	return []string{"--socket=" + t.Socket, "status", "--json"}
}

// ParseStatus parses the fields needed from tailscale status --json.
func ParseStatus(data []byte) (Tailnet, error) {
	var status struct {
		BackendState string `json:"BackendState"`
		Self         struct {
			TailscaleIPs []string `json:"TailscaleIPs"`
		} `json:"Self"`
	}
	if err := json.Unmarshal(data, &status); err != nil {
		return Tailnet{}, fmt.Errorf("decode Tailscale status: %w", err)
	}

	switch status.BackendState {
	case "Running":
		for _, rawIP := range status.Self.TailscaleIPs {
			ip, err := netip.ParseAddr(rawIP)
			if err == nil && ip.Is4() {
				return Tailnet{Up: true, IPv4: ip.String()}, nil
			}
		}
		return Tailnet{Reason: "Tailscale is running but has no Tailscale IPv4 address"}, nil
	case "NeedsLogin":
		return Tailnet{Reason: "Tailscale needs login"}, nil
	case "Stopped":
		return Tailnet{Reason: "Tailscale is stopped"}, nil
	default:
		return Tailnet{Reason: fmt.Sprintf("Tailscale state is %s", status.BackendState)}, nil
	}
}

func findTailscale() (string, bool) {
	if path, err := exec.LookPath("tailscale"); err == nil {
		return path, true
	}
	if path, err := exec.LookPath("tailscale.exe"); err == nil {
		return path, true
	}
	if runtime.GOOS == "windows" {
		const windowsPath = `C:\Program Files\Tailscale\tailscale.exe`
		if _, err := os.Stat(windowsPath); err == nil {
			return windowsPath, true
		}
	}
	return "", false
}

func runCommand(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // G204: name is an operator-configured executable path or a fixed tailscale PATH lookup, while args are constants.
	var stderr []byte
	output, err := cmd.Output()
	if err == nil {
		return output, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		stderr = exitErr.Stderr
	}
	if len(stderr) > 0 {
		return nil, fmt.Errorf("%w: %s", err, stderr)
	}
	return nil, err
}
