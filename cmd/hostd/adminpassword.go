package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
)

// minAdminPasswordLen is the shortest admin password hostd accepts.
const minAdminPasswordLen = 12

// loadAdminPassword reads -admin-password-file and enforces that a screen
// listening beyond loopback has one. The password is only ever read from a
// file, never a flag or environment variable, so it cannot show up in ps or in
// a unit file.
//
// Basic auth sends the password in cleartext. That is acceptable only because
// web.ValidateListenAddr refuses every non-loopback listen address except the
// WireGuard-encrypted Tailscale one; keep it that way.
func (c *config) loadAdminPassword() error {
	nonLoopback := isTailnetListen(c.listen) || c.tailnetHost != ""
	switch {
	case c.adminPasswordFile != "":
		pw, err := readAdminPassword(c.adminPasswordFile)
		c.adminPassword = pw
		return err
	case nonLoopback:
		return errors.New("-admin-password-file is required when -listen is not loopback: " +
			"anyone on the tailnet could otherwise control the server")
	}
	return nil
}

// readAdminPassword returns the password in path: one trailing newline
// trimmed, at least minAdminPasswordLen characters. On Unix the file must not
// be readable or writable by group or others, as ssh requires of private keys.
func readAdminPassword(path string) (string, error) {
	f, err := os.Open(path) //nolint:gosec // G304: the operator names this file with -admin-password-file
	if err != nil {
		return "", fmt.Errorf("-admin-password-file: %w", err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("-admin-password-file: %w", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("-admin-password-file %s has permissions %04o; it must not be accessible by group or others (chmod 600)", path, info.Mode().Perm())
	}
	b, err := io.ReadAll(io.LimitReader(f, 4096))
	if err != nil {
		return "", fmt.Errorf("-admin-password-file: %w", err)
	}
	pw := strings.TrimSuffix(string(b), "\n")
	if len(pw) < minAdminPasswordLen {
		return "", fmt.Errorf("-admin-password-file %s: password must be at least %d characters", path, minAdminPasswordLen)
	}
	return pw, nil
}
