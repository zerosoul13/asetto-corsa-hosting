package reachability

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseServerConfig(t *testing.T) {
	tests := []struct {
		name    string
		config  string
		want    Ports
		wantErr string
	}{
		{
			name:   "defaults",
			config: "[SERVER]\n",
			want:   Ports{TCP: 9600, UDP: 9600, HTTP: 8081},
		},
		{
			name:   "all ports set",
			config: "[SERVER]\nTCP_PORT=9601\nUDP_PORT=9602\nHTTP_PORT=8082\n",
			want:   Ports{TCP: 9601, UDP: 9602, HTTP: 8082},
		},
		{
			name:   "BOM and CRLF",
			config: "\xef\xbb\xbf[SERVER]\r\nTCP_PORT=9610\r\n",
			want:   Ports{TCP: 9610, UDP: 9600, HTTP: 8081},
		},
		{
			name:   "comments and blank lines",
			config: "; comment\n# comment\n\n[SERVER]\n; TCP_PORT=1\n# UDP_PORT=2\nHTTP_PORT=8083\n",
			want:   Ports{TCP: 9600, UDP: 9600, HTTP: 8083},
		},
		{
			name:   "case and surrounding whitespace",
			config: " [ server ] \n tcp_port = 9611 \n UDP_PORT\t= 9612 \n http_port=9613 \n",
			want:   Ports{TCP: 9611, UDP: 9612, HTTP: 9613},
		},
		{
			name:   "key in another section ignored",
			config: "[OTHER]\nTCP_PORT=1\n[SERVER]\nUDP_PORT=9614\n",
			want:   Ports{TCP: 9600, UDP: 9614, HTTP: 8081},
		},
		{
			name:    "bad value",
			config:  "[SERVER]\nTCP_PORT=abc\n",
			wantErr: `TCP_PORT "abc"`,
		},
		{
			name:    "out of range",
			config:  "[SERVER]\nUDP_PORT=65536\n",
			wantErr: `UDP_PORT "65536"`,
		},
		{
			name:    "missing server section",
			config:  "[OTHER]\nTCP_PORT=9601\n",
			wantErr: "[SERVER]",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseServerConfig(strings.NewReader(tt.config))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("ParseServerConfig() error = %v, want substring %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseServerConfig() error = %v", err)
			}
			if got != tt.want {
				t.Errorf("ParseServerConfig() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestLoadServerConfigMissingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.ini")
	_, err := LoadServerConfig(path)
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("LoadServerConfig() error = %v, want fs.ErrNotExist", err)
	}
	if !strings.Contains(err.Error(), path) {
		t.Errorf("LoadServerConfig() error %q does not include path %q", err, path)
	}
}

func TestLoadServerConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server_cfg.ini")
	if err := os.WriteFile(path, []byte("[SERVER]\nTCP_PORT=9615\n"), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	got, err := LoadServerConfig(path)
	if err != nil {
		t.Fatalf("LoadServerConfig() error = %v", err)
	}
	want := Ports{TCP: 9615, UDP: 9600, HTTP: 8081}
	if got != want {
		t.Errorf("LoadServerConfig() = %+v, want %+v", got, want)
	}
}
