package main

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/zerosoul13/asetto-corsa-hosting/internal/app/store"
)

func TestParseConfigPlatformAdminsFile(t *testing.T) {
	file := secretFile(t, "# operators\nhttps://idp.example|alice\n\n  https://idp.example | bob  \n")
	c, err := parseConfig(oidcArgs(t, "-platform-admins-file", file), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	_, alice := c.adminIdentities["https://idp.example|alice"]
	_, bob := c.adminIdentities["https://idp.example|bob"]
	if len(c.adminIdentities) != 2 || !alice || !bob {
		t.Fatalf("admin identities = %+v", c.adminIdentities)
	}
}

func TestPlatformAdminsAreOffWithoutTheFile(t *testing.T) {
	c, err := parseConfig(oidcArgs(t), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.adminIdentities) != 0 {
		t.Fatalf("admin identities = %+v, want none", c.adminIdentities)
	}
}

func TestPlatformAdminsInlineFlagDoesNotExist(t *testing.T) {
	if _, err := parseConfig(oidcArgs(t, "-platform-admins", "https://idp.example|alice"), io.Discard); err == nil {
		t.Fatal("inline -platform-admins accepted; admins must come from a file")
	}
}

func TestPlatformAdminsFileRejectsBadInput(t *testing.T) {
	tests := map[string]string{
		"no separator":  "alice\n",
		"empty subject": "https://idp.example|\n",
		"empty issuer":  "|alice\n",
		"only comments": "# nobody\n",
	}
	for name, body := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := parseConfig(oidcArgs(t, "-platform-admins-file", secretFile(t, body)), io.Discard); err == nil {
				t.Fatal("bad platform admins file accepted")
			}
		})
	}
}

func TestPlatformAdminsFileMustBeOwnerOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("permission bits are not enforced on Windows")
	}
	p := filepath.Join(t.TempDir(), "admins")
	if err := os.WriteFile(p, []byte("https://idp.example|alice\n"), 0o644); err != nil { //nolint:gosec // deliberately too open
		t.Fatal(err)
	}
	_, err := parseConfig(oidcArgs(t, "-platform-admins-file", p), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "accessible by group or others") {
		t.Fatalf("err = %v, want a permissions error", err)
	}
}

func TestPlatformAdminsFileMissingIsAnError(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "nope")
	if _, err := parseConfig(oidcArgs(t, "-platform-admins-file", missing), io.Discard); err == nil {
		t.Fatal("missing platform admins file accepted")
	}
}

func TestPlatformAdminsFileRequiresSignIn(t *testing.T) {
	args := []string{
		"-db", filepath.Join(t.TempDir(), "appd.db"),
		"-platform-admins-file", secretFile(t, "https://idp.example|alice\n"),
	}
	if _, err := parseConfig(args, io.Discard); err == nil {
		t.Fatal("-platform-admins-file accepted without -oidc-issuer")
	}
}

func TestLoggingApprovalEventsNeverFails(t *testing.T) {
	var out strings.Builder
	e := loggingApprovalEvents{log: slog.New(slog.NewTextHandler(&out, nil))}
	if err := e.HostingApproved(context.Background(), store.HostingRequest{ID: 7, TenantID: 3}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "hosting request approved") || !strings.Contains(out.String(), "id=7") {
		t.Fatalf("log = %q", out.String())
	}
}
