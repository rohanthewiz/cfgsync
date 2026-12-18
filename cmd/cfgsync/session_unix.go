//go:build unix

package main

import (
	"os/exec"
	"syscall"
)

// newSession starts cmd as the leader of a new session (setsid), which takes
// it out of the terminal's world entirely: no controlling terminal, so no
// SIGHUP when the terminal closes and no way to read from it, and not in the
// shell's process group, so not a job the shell tracks. See
// startBackgroundFetch for why the background fetch needs all three.
//
// Setsid rather than gitx's Setpgid: a new process group alone would still
// share the terminal's session and receive its hangup.
func newSession(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}
