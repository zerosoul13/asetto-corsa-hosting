//go:build unix

package main

import (
	"os"
	"strings"
	"testing"
)

func TestReadAdminPasswordRefusesOpenPermissions(t *testing.T) {
	for _, mode := range []os.FileMode{0o640, 0o604, 0o660, 0o644, 0o666} {
		path := writePasswordFile(t, strings.Repeat("ab", 8))
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		_, err := readAdminPassword(path)
		if err == nil || !strings.Contains(err.Error(), "permissions") {
			t.Errorf("mode %o: error = %v, want a permissions error", mode, err)
		}
	}
	for _, mode := range []os.FileMode{0o600, 0o400} {
		path := writePasswordFile(t, strings.Repeat("ab", 8))
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		if _, err := readAdminPassword(path); err != nil {
			t.Errorf("mode %o: %v", mode, err)
		}
	}
}
