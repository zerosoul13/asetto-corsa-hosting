//go:build unix

package main

import (
	"os"
	"testing"
)

// assertPrivate checks the credential is readable by its owner alone.
func assertPrivate(t *testing.T, dir, file string) {
	t.Helper()
	if fi, err := os.Stat(file); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("credential file mode = %v, %v; want 0600", fi.Mode().Perm(), err)
	}
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm()&0o077 != 0 {
		t.Fatalf("state dir mode = %v, %v; want no group or other access", fi.Mode().Perm(), err)
	}
}
