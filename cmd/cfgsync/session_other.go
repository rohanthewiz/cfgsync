//go:build !unix

package main

import "os/exec"

// newSession is the detach described in session_unix.go. Where there are no
// POSIX sessions it does nothing, and the background fetch starts as an
// ordinary child; cfgsync has not been run on such a platform (Windows would
// want DETACHED_PROCESS through golang.org/x/sys/windows, tested there).
func newSession(cmd *exec.Cmd) {}
