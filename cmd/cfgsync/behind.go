package main

import (
	"fmt"
	"os"
	"os/exec"
	"time"

	"github.com/rohanthewiz/cfgsync/internal/core"
)

// cmdBehind prints one line when the repo trails its remote, and nothing
// otherwise. It is meant for a shell startup file:
//
//	command -v cfgsync >/dev/null && cfgsync behind
//
// so it is built to be fast and quiet, and to leave the shell alone:
//
//   - Fast: one local git command, no manifest, no machine name (see
//     core.LocateRepo and gitx.Repo.Tracking for what is skipped and why).
//   - Quiet: nothing is printed when the repo is current, or when there is
//     nothing to compare against (no upstream, a detached HEAD). A real
//     failure — no repo found, git missing — is printed on stderr, since a
//     startup line that fails silently on every shell would never be fixed.
//   - Exit status 0 whether behind or not. A startup file's last command
//     sets $? for the first prompt, and many prompts show a non-zero status
//     in red; being behind is news, not a failure.
//
// The count is read from the local tracking ref, so on its own it is only
// as fresh as the last fetch. To keep it meaningful on a machine where
// nothing else fetches, it starts a fetch in the background when the remote
// was last checked more than --fetch-every ago, and does not wait for it:
// the next shell's notice reflects what that fetch found. --offline turns
// the fetch off, as it does for status and doctor.
func cmdBehind(args []string) error {
	fs, repoFlag := newFlagSet("behind")
	offline := fs.Bool("offline", false, "do not start a background fetch")
	every := fs.Duration("fetch-every", time.Hour,
		"start a background fetch when the remote was last checked longer ago than this `interval`")
	if err := fs.Parse(args); err != nil {
		return err
	}
	repo, err := core.LocateRepo(*repoFlag)
	if err != nil {
		return err
	}
	r, err := core.Behind(repo)
	if err != nil {
		return err
	}
	fmt.Print(behindNotice(r))

	if !*offline && r.FetchDue(*every, time.Now()) {
		// The marker goes down before the fetch starts, so a shell opened
		// a moment later sees it and does not start a second one. When it
		// cannot be written, no fetch: an attempt that leaves no trace
		// would be repeated by every shell (gitx.fetchMarker).
		//
		// Neither failure is reported. The notice above is already
		// printed and correct as of the last fetch, and a startup line
		// that complains about the network on every shell would be
		// removed rather than read. A fetch that keeps failing surfaces
		// where it can be acted on: doctor's "The remote was checked
		// recently" warns once the last successful fetch is a week old.
		if core.MarkFetchStarted(repo) == nil {
			_ = startBackgroundFetch(repo)
		}
	}
	return nil
}

// behindNotice is the line cmdBehind prints, or "" for nothing:
//
//	cfgsync: 3 commits behind origin/main — `cfgsync sync` to pull them
func behindNotice(r *core.BehindReport) string {
	if r.Upstream == "" || r.Commits <= 0 {
		return ""
	}
	noun, them := "commits", "them"
	if r.Commits == 1 {
		noun, them = "commit", "it"
	}
	return fmt.Sprintf("cfgsync: %d %s behind %s — `cfgsync sync` to pull %s\n", r.Commits, noun, r.Upstream, them)
}

// backgroundFetchCmd is the hidden subcommand cmdBehind starts. It is not in
// the usage text: it exists to be started by cfgsync, not typed.
const backgroundFetchCmd = "_fetch"

// startBackgroundFetch runs `cfgsync _fetch --repo <repo>` detached, and
// returns as soon as it has started.
//
// Why re-run cfgsync rather than start `git fetch` directly: a git started
// and then abandoned has nobody to enforce a deadline on it. Against a
// remote that accepts the connection and never answers (a half-up VPN, a
// captive portal) it would wait for as long as TCP lets it, and one more
// would pile up every interval. The cfgsync child waits on its git with
// core.FetchTimeout and kills git's whole process group when that passes —
// the bound the web app's fetch already relies on.
//
//	shell ─ cfgsync behind ──(exits at once)
//	             └─ cfgsync _fetch          own session; stdio on /dev/null
//	                   └─ git fetch          own group; killed at FetchTimeout
//	                         └─ ssh / git-remote-https
//
// What detaching buys (newSession):
//
//   - The shell does not see a job: no "[1] 12345" line, and nothing for it
//     to wait on or warn about when it exits.
//   - Closing the terminal sends the fetch no SIGHUP; it finishes or times
//     out on its own.
//   - It has no controlling terminal, so it cannot prompt; detach in gitx
//     also sets GIT_TERMINAL_PROMPT=0 and ssh's BatchMode for its git.
//
// Its stdin, stdout and stderr are /dev/null (os/exec's default for nil),
// not the terminal's: a child holding the terminal's output open can keep
// an ssh session from closing after the shell has exited.
func startBackgroundFetch(repo string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, backgroundFetchCmd, "--repo", repo)
	cmd.Dir = repo
	newSession(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	// Not waited for, by design. Release frees what os/exec holds for the
	// child; the kernel reparents it when this process exits a moment later.
	return cmd.Process.Release()
}

// cmdBackgroundFetch is the detached child: one bounded fetch, then exit.
// Its output goes nowhere (see startBackgroundFetch), so it has nothing to
// say; its result is FETCH_HEAD and the tracking ref, which the next
// `cfgsync behind` reads.
func cmdBackgroundFetch(args []string) error {
	fs, repoFlag := newFlagSet(backgroundFetchCmd)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *repoFlag == "" {
		return fmt.Errorf("%s needs --repo", backgroundFetchCmd)
	}
	return core.BackgroundFetch(*repoFlag)
}
