# Session: `cfgsync behind`, the shell-startup notice when the repo trails its remote (N-011)

**Session ID:** `f9a2b922-efd6-4ff5-a782-eb457ea7ef22`
**Date:** 2026-12-17
**Branch:** main
**Continues:** `2026-1217-1757-n036-n042-n022-n043-unknown-name-nested-repo-safari`

## Ask

Build N-011: a notice at shell startup when the config repo is behind its
remote. A terminal-only machine had no way to learn this. The web app shows
it in its top bar. The earlier `/work-next-list` run skipped this item
because one decision belonged to the user: should the notice fetch?

## The decision: fetch in the background, on by default

The user was offered three options:

1. background fetch, on by default, `--offline` to opt out
2. the same, but opt-in
3. never fetch

They chose (1), which was the recommendation. Reasons:

- `cfgsync status` and `cfgsync doctor` already fetch by default and take
  `--offline`, so (1) matches the CLI's existing convention.
- A terminal-only machine that forgets to pull seldom fetches either. A
  count read only from the local tracking ref would stay silent on exactly
  the machine the notice is for.

The fetch is never waited for, so the notice is one shell late. That was
accepted in exchange for a startup that never waits on the network.

## What was built

```
shell starts ─▶ LocateRepo ─▶ Behind ──▶ notice, if commits > 0   (printed now)
                                     └─▶ FetchDue? ─▶ cfgsync _fetch, detached
                                                      (the next shell reads
                                                       what it fetched)
```

- **`cfgsync behind [--offline] [--fetch-every 1h]`**
  (`cmd/cfgsync/behind.go`)
  - When there is something to pull, it prints one line on stdout:
    `` cfgsync: 3 commits behind origin/main — `cfgsync sync` to pull them ``.
  - It prints nothing when the repo is current, or when there is nothing to
    compare against (no upstream, a detached HEAD).
  - It exits 0 either way. A startup file's last command sets `$?` for the
    first prompt, and many prompts show a non-zero status in red.
  - Real errors, such as no repo found, go to stderr. A startup line that
    failed silently on every shell would never get fixed.
- **One git process** (`gitx.Repo.Tracking`). It runs `git status
  --porcelain=v2 --branch --untracked-files=no --ignore-submodules=all`
  with `GIT_OPTIONAL_LOCKS=0`.
  - Why status and not `rev-list --count HEAD..@{u}`: status reports every
    "nothing to compare" case (no upstream, the upstream's ref gone,
    detached, unborn) by leaving out `branch.ab`. rev-list fails with a
    different message in each case.
  - Why optional locks off: plain `git status` rewrites a stale index under
    `index.lock`. A shell opening while a sync commits could then make that
    sync's `git add` fail.
  - Measured: a bare `git --version` costs about 70 ms on this Mac. A warm
    `behind` takes 0.10–0.15 s in total.
- **Fetch timestamps without starting git** (`gitx.Repo.FetchTimes`,
  `gitPathsQuick`). When `<repo>/.git` is a plain directory and
  `GIT_DIR`/`GIT_COMMON_DIR` are unset, FETCH_HEAD and the marker are read
  straight from it. A `.git` file (worktree, submodule) falls back to
  `git rev-parse --git-path`.
- **Rate limit** (`core.BehindReport.FetchDue`). A fetch is due when there
  is an upstream and neither the last successful fetch (FETCH_HEAD) nor the
  last attempt started is newer than `--fetch-every`.
  - Attempts are recorded in `.git/cfgsync-fetch-started`, written before
    the fetch starts. git rewrites FETCH_HEAD only on success, so without
    the marker an offline machine would start a fetch with every shell.
  - If the marker can't be written, no fetch is started.
- **The fetch itself.** `behind` starts `cfgsync _fetch --repo <dir>`, a
  hidden subcommand not shown in the usage text.
  - It runs in its own session (`Setsid`, `cmd/cfgsync/session_unix.go`):
    no job line in the shell, no SIGHUP when the terminal closes, no
    terminal to prompt on.
  - Its stdin, stdout and stderr are /dev/null.
  - Why re-run cfgsync rather than start `git fetch` directly: nothing
    waits on an abandoned git, so nothing would enforce a deadline on it.
    The `_fetch` child calls `core.BackgroundFetch`, which is
    `gitx.Repo.Fetch(FetchTimeout)` with its process-group kill at 6 s.
  - Failures are not reported, since `_fetch` has nowhere to print.
    `doctor`'s "The remote was checked recently" warns once the last
    successful fetch is a week old.
- **Repo lookup** (`core.LocateRepo`). It uses Open's order: flag >
  `$CFGSYNC_REPO` > cwd walk > last used. It differs from Open in three
  ways:
  - Local state is opened only for the last step, and not at all when the
    database file doesn't exist yet. A read never creates it.
  - Nothing is written. Open records the "last used" repo on each run.
  - The manifest and machine name are not loaded, so a typo in the
    manifest cannot become an error on every shell startup.
- **`gitx.Info.Upstream`** is a new field, parsed from `branch.upstream`.
  It is kept only when `branch.ab` is present, since git names an upstream
  whose ref is gone too.
- **Non-unix:** `session_other.go` leaves the detach out. cfgsync has
  never been run there. The Windows cross-build compiles.

## Checked

- New tests, all passing with the full suite (`go test ./...`, `go vet`,
  gofmt clean; cross-builds for windows/amd64 and linux pass):
  - `TestTracking`: before and after a fetch, detached HEAD, upstream ref
    gone.
  - `TestTrackingLeavesTheIndexAlone`: has a control that skips the test
    when git would not have refreshed the index anyway. A mutation check
    with the `GIT_OPTIONAL_LOCKS=0` guard removed makes it fail.
  - `TestGitPathsQuickMatchesGit`, `TestFetchTimes` (the marker doesn't
    dirty the repo's status).
  - `TestFetchDue`: table test, including "attempt recent, fetch old" and
    `every 0`.
  - `TestLocateRepo`: covers env, a wrong flag, not found, from inside the
    repo and from last used. It asserts that no database is created and
    none is written.
  - `TestBehind`: end to end against a bare remote.
  - `TestBehindNotice`: the wording, singular and plural.
- By hand, with the built binary in a throwaway HOME:
  - First run: no notice, the fetch started, the marker written, and
    FETCH_HEAD present after 2 s.
  - Second run: `cfgsync: 2 commits behind origin/main …`.
  - No `~/.config` was created.
- By hand, against a remote that accepts connections and never answers
  (a small Python listener):
  - `behind` returned in 0.10 s.
  - Its `_fetch` had ppid 1, pgid equal to its own pid, stat `Ss`, and no
    tty. It was gone by 9 s.
  - A second run inside the interval started no new fetch.

A pitfall worth remembering for the next hand test of this kind: the first
silent-remote attempt raced the listener's port file and proved nothing.
Wait for the file to appear. Filter `ps` by the test's own paths, since
this machine runs other `git remote-https` processes of its own.

## Known and accepted

- A background fetch that overlaps a sync's pull can make the pull fail on
  a ref lock. The window is milliseconds and fetches happen at most once
  an hour. The web app's auto-fetch has the same exposure.
- The README makes no p10k-specific instant-prompt note. Not verified, so
  left out.

## Files

- New: `cmd/cfgsync/behind.go`, `behind_test.go`, `session_unix.go`,
  `session_other.go`; `internal/core/behind.go`, `behind_test.go`;
  `internal/gitx/behind.go`, `behind_test.go`
- Changed: `cmd/cfgsync/main.go` (usage, dispatch, hidden `_fetch`),
  `internal/gitx/gitx.go` (`Info.Upstream`), `README.md` (day-to-day row,
  the notice bullet, the network-bounds paragraph),
  `ai_docs/todo/next-list.md`

## Next

Closed: N-011. Declined: None. Raised: None.
Deferred: None. Promoted: None. Moved: None.
Updated: None. Full list: `ai_docs/todo/next-list.md`.
