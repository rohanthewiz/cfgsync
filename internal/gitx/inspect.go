package gitx

import (
	"context"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/rohanthewiz/serr"
)

// This file holds the read-only questions the web app's Git and Sync pages
// ask. None of them changes the working tree, the index or any ref — with one
// documented exception in PreviewPatch, which writes blobs to the object
// store (inert until something refers to them, and swept by `git gc`).

// Commit is one line of history.
type Commit struct {
	Hash    string // abbreviated
	Author  string
	When    time.Time
	Subject string
}

// Log returns up to n commits reachable from rangeSpec ("" = HEAD), newest
// first.
func (r Repo) Log(n int, rangeSpec string) ([]Commit, error) {
	var extra []string
	if rangeSpec != "" {
		extra = []string{rangeSpec}
	}
	return r.log(n, extra...)
}

// LogPath is Log restricted to commits touching a repo-relative path. The
// path goes after "--", so it can never be read as an option or a revision.
func (r Repo) LogPath(n int, path string) ([]Commit, error) {
	return r.log(n, "--", path)
}

// log runs `git log` with one line per commit. Fields are separated by the
// ASCII unit separator, which cannot appear in a subject line typed by a
// person, so no quoting is needed.
func (r Repo) log(n int, extra ...string) ([]Commit, error) {
	args := append([]string{"log", "-n", strconv.Itoa(n), "--format=%h%x1f%an%x1f%aI%x1f%s"}, extra...)
	out, err := r.run(context.Background(), args...)
	if err != nil || out == "" {
		return nil, err
	}
	var commits []Commit
	for _, ln := range strings.Split(out, "\n") {
		f := strings.SplitN(ln, "\x1f", 4)
		if len(f) != 4 {
			continue
		}
		when, _ := time.Parse(time.RFC3339, f[2])
		commits = append(commits, Commit{Hash: f[0], Author: f[1], When: when, Subject: f[3]})
	}
	return commits, nil
}

// Unpushed returns the commits on HEAD that the upstream lacks. Empty, not an
// error, when the branch has no upstream: nothing would be pushed.
func (r Repo) Unpushed() []Commit {
	cs, err := r.Log(200, "@{upstream}..HEAD")
	if err != nil {
		return nil
	}
	return cs
}

// Incoming returns the upstream commits HEAD lacks, as of the last fetch.
func (r Repo) Incoming() []Commit {
	cs, err := r.Log(200, "HEAD..@{upstream}")
	if err != nil {
		return nil
	}
	return cs
}

// Change is one entry of `git status --porcelain`.
//
//	XY PATH            X = index status, Y = worktree status
//	?? new-file        untracked
//	R  old -> new      a rename staged in the index
type Change struct {
	X, Y byte
	Path string
	From string // renames only
}

// Untracked reports a file git has never seen.
func (c Change) Untracked() bool { return c.X == '?' }

// Unmerged reports a path left in conflict: both sides changed it and nobody
// has said which result stands. Porcelain marks these with a U on either
// side, or with both sides adding (AA) or both deleting (DD) the path.
//
// It matters to sync because `git add --all` *is* how a conflict is declared
// resolved. Staging such a path as it stands records the file with its
// <<<<<<< markers as the resolution.
func (c Change) Unmerged() bool {
	return c.X == 'U' || c.Y == 'U' || (c.X == 'A' && c.Y == 'A') || (c.X == 'D' && c.Y == 'D')
}

// Label words the status for a person, preferring the worktree's side since
// that is what the user changed most recently.
func (c Change) Label() string {
	code := c.Y
	if code == ' ' {
		code = c.X
	}
	switch code {
	case '?':
		return "new"
	case 'M':
		return "modified"
	case 'A':
		return "added"
	case 'D':
		return "deleted"
	case 'R':
		return "renamed"
	case 'C':
		return "copied"
	case 'U':
		return "conflict"
	case 'T':
		return "type changed"
	}
	return string([]byte{c.X, c.Y})
}

// ParsePorcelain turns Info.Dirty lines into Changes. Paths git quoted
// (non-ASCII, spaces at the ends) are unquoted on a best-effort basis; they
// are for display and for a `git diff -- path`, where git accepts the
// unquoted form.
func ParsePorcelain(lines []string) []Change {
	var out []Change
	for _, ln := range lines {
		if len(ln) < 4 {
			continue
		}
		c := Change{X: ln[0], Y: ln[1], Path: ln[3:]}
		if from, to, ok := strings.Cut(c.Path, " -> "); ok {
			c.From, c.Path = unquote(from), to
		}
		c.Path = unquote(c.Path)
		out = append(out, c)
	}
	return out
}

func unquote(p string) string { return strings.Trim(p, `"`) }

// PreviewPatch answers "what would `git add --all && git commit` put in the
// next commit?" without touching the real index.
//
// The obvious ways to see that both fall short: `git diff HEAD` omits
// untracked files, which is exactly where a stray credential file appears;
// `git add --all` would answer it by staging for real, behind the user's
// back. Instead the index is copied to a temp file, and git is pointed at
// the copy with GIT_INDEX_FILE:
//
//	.git/index ──copy──▶ /tmp/cfgsync-index-*
//	                        │ GIT_INDEX_FILE=… git add --all
//	                        │ GIT_INDEX_FILE=… git diff --cached   (the patch)
//	                        ▼
//	                      removed
//
// The real index, and so `git status`, are as they were. `add` does write
// the new content's blobs into .git/objects — harmless: unreferenced objects
// change nothing and `git gc` sweeps them.
func (r Repo) PreviewPatch() (string, error) {
	ctx := context.Background()
	indexPath, err := r.run(ctx, "rev-parse", "--git-path", "index")
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(indexPath) {
		indexPath = filepath.Join(r.Dir, indexPath)
	}
	tmp, err := os.CreateTemp("", "cfgsync-index-*")
	if err != nil {
		return "", serr.Wrap(err, "could not create temp index")
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if src, err := os.Open(indexPath); err == nil {
		_, err = io.Copy(tmp, src)
		src.Close()
		if err != nil {
			tmp.Close()
			return "", serr.Wrap(err, "could not copy index")
		}
	}
	// A fresh repo has no index file yet; an empty temp file is not a valid
	// index, so remove it and let git create one at that path.
	info, _ := tmp.Stat()
	tmp.Close()
	if info != nil && info.Size() == 0 {
		os.Remove(tmpPath)
	}

	env := []string{"GIT_INDEX_FILE=" + tmpPath}
	if _, err := r.runEnv(ctx, env, "add", "--all"); err != nil {
		return "", err
	}
	args := append([]string{"diff", "--cached"}, patchArgs...)
	return r.runEnv(ctx, env, args...)
}

// runEnv is run with extra environment variables. It is the one place a git
// command whose output cfgsync captures is executed, so all of them are
// detached: unable to prompt, and killable as a group when ctx ends (see
// detach in gitx.go). Most are local and finish in milliseconds; the property
// matters for the ones that reach the network, and applying it to every
// command means a new network command cannot be added without it.
func (r Repo) runEnv(ctx context.Context, env []string, args ...string) (string, error) {
	cmd := r.command(ctx, args...)
	detach(cmd, env...)
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", gitFailed(ctx, err, args, "stderr", strings.TrimSpace(stderr.String()))
	}
	return strings.TrimRight(stdout.String(), "\n"), nil
}

// Fetch contacts the remote, bounded by timeout. Used by the web app's
// "check remote" button and its optional background fetch; Status(true, …)
// does the same as part of a status report.
//
// The bound holds even when the remote accepts the connection and then says
// nothing — the case that used to hang, since the transport helper outlived
// the killed git. runEnv's process-group kill is what makes it hold; it also
// supplies the GIT_TERMINAL_PROMPT=0 this function used to set itself.
func (r Repo) Fetch(timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	_, err := r.runEnv(ctx, nil, "fetch", "--quiet")
	return err
}

// gitPath resolves a path inside the git directory (FETCH_HEAD,
// rebase-merge, …) the way git itself does, which also covers worktrees and
// a .git that is a file.
func (r Repo) gitPath(name string) string {
	p, err := r.run(context.Background(), "rev-parse", "--git-path", name)
	if err != nil {
		return ""
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(r.Dir, p)
	}
	return p
}

// LastFetch is when the remote was last contacted successfully — FETCH_HEAD
// is rewritten by every fetch and pull. Zero if never.
func (r Repo) LastFetch() time.Time {
	if fi, err := os.Stat(r.gitPath("FETCH_HEAD")); err == nil {
		return fi.ModTime()
	}
	return time.Time{}
}

// RebaseInProgress reports a stopped `pull --rebase`: the state a sync that
// met a conflict leaves behind.
func (r Repo) RebaseInProgress() bool {
	// Both markers resolved by one git process; this runs on every refresh
	// of the web app's top bar.
	for _, p := range r.gitPaths("rebase-merge", "rebase-apply") {
		if p != "" {
			if _, err := os.Stat(p); err == nil {
				return true
			}
		}
	}
	return false
}

// gitPaths is gitPath for several names in one git process: rev-parse prints
// one line per --git-path, in order. A name that could not be resolved comes
// back as "", and so does every name if git itself failed.
func (r Repo) gitPaths(names ...string) []string {
	out := make([]string, len(names))
	args := []string{"rev-parse"}
	for _, n := range names {
		args = append(args, "--git-path", n)
	}
	res, err := r.run(context.Background(), args...)
	if err != nil {
		return out
	}
	lines := strings.Split(res, "\n")
	for i := range out {
		if i >= len(lines) || lines[i] == "" {
			continue
		}
		out[i] = lines[i]
		if !filepath.IsAbs(out[i]) {
			out[i] = filepath.Join(r.Dir, out[i])
		}
	}
	return out
}

// operations are the multi-step git commands that park their state in the
// git directory while they wait for a person, each with the path whose
// presence means "stopped half-way".
var operations = []struct{ marker, name string }{
	{"rebase-merge", "rebase"}, // interactive and the default merge backend
	{"rebase-apply", "rebase"}, // the older apply backend (and `git am`)
	{"MERGE_HEAD", "merge"},
	{"CHERRY_PICK_HEAD", "cherry-pick"},
	{"REVERT_HEAD", "revert"},
}

// Operation names the git operation stopped half-way in this repo — "rebase",
// "merge", "cherry-pick" or "revert" — or "" when there is none.
//
// It is RebaseInProgress widened to everything that leaves the tree in the
// same condition: files possibly holding conflict markers, HEAD possibly
// detached, and a next step only the person who started it can choose. Sync
// asks this before it stages anything (core.SyncBlockers).
func (r Repo) Operation() string {
	markers := make([]string, len(operations))
	for i, op := range operations {
		markers[i] = op.marker
	}
	for i, p := range r.gitPaths(markers...) {
		if p == "" {
			continue
		}
		if _, err := os.Stat(p); err == nil {
			return operations[i].name
		}
	}
	return ""
}

// Conflicts lists files with unresolved merge conflicts.
func (r Repo) Conflicts() []string {
	out, err := r.run(context.Background(), "diff", "--name-only", "--diff-filter=U")
	if err != nil || out == "" {
		return nil
	}
	return strings.Split(out, "\n")
}

// AbortRebase returns the branch to where it was before the pull, keeping
// the local commit the sync made. It is the one way out of a conflicted sync
// the browser offers; resolving the conflict is an editor's job (a declined
// non-goal for the web app).
func (r Repo) AbortRebase() error { return r.passthrough("rebase", "--abort") }

// UpstreamRemote names the remote the current branch tracks ("origin"), or
// "" when there is no upstream.
func (r Repo) UpstreamRemote() string {
	up, err := r.run(context.Background(), "rev-parse", "--abbrev-ref", "--symbolic-full-name", "@{upstream}")
	if err != nil {
		return ""
	}
	remote, _, _ := strings.Cut(up, "/")
	return remote
}

// RemoteURL is the remote's URL with any credentials removed. The redaction
// is not cosmetic: this repo once had a token embedded in a remote URL, and
// whatever a page shows can end up in a screenshot or a transcript.
func (r Repo) RemoteURL(remote string) string {
	if remote == "" {
		return ""
	}
	u, err := r.run(context.Background(), "remote", "get-url", remote)
	if err != nil {
		return ""
	}
	return RedactURL(u)
}

var userinfoRe = regexp.MustCompile(`^([a-zA-Z][a-zA-Z0-9+.-]*://)[^/@]*@`)

// RedactURL drops the userinfo part of a URL ("https://user:<token>@host/x" →
// "https://host/x"). scp-style addresses (git@github.com:me/repo) carry a
// user but never a secret, and are left alone.
func RedactURL(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.User != nil && u.Scheme != "" {
		u.User = nil
		return u.String()
	}
	return userinfoRe.ReplaceAllString(raw, "$1")
}

// UserEmail is the email a commit in this repo would be authored with, or ""
// when none is configured — in which case, with user.useConfigOnly set (see
// git/.gitconfig), git refuses to commit and a sync would stop there.
// Run inside the repo, `git config` follows includes, so the answer is the
// effective one.
func (r Repo) UserEmail() string {
	out, err := r.run(context.Background(), "config", "user.email")
	if err != nil {
		return ""
	}
	return out
}

// Head is the newest commit, for compact displays.
func (r Repo) Head() (Commit, bool) {
	cs, err := r.Log(1, "")
	if err != nil || len(cs) == 0 {
		return Commit{}, false
	}
	return cs[0], true
}

// StatusFingerprint is the porcelain status with the branch line (which
// carries ahead/behind) — a cheap value that changes whenever anything a
// status page would show changes. `--no-optional-locks` stops git from
// refreshing the index as a side effect, so polling this never takes
// index.lock out from under a concurrent commit or pull.
func StatusFingerprint(dir string) (string, error) {
	return Repo{Dir: dir}.run(context.Background(), "--no-optional-locks", "status", "--porcelain", "--branch")
}
