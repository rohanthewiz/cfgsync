// Package gitx runs the handful of git commands cfgsync needs against the
// config repo. It shells out to the git binary rather than using a Go git
// library: the repo's credentials, hooks and config (osxkeychain, LFS, the
// identity includeIf) all apply for free that way, and the dependency
// footprint stays small.
package gitx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/rohanthewiz/serr"
)

// Repo is a git working tree.
//
// Out and Ctx only matter to the commands whose output a person watches
// (stage, commit, pull, push — see passthrough). Left zero, those commands
// are attached to the terminal, which is what the CLI wants. The web app sets
// Out to a job's transcript so the same commands stream into the browser,
// and Ctx so a hung network operation can be given up on.
type Repo struct {
	Dir string
	Out io.Writer       // nil = the terminal
	Ctx context.Context // nil = no deadline
}

// killGrace is how long a cancelled git gets to be reaped before Run stops
// waiting for its output pipes and returns anyway. With the process group
// killed (ownGroup) nothing should be left holding a pipe, so this is the
// backstop for the cases a group kill cannot reach: a helper that moved
// itself to another group, or a platform without groups.
const killGrace = 2 * time.Second

// command builds a git invocation in the repo. Every git cfgsync runs is built
// here, so each one inherits the bounded wait:
//
//	context done ──▶ Cancel (kill) ──▶ at most killGrace ──▶ Run returns
//
// Without WaitDelay, os/exec waits for the output pipes to close, and a
// surviving grandchild keeps them open for as long as it likes.
func (r Repo) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = r.Dir
	cmd.WaitDelay = killGrace
	return cmd
}

// detach prepares cmd to run with nobody to answer it and with a deadline
// that means something. Two halves, which belong together:
//
//   - It cannot prompt. GIT_TERMINAL_PROMPT=0 makes git fail instead of asking
//     for a username; BatchMode does the same for ssh's passphrase and
//     host-key questions, unless the user has their own GIT_SSH_COMMAND, which
//     is theirs to keep. A credential helper (osxkeychain) still works, since
//     it answers without a terminal. This is not only politeness: a process
//     outside the terminal's foreground group that reads the tty is stopped
//     by the kernel (SIGTTIN), so a prompt here could only ever hang.
//   - It runs in its own process group, so cancelling kills git and
//     everything git started (see ownGroup).
//
// extraEnv is appended last, so it wins over the inherited environment.
func detach(cmd *exec.Cmd, extraEnv ...string) {
	env := append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if os.Getenv("GIT_SSH_COMMAND") == "" {
		env = append(env, "GIT_SSH_COMMAND=ssh -o BatchMode=yes")
	}
	cmd.Env = append(env, extraEnv...)
	ownGroup(cmd)
}

// gitFailed words a git failure. A command that was given up on says so:
// the raw error in that case is "signal: killed" (or os/exec's WaitDelay
// error), which reads as a crash rather than as the deadline it was.
func gitFailed(ctx context.Context, err error, args []string, fields ...string) error {
	what := "git " + strings.Join(args, " ")
	if ctxErr := ctx.Err(); ctxErr != nil {
		return serr.Wrap(ctxErr, append([]string{what + " was given up on (timed out or cancelled)"}, fields...)...)
	}
	return serr.Wrap(err, append([]string{what + " failed"}, fields...)...)
}

// run executes git and returns trimmed stdout. stderr is folded into the
// error because git's explanation of a failure is all on stderr.
//
// It is runEnv with no extra environment; the two were separate copies of the
// same code until the timeout fix needed to be made in exactly one place.
func (r Repo) run(ctx context.Context, args ...string) (string, error) {
	return r.runEnv(ctx, nil, args...)
}

// passthrough runs git for the commands whose own output (pull/push
// progress, credential prompts) the user should see.
//
//	Out == nil   attached to the terminal: stdin too, so a credential
//	             prompt can be answered
//	Out != nil   stdout and stderr both go to Out, and git is told it
//	             cannot prompt at all
//
// The second mode exists for the browser. There is nobody at a terminal to
// answer a prompt there, and a git waiting on one would hold the sync — and
// with it the server's lock — forever. detach makes git unable to prompt and
// puts it in its own process group, so that when Ctx expires the pull, its
// fetch, its rebase and the transport helper all stop together.
//
// The first mode is deliberately not detached. It has to stay in the
// terminal's foreground process group to read a credential prompt, and to be
// stopped by Ctrl-C along with cfgsync. It has no deadline to enforce either:
// the CLI leaves Ctx nil.
func (r Repo) passthrough(args ...string) error {
	ctx := r.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	cmd := r.command(ctx, args...)
	if r.Out == nil {
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	} else {
		cmd.Stdout, cmd.Stderr = r.Out, r.Out
		detach(cmd)
		// Echo the command, as a terminal user would have typed it, so the
		// transcript reads as a sequence of steps rather than bare output.
		fmt.Fprintf(r.Out, "$ git %s\n", strings.Join(args, " "))
	}
	if err := cmd.Run(); err != nil {
		return gitFailed(ctx, err, args)
	}
	return nil
}

// Info is the sync-relevant summary of the working tree.
type Info struct {
	Branch      string
	Dirty       []string // `git status --porcelain` (v1) lines, one per file: uncommitted work
	HasUpstream bool
	Upstream    string // "origin/main"; set only with HasUpstream, since git names an upstream whose ref is gone too
	Ahead       int    // local commits not yet pushed
	Behind      int    // upstream commits not yet pulled
	Fetched     bool   // false = Behind reflects the last fetch, not now
}

// Detached reports that HEAD points at a commit rather than a branch, which
// is how `rev-parse --abbrev-ref HEAD` answers then: with the literal "HEAD".
// A detached HEAD has no upstream, so nothing can be pulled into it or pushed
// from it — and it is also where a stopped rebase leaves the repo.
func (i Info) Detached() bool { return i.Branch == "HEAD" }

// Status gathers Info. With fetch set it first contacts the remote, bounded
// by timeout, because "am I behind?" is the question status exists to answer
// and a stale answer is the usual way machines drift apart. A fetch failure
// (offline, VPN down) is not an error: the counts are still reported, with
// Fetched=false so the caller can say they may be stale.
//
// The fetch cannot prompt and is killed as a process group at the deadline
// (run → runEnv → detach), so timeout is a real bound: status hesitates for
// that long at most, whatever the remote does or fails to do.
func (r Repo) Status(fetch bool, timeout time.Duration) (Info, error) {
	ctx := context.Background()
	var info Info

	if fetch {
		fctx, cancel := context.WithTimeout(ctx, timeout)
		_, err := r.run(fctx, "fetch", "--quiet")
		cancel()
		info.Fetched = err == nil
	}

	out, err := r.run(ctx, statusArgs...)
	if err != nil {
		return info, err
	}
	parseStatusV2(out, &info)
	return info, nil
}

// statusArgs is the one `git status` that Status runs:
//
//	--porcelain=v2 --branch   the branch, its upstream and the ahead/behind
//	                          counts as "# branch.*" headers, then one line
//	                          per change — what used to take three commands
//	                          (rev-parse, status, rev-list)
//	--untracked-files=all     every file in a new directory, not just
//	                          "newtool/": sync asks "commit all of the
//	                          above?" over these lines, and counts them, so
//	                          a directory must not hide what is in it
//
// An unborn branch (a repo straight from `git init` or `cfgsync init`) needs
// no special case here: v2 reports its name in branch.head and no
// branch.ab, so it reads as a branch without an upstream — how Sync then
// makes the first commit and skips pull and push.
var statusArgs = []string{"status", "--porcelain=v2", "--branch", "--untracked-files=all"}

// parseStatusV2 fills info from `git status --porcelain=v2 --branch`.
//
// Headers:
//
//	# branch.head <name> | (detached)   ─▶ Branch ("HEAD" when detached,
//	                                       as rev-parse --abbrev-ref said it)
//	# branch.upstream <remote>/<branch>  ─▶ Upstream (kept only with branch.ab)
//	# branch.ab +<ahead> -<behind>       ─▶ HasUpstream, Ahead, Behind
//
// branch.ab is printed only when the upstream is configured *and* exists,
// so a branch whose upstream was deleted on the remote reads as having
// none — as the rev-list count it replaces did, by failing. branch.upstream,
// on the other hand, is printed whenever one is configured, so the name is
// dropped again at the end when branch.ab never came: an Upstream without
// HasUpstream would name something there is nothing to compare against.
//
// Entries are rewritten as the v1 lines Info.Dirty has always held (see
// v1Line), so ParsePorcelain and everything that shows Dirty are unchanged.
func parseStatusV2(out string, info *Info) {
	for _, ln := range strings.Split(out, "\n") {
		switch {
		case ln == "":
		case strings.HasPrefix(ln, "# branch.head "):
			info.Branch = strings.TrimPrefix(ln, "# branch.head ")
			if info.Branch == "(detached)" {
				info.Branch = "HEAD"
			}
		case strings.HasPrefix(ln, "# branch.upstream "):
			info.Upstream = strings.TrimPrefix(ln, "# branch.upstream ")
		case strings.HasPrefix(ln, "# branch.ab "):
			if f := strings.Fields(strings.TrimPrefix(ln, "# branch.ab ")); len(f) == 2 {
				info.HasUpstream = true
				info.Ahead, _ = strconv.Atoi(strings.TrimPrefix(f[0], "+"))
				info.Behind, _ = strconv.Atoi(strings.TrimPrefix(f[1], "-"))
			}
		case strings.HasPrefix(ln, "#"):
			// branch.oid, stash: nothing Status reports.
		default:
			if v1 := v1Line(ln); v1 != "" {
				info.Dirty = append(info.Dirty, v1)
			}
		}
	}
	if !info.HasUpstream {
		info.Upstream = "" // configured, but its ref is gone: see above
	}
}

// v1Line turns one v2 entry into the v1 form "XY path" (or "XY from -> to"
// for a rename or copy). v2 writes an unmodified side as "." where v1 has a
// space. The path is the rest of the line after a fixed number of fields,
// so a path containing spaces comes through whole.
//
//	1 <XY> <sub> <mH> <mI> <mW> <hH> <hI> <path>                  changed
//	2 <XY> <sub> <mH> <mI> <mW> <hH> <hI> <Xscore> <path>\t<orig> renamed/copied
//	u <XY> <sub> <m1> <m2> <m3> <mW> <h1> <h2> <h3> <path>        unmerged
//	? <path>                                                      untracked
//
// Anything else (an ignored "!" line, which is not asked for) is dropped.
func v1Line(ln string) string {
	xy := func(f string) string { return strings.ReplaceAll(f, ".", " ") }
	switch ln[0] {
	case '?':
		return "?? " + strings.TrimPrefix(ln, "? ")
	case '1':
		if f := strings.SplitN(ln, " ", 9); len(f) == 9 {
			return xy(f[1]) + " " + f[8]
		}
	case '2':
		if f := strings.SplitN(ln, " ", 10); len(f) == 10 {
			to, from, _ := strings.Cut(f[9], "\t")
			return xy(f[1]) + " " + from + " -> " + to
		}
	case 'u':
		if f := strings.SplitN(ln, " ", 11); len(f) == 11 {
			return xy(f[1]) + " " + f[10]
		}
	}
	return ""
}

// TopLevel is the root of the git working tree that contains dir, and false
// when dir is in none. `cfgsync init` uses it to tell "make a new
// repository here" from "this is already, or is inside, one".
func TopLevel(dir string) (string, bool) {
	out, err := Repo{Dir: dir}.run(context.Background(), "rev-parse", "--show-toplevel")
	if err != nil || out == "" {
		return "", false
	}
	return out, true
}

// Init creates a git repository in dir, on whatever initial branch the
// user's git is configured for (init.defaultBranch).
func Init(dir string) error {
	_, err := Repo{Dir: dir}.run(context.Background(), "init", "--quiet")
	return err
}

// TrackedFiles lists every file git tracks, repo-relative.
func (r Repo) TrackedFiles() ([]string, error) {
	out, err := r.run(context.Background(), "ls-files")
	if err != nil || out == "" {
		return nil, err
	}
	return strings.Split(out, "\n"), nil
}

// CommitAll stages everything (including new files) and commits.
func (r Repo) CommitAll(message string) error {
	if err := r.passthrough("add", "--all"); err != nil {
		return err
	}
	return r.passthrough("commit", "--quiet", "-m", message)
}

// StageAll and Commit are CommitAll in two steps, for a caller that needs to
// look at what is staged in between — the secrets check reads the index, since
// after `add --all` the index is exactly what the commit will contain (new
// files included, which no `git diff` of the working tree reports).
func (r Repo) StageAll() error { return r.passthrough("add", "--all") }

// Commit commits whatever is staged.
func (r Repo) Commit(message string) error {
	return r.passthrough("commit", "--quiet", "-m", message)
}

// CommitPaths commits the named repo-relative paths and nothing else.
//
// The add makes a new file known to git (a pathspec commit refuses one that
// is untracked). The commit then names the same paths, which gives git's
// `--only` behaviour: whatever else happens to be staged stays staged and
// out of this commit. Sync uses it for the heartbeat, a file cfgsync writes
// itself, so a generated commit can never carry anyone's half-staged work.
func (r Repo) CommitPaths(message string, paths ...string) error {
	if err := r.passthrough(append([]string{"add", "--"}, paths...)...); err != nil {
		return err
	}
	return r.passthrough(append([]string{"commit", "--quiet", "-m", message, "--"}, paths...)...)
}

// patchArgs make a patch fit for scanning rather than reading:
//
//	--no-ext-diff, --no-textconv  the raw content, whatever diff drivers the
//	                              user has configured
//	-U0                           no context lines, so every content line in a
//	                              hunk is an added or a removed one
//	--no-renames                  a moved file shows as a whole new file; its
//	                              content is outgoing under the new name
var patchArgs = []string{"--no-color", "--no-ext-diff", "--no-textconv", "-U0", "--no-renames"}

// StagedPatch is the index against HEAD: what the next commit will add.
func (r Repo) StagedPatch() (string, error) {
	args := append([]string{"diff", "--cached"}, patchArgs...)
	return r.run(context.Background(), args...)
}

// UnpushedPatches is the patch of every local commit the upstream lacks, each
// preceded by a "commit <short hash>" line. Per-commit patches rather than
// one diff of the range, because a range diff is a net change: something
// added in one commit and deleted in the next vanishes from it, yet both
// commits — and the content — are still pushed.
//
// Merge commits. Plain `git log -p` prints no patch for a merge at all, so a
// secret typed in while resolving a conflict by hand would go out unseen.
// --remerge-diff (git 2.36+) fills that gap with the narrowest possible
// patch: git re-runs the merge itself, conflict markers and all, and diffs
// that against the commit as recorded. The added lines are exactly what a
// person wrote during the merge — the resolution, plus anything slipped in
// beside it (an "evil merge").
//
// Rejected alternatives:
//
//	--diff-merges=first-parent  diffs against the first parent, so it also
//	                            re-reports everything the merged branch
//	                            brought in — usually already on the remote
//	--cc                        combined format ("++", "@@@" hunks) that
//	                            ScanPatch would need a second parser for
//
// The remerge output is an ordinary unified diff (plus a "remerge CONFLICT"
// header line, which ScanPatch ignores like any other header), and the
// merged branch's own commits are in the range anyway when unpushed, so
// nothing is lost by scanning only the resolution.
//
// Errors when the branch has no upstream; callers check Info.HasUpstream.
func (r Repo) UnpushedPatches() (string, error) {
	args := append([]string{"log", "-p", "--remerge-diff", "--format=commit %h"}, patchArgs...)
	return r.run(context.Background(), append(args, "@{upstream}..HEAD")...)
}

// PullRebase replays local commits on top of the remote's. Rebase rather
// than merge keeps a config repo's history linear; with several machines
// committing small independent edits, merge commits would be most of the log.
func (r Repo) PullRebase() error { return r.passthrough("pull", "--rebase") }

// Push publishes the current branch to its upstream.
func (r Repo) Push() error { return r.passthrough("push") }

// Diff returns the uncommitted changes to one repo-relative path (file or
// directory) against HEAD, staged or not. Empty means unchanged — or
// untracked, which `git diff` does not report; see IsTracked.
func (r Repo) Diff(path string) (string, error) {
	return r.run(context.Background(), "diff", "HEAD", "--", path)
}

// IsTracked reports whether git tracks anything at the repo-relative path.
func (r Repo) IsTracked(path string) bool {
	out, err := r.run(context.Background(), "ls-files", "--", path)
	return err == nil && out != ""
}

// DiffText returns a unified diff between two texts, labelled as one file.
// It is not tied to a repo: `git diff --no-index` compares any two files,
// which gives the editor's review page the same diff format (and the same
// renderer) as everything else, without a diff library.
//
// The texts go through temp files because that is the interface git offers.
// They are created 0600 by os.CreateTemp and removed before returning; the
// content is the user's own config, already on this disk.
func DiffText(before, after, label string) (string, error) {
	write := func(content string) (string, error) {
		f, err := os.CreateTemp("", "cfgsync-diff-*")
		if err != nil {
			return "", serr.Wrap(err, "could not create temp file for diff")
		}
		defer f.Close()
		if _, err := f.WriteString(content); err != nil {
			os.Remove(f.Name())
			return "", serr.Wrap(err, "could not write temp file for diff")
		}
		return f.Name(), nil
	}
	a, err := write(before)
	if err != nil {
		return "", err
	}
	defer os.Remove(a)
	b, err := write(after)
	if err != nil {
		return "", err
	}
	defer os.Remove(b)

	cmd := exec.Command("git", "diff", "--no-index", "--no-color", "--", a, b)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	// Exit status 1 is `git diff`'s way of saying "they differ"; only other
	// failures are errors.
	var exit *exec.ExitError
	if err != nil && !(errors.As(err, &exit) && exit.ExitCode() == 1) {
		return "", serr.Wrap(err, "git diff failed", "stderr", strings.TrimSpace(stderr.String()))
	}

	// Drop git's header lines, which name the temp files, and put the real
	// path in their place.
	lines := strings.Split(strings.TrimRight(stdout.String(), "\n"), "\n")
	for len(lines) > 0 && !strings.HasPrefix(lines[0], "@@") {
		lines = lines[1:]
	}
	return "--- " + label + "\n+++ " + label + " (edited)\n" + strings.Join(lines, "\n"), nil
}
