//go:build !windows

package main

import (
	"errors"
	"os"
)

// syncPath fsyncs a file or directory so the backup survives a crash. On
// non-Windows systems os.Open is enough to sync both files and directories:
// FlushFileBuffers and its write-access requirement are Windows-only.
func syncPath(path string, dir bool) error {
	//nolint:gosec // The path is an explicit CLI argument.
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	err = f.Sync()
	return errors.Join(err, f.Close())
}
