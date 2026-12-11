//go:build unix

package process

import (
	"os"
	"syscall"
)

// interrupt asks the process to exit cleanly.
func interrupt(p *os.Process) error { return p.Signal(syscall.SIGTERM) }
