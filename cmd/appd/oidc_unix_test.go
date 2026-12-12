//go:build unix

package main

import (
	"io"
	"os"
	"strings"
	"testing"
)

func TestSecretFileMustNotBeAccessibleByGroupOrOthers(t *testing.T) {
	for _, mode := range []os.FileMode{0o640, 0o604, 0o660, 0o644, 0o666} {
		path := secretFile(t, "s3cret-value")
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		_, err := parseConfig(oidcArgs(t, "-oidc-client-secret-file", path), io.Discard)
		if err == nil || !strings.Contains(err.Error(), "permissions") {
			t.Errorf("mode %o: error = %v, want a permissions error", mode, err)
		}
	}
	for _, mode := range []os.FileMode{0o600, 0o400} {
		path := secretFile(t, "s3cret-value")
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		if _, err := parseConfig(oidcArgs(t, "-oidc-client-secret-file", path), io.Discard); err != nil {
			t.Errorf("mode %o: %v", mode, err)
		}
	}
}
