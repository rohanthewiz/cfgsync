# Session: README instructions for setting up and using cfgsync; the first sync on a new repo

**Session ID:** `25cfcc16-29d0-42e8-8a2b-e1942b7623c2`
**Date:** 2026-11-28
**Branch:** main
**Continues:** `2026-1127-2057-machine-id-name-clash`

## Ask

Update cfgsync's README (and the config repo's, as needed) with clear
instructions on how to init and use cfgsync. The config repo's side is its
own session doc of the same name.

## What the walkthrough found

Before writing anything, the documented first-machine path was run with
the built binary in a scratch `$HOME` and a scratch bare remote:
`init` → `adopt` → `git remote add` → `git push -u origin HEAD` →
`cfgsync sync`. It failed twice:

1. `git push -u origin HEAD` → `src refspec HEAD does not match any`.
   `init` makes no commit (by design, `core.Init`), and neither does
   `adopt`, so there was nothing to push. `init`'s own printed "next:" list
   had the same order.
2. Worse: on that fresh repo, `cfgsync status` and `cfgsync sync` both
   failed with `git rev-parse --abbrev-ref HEAD … unknown revision`. An
   unborn branch has a name but no commit, and `gitx.Repo.Status` resolved
   the branch with rev-parse. So `core.Init`'s comment — "the first
   `cfgsync sync` commits whatever is there" — was false, and the only way
   past `init` was a commit made by hand.

Everything after a first commit worked: status, sync with and without an
upstream, heartbeats, a second clone registering (`machine laptop --tags`),
apply's backup of a real file, and its sync.

## What changed in the code

- **`internal/gitx/gitx.go`, `Status`**: when rev-parse cannot resolve HEAD,
  read the branch name with `git symbolic-ref --short HEAD`; if that fails
  too, return the rev-parse error. Nothing else needed changing — porcelain
  status works without a commit, and the upstream count fails, so the
  branch reads as having no upstream, and `Sync` makes the first commit
  (after Confirm and the secrets check) and skips pull, heartbeat and push,
  ending "done locally … to publish: git push -u origin main". The
  `@{upstream}..HEAD` callers (`UnpushedPatches`, the log helpers) were
  already gated on `HasUpstream`.
- **`cmd/cfgsync/init.go`**: the printed next steps now put `cfgsync sync`
  (first commit, local) before `git remote add` / `git push -u`, with a
  comment saying why and that the README follows the same order.
- **Tests**, both failing without the fix (checked by reverting it):
  `TestStatusOnAnUnbornBranch` (`internal/gitx/timeout_test.go`) and
  `TestFirstSyncAfterInit` (`internal/core/init_test.go`), which follows the
  README's order: init, adopt, sync (committed, no upstream, named branch,
  manifest and file tracked), bare remote + `push -u`, sync (upstream now).
- The web app was probed on an unborn repo (dashboard, health, items,
  machines, sync, git, adopt, unlinked): all 200, no git errors.
- `go vet ./...` and `go test ./...` pass; `gofmt -l` clean.

## What changed in the README

- Top: the command block gains `init`, `machine`, `version`, plus a
  one-line summary of the workflow and `cfgsync help` for flags.
- **Getting started** rewritten as numbered steps, each with what it does:
  - a diagram of the model (each machine a clone, files linked into it,
    sync through a private remote);
  - *First machine*: 1 `init` (what it writes, tags, renaming the entry
    with `machine <name> --claim <hostname>` — tried in the sandbox —, its
    refusals), 2 `adopt` (default repo path rule, `--as`, `--tags`/`--only`,
    its refusals), 3 first `cfgsync sync` (local commit, secrets check),
    4 publish to an **empty** private repo and `push -u` once, 5 `sync`
    from then on;
  - *Starting from an existing dotfiles repo*: init at its top level,
    hand-written items for files already there, apply (a link resolving to
    the right file, relative ones included, is left alone — checked in
    `linker.Inspect`);
  - *Every other machine*: install + clone, register, preview + apply,
    publish; the name-clash and `--claim` paragraphs kept.
- **Day to day** (new): a task → command table, then notes on `sync`,
  `status` (skipped items show their reason), new files reaching other
  machines, tags being replaced not added (`RegisterMachine` →
  `SetMachineTags`), stopping managing a file, and running from anywhere.
- *What each command does*: the no-upstream sentence now says that is how a
  new repo's first commit is made.

## Found, not fixed: removing an item leaves its links (N-041)

Writing *Stop managing a file* meant checking what removal does. In the
sandbox, deleting an `[[item]]` by hand and running `apply` reported
nothing and left the link; `status -v` then lists the file as unlinked.
`apply` only considers items still in the manifest — a leftover is a
listed item that no longer applies. The web app's Remove form says
"Unticked, the link is removed…", and `DeleteItem`'s comment says the next
apply removes it; both are wrong. The README describes the real behaviour,
with a copy-back recipe tested on a linked file and a linked directory
(`t=$(readlink "$f") && rm "$f" && cp -R "$t" "$f"`). Raised as N-041.

## Publishing

The README's new steps depend on the `Status` fix: anyone installing
`@latest` before it is pushed hits the old failure at the first sync. The
two go out in the same push.

## Next

Closed: None. Declined: None. Raised: N-041.
Deferred: None. Promoted: None. Moved: None.
Updated: None. Full list: `ai_docs/todo/next-list.md`.
