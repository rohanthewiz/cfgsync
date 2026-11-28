//go:build unix

package gitx

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// ownGroup makes cmd the leader of a new process group, and makes cancelling
// its context kill that whole group rather than the one process.
//
// Why a group. git is rarely one process: a fetch runs a transport helper
// (git-remote-https, or ssh), and `git pull --rebase` runs `git fetch` and then
// `git rebase` as children.
//
//	cfgsync ── git pull ─┬─ git fetch ── git-remote-https   (waiting on the network)
//	                    └─ git rebase                      (rewriting the tree)
//
// exec.CommandContext's default is to kill only the direct child. The rest
// carry on, with two consequences this function exists to prevent:
//
//   - the helper still holds git's stdout/stderr pipe, so cmd.Run keeps
//     waiting on it and the "timeout" is not one (a 6 s fetch bound was
//     measured at 30 s against a remote that accepts and never answers);
//   - a rebase orphaned by a killed pull would go on rewriting files after
//     the caller had reported failure and released its lock.
//
// Signalling the negative pid reaches every member of the group at once.
//
// The cost, accepted: a process in its own group is not in the terminal's
// foreground group, so Ctrl-C on cfgsync no longer reaches an in-flight git;
// it runs on to its own end. That is why only the unattended commands get a
// group (see detach) — the ones attached to the terminal must stay in the
// foreground group to read a credential prompt at all.
func ownGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			// The group is already gone. Reported in the form os/exec
			// recognises, so a command that finished on its own just as the
			// deadline passed keeps its real exit status.
			return os.ErrProcessDone
		}
		return err
	}
}
