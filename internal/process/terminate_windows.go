package process

import "os"

// interrupt kills the process at once. Windows has no SIGTERM, and
// os.Interrupt is unsupported for child processes. The alternative,
// CTRL_BREAK_EVENT through GenerateConsoleCtrlEvent on a process started with
// CREATE_NEW_PROCESS_GROUP, only reaches a child that shares this process's
// console, which a service has none of, and nothing here can show that the
// server handles it.
func interrupt(p *os.Process) error { return p.Kill() }
