//go:build !unix

package gitx

import "os/exec"

// ownGroup is the process-group kill described in proc_unix.go. Where there
// are no POSIX process groups it does nothing: cancellation falls back to
// os/exec's default (kill the direct child), and cmd.WaitDelay, which every
// command gets, still stops Run from waiting on an orphaned helper's pipe.
func ownGroup(cmd *exec.Cmd) {}
