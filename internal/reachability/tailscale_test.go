package reachability

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestParseStatus(t *testing.T) {
	tests := []struct {
		name    string
		data    string
		want    Tailnet
		wantErr bool
	}{
		{
			name: "running with ipv4",
			data: `{"BackendState":"Running","Self":{"TailscaleIPs":["fd7a:115c:a1e0::1","100.64.0.2","100.64.0.3"]}}`,
			want: Tailnet{Up: true, IPv4: "100.64.0.2"},
		},
		{
			name: "running without ipv4",
			data: `{"BackendState":"Running","Self":{"TailscaleIPs":["fd7a:115c:a1e0::1"]}}`,
			want: Tailnet{Reason: "Tailscale is running but has no Tailscale IPv4 address"},
		},
		{
			name: "needs login",
			data: `{"BackendState":"NeedsLogin","Self":{"TailscaleIPs":[]}}`,
			want: Tailnet{Reason: "Tailscale needs login"},
		},
		{
			name: "stopped",
			data: `{"BackendState":"Stopped","Self":{"TailscaleIPs":[]}}`,
			want: Tailnet{Reason: "Tailscale is stopped"},
		},
		{
			name: "unknown state",
			data: `{"BackendState":"Starting","Self":{"TailscaleIPs":[]}}`,
			want: Tailnet{Reason: "Tailscale state is Starting"},
		},
		{
			name:    "invalid json",
			data:    `{"BackendState":`,
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseStatus([]byte(tt.data))
			if (err != nil) != tt.wantErr {
				t.Fatalf("ParseStatus() error = %v, wantErr %v", err, tt.wantErr)
			}
			if err == nil && !reflect.DeepEqual(got, tt.want) {
				t.Errorf("ParseStatus() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestTailscaleCLIStatus(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		var gotName string
		var gotArgs []string
		cli := TailscaleCLI{
			Path: "/test/tailscale",
			Run: func(_ context.Context, name string, args ...string) ([]byte, error) {
				gotName = name
				gotArgs = args
				return []byte(`{"BackendState":"Running","Self":{"TailscaleIPs":["100.64.0.2"]}}`), nil
			},
		}

		got, err := cli.Status(context.Background())
		if err != nil {
			t.Fatalf("Status() error = %v", err)
		}
		if !got.Up || got.IPv4 != "100.64.0.2" {
			t.Errorf("Status() = %#v, want running tailnet with IPv4", got)
		}
		if gotName != "/test/tailscale" || !reflect.DeepEqual(gotArgs, []string{"status", "--json"}) {
			t.Errorf("Run called with %q %v, want %q %v", gotName, gotArgs, "/test/tailscale", []string{"status", "--json"})
		}
	})

	t.Run("socket is passed as a global flag before the subcommand", func(t *testing.T) {
		var gotArgs []string
		cli := TailscaleCLI{
			Path:   "/test/tailscale",
			Socket: "/var/run/ts/tailscaled.sock",
			Run: func(_ context.Context, _ string, args ...string) ([]byte, error) {
				gotArgs = args
				return []byte(`{"BackendState":"Running","Self":{"TailscaleIPs":["100.64.0.2"]}}`), nil
			},
		}
		if _, err := cli.Status(context.Background()); err != nil {
			t.Fatalf("Status() error = %v", err)
		}
		want := []string{"--socket=/var/run/ts/tailscaled.sock", "status", "--json"}
		if !reflect.DeepEqual(gotArgs, want) {
			t.Errorf("Run called with %v, want %v", gotArgs, want)
		}
	})

	t.Run("command error is observed state", func(t *testing.T) {
		cli := TailscaleCLI{
			Path: "/test/tailscale",
			Run: func(context.Context, string, ...string) ([]byte, error) {
				return nil, errors.New("daemon is not running")
			},
		}
		got, err := cli.Status(context.Background())
		if err != nil {
			t.Fatalf("Status() error = %v, want nil for command failure", err)
		}
		if got.Up || !strings.Contains(got.Reason, "daemon is not running") {
			t.Errorf("Status() = %#v, want down state mentioning command error", got)
		}
	})

	t.Run("context cancellation is returned", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		cli := TailscaleCLI{
			Path: "/test/tailscale",
			Run: func(context.Context, string, ...string) ([]byte, error) {
				return nil, errors.New("command canceled")
			},
		}
		_, err := cli.Status(ctx)
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Status() error = %v, want context.Canceled", err)
		}
	})
}
