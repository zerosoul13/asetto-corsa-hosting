package main

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/lifecycle/lifecycletest"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/process"
	"github.com/zerosoul13/asetto-corsa-hosting/internal/reachability"
)

func TestParseConfig(t *testing.T) {
	pwFile := writePasswordFile(t, strings.Repeat("ab", 8))
	c, err := parseConfig([]string{"-server-path", "/srv/ac/acServer", "-server-arg", "-c", "-server-arg", "cfg/server.ini", "-stop-grace", "3s"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if c.listen != "127.0.0.1:8080" || c.allowTailnet || c.autoStart || c.Path != "/srv/ac/acServer" || c.Dir != "/srv/ac" || c.StopGrace != 3*time.Second {
		t.Fatalf("config = %+v", c)
	}
	if !slices.Equal(c.Args, []string{"-c", "cfg/server.ini"}) {
		t.Fatalf("args = %q", c.Args)
	}
	if c.ReadyPattern != nil || c.ReadyTimeout != process.DefaultReadyTimeout {
		t.Fatalf("readiness = %v within %v, want no probe and the default timeout", c.ReadyPattern, c.ReadyTimeout)
	}

	c, err = parseConfig([]string{"-server-path", "/srv/ac/acServer", "-ready-log", `^SERVER READY$`, "-ready-timeout", "2s"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if c.ReadyPattern == nil || !c.ReadyPattern.MatchString("SERVER READY") || c.ReadyPattern.MatchString("booting") || c.ReadyTimeout != 2*time.Second {
		t.Fatalf("readiness = %v within %v, want ^SERVER READY$ within 2s", c.ReadyPattern, c.ReadyTimeout)
	}

	if c.serverCfg != "" || c.tailscale != "" || c.contentDir != "" {
		t.Fatalf("without -server-dir, -server-cfg or -content-dir: server cfg %q, tailscale %q, content dir %q; want all empty", c.serverCfg, c.tailscale, c.contentDir)
	}
	c, err = parseConfig([]string{"-server-path", "/srv/ac/acServer", "-content-dir", "/games/assettocorsa/content"}, io.Discard)
	if err != nil || c.contentDir != "/games/assettocorsa/content" {
		t.Fatalf("with -content-dir: %q, %v", c.contentDir, err)
	}
	c, err = parseConfig([]string{"-server-path", "/srv/ac/acServer", "-server-dir", "/srv/ac", "-tailscale", "/opt/ts"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join("/srv/ac", "cfg", "server_cfg.ini"); c.serverCfg != want || c.tailscale != "/opt/ts" {
		t.Fatalf("with -server-dir: server cfg %q, tailscale %q; want %q and /opt/ts", c.serverCfg, c.tailscale, want)
	}
	c, err = parseConfig([]string{"-server-path", "/srv/ac/acServer", "-tailscale", "/opt/ts", "-tailscale-socket", "/run/ts/tailscaled.sock"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if cli := c.tailscaleCLI(); cli.Path != "/opt/ts" || cli.Socket != "/run/ts/tailscaled.sock" {
		t.Fatalf("tailscaleCLI() = %+v, want path /opt/ts and the socket from -tailscale-socket", cli)
	}
	if c, err = parseConfig([]string{"-server-path", "/srv/ac/acServer"}, io.Discard); err != nil || c.tailscaleCLI().Socket != "" {
		t.Fatalf("without -tailscale-socket: %+v, %v; want no socket", c.tailscaleCLI(), err)
	}
	c, err = parseConfig([]string{"-server-path", "/srv/ac/acServer", "-server-dir", "/srv/ac", "-server-cfg", "/etc/ac.ini"}, io.Discard)
	if err != nil || c.serverCfg != "/etc/ac.ini" {
		t.Fatalf("explicit -server-cfg: %q, %v", c.serverCfg, err)
	}
	c, err = parseConfig([]string{"-server-path", "/srv/ac/acServer", "-auto-start"}, io.Discard)
	if err != nil || !c.autoStart {
		t.Fatalf("with -auto-start: config %+v, %v", c, err)
	}
	c, err = parseConfig([]string{"-server-path", "/srv/ac/acServer", "-listen", "100.101.102.103:8080", "-allow-tailnet", "-admin-password-file", pwFile}, io.Discard)
	if err != nil || !c.allowTailnet || c.listen != "100.101.102.103:8080" || c.tailnetHost != "100.101.102.103" {
		t.Fatalf("with -allow-tailnet: config %+v, %v", c, err)
	}
	c, err = parseConfig([]string{"-server-path", "/srv/ac/acServer", "-listen", "100.101.102.103:8080"}, io.Discard)
	if err == nil || c.allowTailnet {
		t.Fatalf("without -allow-tailnet: accepted tailnet listener, config %+v", c)
	}
	_, err = parseConfig([]string{"-server-path", "/srv/ac/acServer", "-listen", "tailnet:8080"}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "-listen tailnet requires -allow-tailnet") {
		t.Fatalf("without -allow-tailnet: error = %v, want tailnet opt-in error", err)
	}

	c, err = parseConfig([]string{"-server-path", "/srv/ac/acServer", "-listen", "tailnet:8080", "-allow-tailnet", "-admin-password-file", pwFile}, io.Discard)
	if err != nil || c.listen != "tailnet:8080" || c.tailnetHost != "" {
		t.Fatalf("with symbolic tailnet listener: config %+v, %v", c, err)
	}

	refused := map[string][]string{
		"missing server path":  {},
		"relative path":        {"-server-path", "acServer"},
		"all interfaces":       {"-server-path", "/srv/ac/acServer", "-listen", ":8080"},
		"lan address":          {"-server-path", "/srv/ac/acServer", "-listen", "192.168.1.20:8080"},
		"stray argument":       {"-server-path", "/srv/ac/acServer", "extra"},
		"invalid ready regexp": {"-server-path", "/srv/ac/acServer", "-ready-log", "(unclosed"},
		"empty ready regexp":   {"-server-path", "/srv/ac/acServer", "-ready-log", ""},
	}
	for name, args := range refused {
		if _, err := parseConfig(args, io.Discard); err == nil {
			t.Errorf("%s: accepted %q", name, args)
		}
	}
}

func TestRunPrintsVersion(t *testing.T) {
	var out strings.Builder
	if err := run(context.Background(), slog.Default(), []string{"-version"}, &out); err != nil {
		t.Fatalf("run() error = %v, want nil", err)
	}
	if got, want := out.String(), "dev\n"; got != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
}

func TestResolveTailnetListen(t *testing.T) {
	tests := []struct {
		name       string
		listen     string
		status     reachability.Tailnet
		wantListen string
		wantHost   string
		wantErr    string
	}{
		{
			name:       "resolved IPv4",
			listen:     "tailnet:8080",
			status:     reachability.Tailnet{Up: true, IPv4: "100.101.102.103"},
			wantListen: "100.101.102.103:8080",
			wantHost:   "100.101.102.103",
		},
		{
			name:    "Tailscale down",
			listen:  "tailnet:8080",
			status:  reachability.Tailnet{Reason: "Tailscale needs login"},
			wantErr: "Tailscale is not available: Tailscale needs login",
		},
		{
			name:    "resolved address outside tailnet",
			listen:  "tailnet:8080",
			status:  reachability.Tailnet{Up: true, IPv4: "192.168.1.20"},
			wantErr: "host must be loopback",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hasStatusDeadline := false
			var logged strings.Builder
			cfg := config{
				listen:       tt.listen,
				allowTailnet: true,
				tailnetStatus: func(ctx context.Context) (reachability.Tailnet, error) {
					_, hasStatusDeadline = ctx.Deadline()
					return tt.status, nil
				},
			}
			err := resolveTailnetListen(context.Background(), &cfg, slog.New(slog.NewTextHandler(&logged, nil)))
			if !hasStatusDeadline {
				t.Fatal("Tailscale status context has no timeout")
			}
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("resolveTailnetListen() error = %v, want substring %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || cfg.listen != tt.wantListen || cfg.tailnetHost != tt.wantHost {
				t.Fatalf("resolved config = %+v, error %v; want listen %q and host %q", cfg, err, tt.wantListen, tt.wantHost)
			}
			if !strings.Contains(logged.String(), "resolved -listen tailnet") || !strings.Contains(logged.String(), tt.wantListen) {
				t.Fatalf("resolution log = %q, want resolved address %q", logged.String(), tt.wantListen)
			}
		})
	}
}

func TestResolveTailnetListenLeavesLiteralIPUnchanged(t *testing.T) {
	pwFile := writePasswordFile(t, strings.Repeat("ab", 8))
	cfg, err := parseConfig([]string{"-server-path", "/srv/ac/acServer", "-listen", "100.101.102.103:8080", "-allow-tailnet", "-admin-password-file", pwFile}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	cfg.tailnetStatus = func(context.Context) (reachability.Tailnet, error) {
		t.Fatal("literal IP should not query Tailscale status")
		return reachability.Tailnet{}, nil
	}
	if err := resolveTailnetListen(context.Background(), &cfg, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatal(err)
	}
	if cfg.listen != "100.101.102.103:8080" || cfg.tailnetHost != "100.101.102.103" {
		t.Fatalf("literal IP config changed: %+v", cfg)
	}
}

func TestAutoStartServer(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	adapter := lifecycletest.NewAdapter(t)
	sup := lifecycle.New(adapter, slog.New(slog.NewTextHandler(io.Discard, nil)), time.Now)
	supCtx, stopSup := context.WithCancel(context.Background())
	supDone := make(chan struct{})
	go func() {
		sup.Run(supCtx)
		close(supDone)
	}()
	defer func() {
		stopSup()
		<-supDone
	}()

	if err := autoStartServer(ctx, true, sup); err != nil {
		t.Fatal(err)
	}
	launch := adapter.NextLaunch(t)
	deadline := time.Now().Add(lifecycletest.Timeout)
	for sup.Status().State != lifecycle.Starting && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := sup.Status().State; got != lifecycle.Starting {
		t.Fatalf("server state = %s, want starting after launch", got)
	}
	launch.Fail(context.Canceled)
}

func TestAutoStartServerDisabled(t *testing.T) {
	adapter := lifecycletest.NewAdapter(t)
	sup := lifecycle.New(adapter, slog.New(slog.NewTextHandler(io.Discard, nil)), time.Now)
	if err := autoStartServer(context.Background(), false, sup); err != nil {
		t.Fatal(err)
	}
	if got := sup.Status().State; got != lifecycle.Stopped {
		t.Fatalf("server state = %s, want stopped", got)
	}
}

func TestAllowTailnetHelpWarnsAboutUnauthenticatedAccess(t *testing.T) {
	var help strings.Builder
	if _, err := parseConfig([]string{"-h"}, &help); err == nil {
		t.Fatal("help flag did not stop config parsing")
	}
	for _, warning := range []string{"-allow-tailnet", "no login", "-admin-password-file", "anyone on your tailnet can control the server", "tailnet:PORT"} {
		if !strings.Contains(help.String(), warning) {
			t.Errorf("help text lacks %q", warning)
		}
	}
}

func TestPrefixLines(t *testing.T) {
	var out strings.Builder
	w := newPrefixer(&out, "server | ")
	for _, chunk := range []string{"one\ntw", "o\n", "three"} {
		if n, err := w.Write([]byte(chunk)); n != len(chunk) || err != nil {
			t.Fatalf("Write(%q) = %d, %v", chunk, n, err)
		}
	}
	if got, want := out.String(), "server | one\nserver | two\n"; got != want {
		t.Fatalf("output = %q, want %q (partial line held back)", got, want)
	}
}
