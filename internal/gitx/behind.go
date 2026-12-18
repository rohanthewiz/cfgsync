package gitx

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/rohanthewiz/serr"
)

// This file is the git side of `cfgsync behind`, the notice a shell startup
// file prints when the repo trails its remote. Everything here is shaped by
// where that runs — at the start of every interactive shell — so the
// governing constraints are cost and side effects, not completeness:
//
//   - One git process on the common path. Each one costs tens of
//     milliseconds before it does anything (measured ~70 ms on macOS, where
//     /usr/bin/git is a shim), and a shell's startup budget is small.
//   - Nothing written that another git could be waiting on. See Tracking.
//   - Never the network. The fetch that keeps the answer fresh is started
//     elsewhere, detached, and its outcome is read by the *next* shell.

// Tracking is where HEAD stands against its upstream, as the local
// remote-tracking ref last recorded it. Nothing here contacts the remote:
// the counts are as fresh as the last fetch (or pull), and no fresher.
type Tracking struct {
	Upstream string // "origin/main"; "" when there is nothing to compare against
	Ahead    int    // local commits not yet pushed
	Behind   int    // upstream commits not yet pulled
}

// Tracking reads the branch headers of one `git status`, bounded by timeout.
//
// Why status and not `rev-list --count HEAD..@{u}`: status answers every
// "nothing to compare against" case — no upstream configured, the upstream's
// ref gone, a detached HEAD (which is also how a stopped rebase looks), an
// unborn branch — by simply leaving branch.ab out, where rev-list fails with
// a different message for each. Telling those failures from a real one would
// mean matching git's English. The cost is a stat of each tracked file,
// which in a config repo is noise next to the cost of starting git.
//
// The flags keep that cost down and the call side-effect free:
//
//	--untracked-files=no      no directory walk for files git does not track
//	--ignore-submodules=all   no recursion into a submodule's own status
//	GIT_OPTIONAL_LOCKS=0      no index refresh. Plain `git status` rewrites
//	                          the index when stat data is stale, taking
//	                          index.lock to do it — and a shell opening while
//	                          a sync commits would then make that sync's
//	                          `git add` fail on "index.lock exists".
//
// The timeout is a backstop for a working tree on a hung network
// filesystem; a startup file must not wait on it forever.
func (r Repo) Tracking(timeout time.Duration) (Tracking, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	out, err := r.runEnv(ctx, []string{"GIT_OPTIONAL_LOCKS=0"},
		"status", "--porcelain=v2", "--branch", "--untracked-files=no", "--ignore-submodules=all")
	if err != nil {
		return Tracking{}, err
	}
	var info Info
	parseStatusV2(out, &info)
	// parseStatusV2 only keeps Upstream alongside HasUpstream, so an empty
	// name already means "no counts", and the zero counts are right for it.
	return Tracking{Upstream: info.Upstream, Ahead: info.Ahead, Behind: info.Behind}, nil
}

// fetchMarker is the file, inside the git directory, whose modification
// time records when cfgsync last *started* a background fetch.
//
// FETCH_HEAD alone cannot rate-limit those fetches, because git rewrites it
// only when a fetch succeeds. Offline, or with a credential that has
// expired, every new shell would find FETCH_HEAD as old as before and start
// another fetch, each one hanging on the network until its deadline. The
// marker is written before the fetch starts, so a failed attempt counts
// against the interval exactly as a successful one does.
//
// It lives in the git directory rather than in cfgsync's state database for
// two reasons: it belongs to this repo (a second repo, through --repo, has
// its own), and writing it needs no lock that the web app might hold. Git
// ignores files in its directory that it does not know.
const fetchMarker = "cfgsync-fetch-started"

// FetchTimes reports the last successful fetch (FETCH_HEAD, rewritten by
// every fetch and pull, whoever ran it) and the last background fetch
// cfgsync started (fetchMarker). Either is zero when it never happened.
func (r Repo) FetchTimes() (fetched, started time.Time) {
	paths := r.gitPathsQuick("FETCH_HEAD", fetchMarker)
	mtime := func(p string) time.Time {
		if p == "" {
			return time.Time{}
		}
		if fi, err := os.Stat(p); err == nil {
			return fi.ModTime()
		}
		return time.Time{}
	}
	return mtime(paths[0]), mtime(paths[1])
}

// MarkFetchStarted records that a background fetch is starting now. The
// caller should start no fetch when this fails: an attempt that cannot be
// recorded would be repeated by every shell, which is the very thing the
// marker exists to prevent.
func (r Repo) MarkFetchStarted() error {
	p := r.gitPathsQuick(fetchMarker)[0]
	if p == "" {
		return serr.New("could not locate the git directory", "repo", r.Dir)
	}
	// Only the modification time is read back. The content says the same
	// thing for a person who comes across the file and wonders what it is.
	stamp := []byte("cfgsync started a background fetch at " + time.Now().Format(time.RFC3339) + "\n")
	if err := os.WriteFile(p, stamp, 0o644); err != nil {
		return serr.Wrap(err, "could not record the background fetch", "path", p)
	}
	return nil
}

// gitPathsQuick is gitPaths without starting git in the usual layout. When
// the repo's .git is a plain directory, and nothing in the environment
// redirects git elsewhere, every path git would name is simply inside it:
//
//	<repo>/.git            a directory  ─▶  <repo>/.git/<name>, no git process
//	<repo>/.git            a file       ─▶  ask git: a linked worktree or a
//	                                        submodule, where some names live
//	                                        in a separate "common" directory
//	GIT_DIR / GIT_COMMON_DIR set        ─▶  ask git: the layout is not ours
//	                                        to guess
//
// Only the first case is common, and it is the one taken at every shell
// startup; the others pay for one `git rev-parse` and get git's own answer.
func (r Repo) gitPathsQuick(names ...string) []string {
	dotGit := filepath.Join(r.Dir, ".git")
	if os.Getenv("GIT_DIR") == "" && os.Getenv("GIT_COMMON_DIR") == "" {
		if fi, err := os.Stat(dotGit); err == nil && fi.IsDir() {
			out := make([]string, len(names))
			for i, n := range names {
				out[i] = filepath.Join(dotGit, n)
			}
			return out
		}
	}
	return r.gitPaths(names...)
}
