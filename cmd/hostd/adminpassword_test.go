package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writePasswordFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "admin-password")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReadAdminPassword(t *testing.T) {
	good := strings.Repeat("ab", 8)
	tests := []struct {
		name    string
		content string
		want    string
		wantErr string
	}{
		{name: "plain", content: good, want: good},
		{name: "one trailing newline trimmed", content: good + "\n", want: good},
		{name: "only one newline trimmed", content: good + "\n\n", want: good + "\n"},
		{name: "exactly minimum", content: strings.Repeat("x", 12), want: strings.Repeat("x", 12)},
		{name: "too short", content: strings.Repeat("x", 11) + "\n", wantErr: "at least 12"},
		{name: "empty", content: "", wantErr: "at least 12"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := readAdminPassword(writePasswordFile(t, tc.content))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %v, want %q", err, tc.wantErr)
				}
				if err != nil && strings.Contains(err.Error(), tc.content) && tc.content != "" {
					t.Fatalf("error leaks the password: %v", err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("got %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestReadAdminPasswordMissingFile(t *testing.T) {
	_, err := readAdminPassword(filepath.Join(t.TempDir(), "absent"))
	if err == nil || !strings.Contains(err.Error(), "-admin-password-file") {
		t.Fatalf("error = %v, want one naming -admin-password-file", err)
	}
}

func TestParseConfigRefusesNonLoopbackWithoutPasswordFile(t *testing.T) {
	for _, listen := range []string{"100.101.102.103:8080", "tailnet:8080"} {
		_, err := parseConfig([]string{"-server-path", "/srv/ac/acServer", "-listen", listen, "-allow-tailnet"}, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "-admin-password-file") {
			t.Errorf("-listen %s: error = %v, want one naming -admin-password-file", listen, err)
		}
	}
}

func TestParseConfigLoadsPasswordFile(t *testing.T) {
	pw := strings.Repeat("ab", 8)
	path := writePasswordFile(t, pw+"\n")
	c, err := parseConfig([]string{"-server-path", "/srv/ac/acServer", "-listen", "100.101.102.103:8080", "-allow-tailnet", "-admin-password-file", path}, io.Discard)
	if err != nil || c.adminPassword != pw {
		t.Fatalf("config password %q, err %v", c.adminPassword, err)
	}
	// Loopback with a file also loads it; the handler ignores it on loopback.
	c, err = parseConfig([]string{"-server-path", "/srv/ac/acServer", "-admin-password-file", path}, io.Discard)
	if err != nil || c.adminPassword != pw {
		t.Fatalf("loopback config password %q, err %v", c.adminPassword, err)
	}
	if _, err = parseConfig([]string{"-server-path", "/srv/ac/acServer"}, io.Discard); err != nil {
		t.Fatalf("loopback without a file must still work: %v", err)
	}
}
