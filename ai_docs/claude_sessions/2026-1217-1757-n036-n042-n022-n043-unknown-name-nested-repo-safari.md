# Session: unknown machine name (N-036), nested repos refused by adopt (N-042), the control panel in WebKit (N-022) and Safari's "connecting…" (N-043)

**Session ID:** `26d9cf5b-2379-45cc-9e3c-20613f7214e1`
**Date:** 2026-12-17
**Branch:** main
**Continues:** `2026-1217-1740-n029-n030-n032-doctor-manifest-lint-describe`

## Ask

The same `/work-next-list` run: third and final wrap. The triage is in
`2026-1217-1730-…`. This batch finishes every item that was doable here.

## N-036: no guessed count under an unknown name

When state can't be read, `Env.IdentityErr` is set. Pending was then
counted under the hostname (a guess), and the dashboard linked "N need
attention" to a `#plan` it doesn't render in that state. Re-checking found
the same guess in three more places: the Health check "Every link is in
place", the sync page's apply step, and `cfgsync status`'s last line,
which suggested `cfgsync apply` (it refuses).

What each place does now:

- **Dashboard headline:** "no plan: machine name unknown", linked to
  Health.
- **Top bar pill and Dashboard nav badge:** "?". The pill links to Health.
  A new `pulse.NameUnknown` drives this. The pulse JSON sends `"?"`, which
  `ui.js` writes as text, and `"?" > 0` is false, so the warning tone goes
  too.
- **Health "Every link is in place":** info level, "not known: which items
  apply depends on this machine's name, which could not be read". The
  failing "This machine's name is known" check already carries the fix.
- **Sync page apply step** and **`cfgsync status`:** say the count is not
  known.

Checked:

- `TestPendingIsUnknownWithoutAName`: the pill, the badge and the JSON.
- `TestDashboardWithoutAName`: state file `chmod 000`; `/` and `/sync`.
- `cfgsync status` with an unreadable state file.
- A headless Chrome screenshot of the dashboard in that state: "? to
  apply", "?" on the badge, the new headline.

Commit `018aae3`.

## N-042: adopt refuses a directory holding a git repository

`PlanAdopt` walks the directory for a `.git` entry and refuses, naming
the nested path. The entry can be a directory, or a file (a submodule's
or worktree's). The directory itself counts ("is itself a git
repository"). Symlinks aren't followed, matching what `git add` sees.

Refused rather than warned, because the failure is silent everywhere
else. The adopting machine keeps working, `git add --all` prints only a
hint, and the other clones get an empty gitlink.

Checked:

- `TestPlanAdoptRefusesANestedRepo`: a clone, a `.git` file, the
  directory itself, and a plain directory that still adopts.
- `cfgsync adopt --dry-run` on a scratch `~/.tool` holding a `git init`ed
  `vendor/lib`.

**The config repo's half moved to rosync** as N-104 (rosync `301a2c9`,
pushed; Next ID there N-105): marketplace plugins through
`settings.json`, and mods outside a shell. The text was carried over,
noting that cfgsync now refuses the plugins clone. N-042 closed in
cfgsync. Commit `9a0f9d9`.

## N-022 (Validate): the control panel in WebKit; Firefox left

**Tools available.** Playwright 1.61 was in the npx cache
(`~/.npm/_npx/…/node_modules`), and its WebKit 26.5 build (the Safari
engine) was in `~/Library/Caches/ms-playwright/webkit-2311`. Its Firefox
build wasn't installed. Firefox Developer Edition 149 is.

**WebKit.** A script in the scratchpad drove `cfgsync serve` on a scratch
repo:

| Check | Result |
|---|---|
| secure context on `http://127.0.0.1` | yes |
| Web Locks, BroadcastChannel, `<dialog>.showModal`, `color-mix()` | all present |
| top bar background (a `color-mix()` of a variable) | resolves |
| tab 1 leads the stream: "live" | **failed**: stayed "connecting…" (N-043) |
| tab 2 follows: "… (shared)" | passes |
| three tabs, one stream (Settings: "Live tabs") | "1 connected" |
| tab 2 takes over when tab 1 closes | passes |
| ⌘K palette opens as a modal, filters, Escape closes | passes |
| a sync job run from the sync page | finishes |

The sync job needed a git email in the scratch repo; without one the
button is disabled, which is the blocker working as intended. The job
finished before its page loaded, so the job page's *live* stream wasn't
exercised. N-022 says so.

**Firefox.** It couldn't run here:

- `firefox --headless --screenshot` hung; the task was stopped.
- Playwright's WebDriver BiDi launcher (`firefox.launch({ channel:
  'moz-firefox', executablePath })`) timed out.
- The log said why: "sandbox_extension_issue_file_to_process failed …
  Operation not permitted". The agent's sandbox blocks Firefox's content
  process.

No Firefox process was left running. N-022 stays in Validate with the
Firefox steps written out.

## N-043: Safari said "connecting…" for up to 20 s

Raised by N-022's check and fixed in the same run. A raw socket on
`/events` showed the response headers at 0 s and the first body bytes (a
`:keepalive`) at 19.4 s. Chrome fires an EventSource's open on the
headers; WebKit waits for body bytes. Events themselves would still have
arrived; only the indicator lagged.

**The fix needed no rweb change.** rweb v0.3.0 already has
`SSECfg.SendConnectedEvent`, which writes `event: message` / `data:
Connected` when a stream opens. Both readers in `ui.js` (`/events` and a
job's stream) `JSON.parse` each message and skip one that fails. The
option affects every stream, job streams included. cfgsync's options
moved into `serverOptions(addr, ready)`.

Testing it:

- `TestStreamsOpenWithAMessage` checks the option. A first attempt read
  a finished job's stream through rweb's synthetic `Request`, which came
  back empty: a stream's body goes straight to the connection, which a
  synthetic request doesn't capture.
- End to end: curl now sees the message within the first second, and the
  WebKit run passes every check, including "tab 1 leads: live".

Commit `3d7e919`.

## The run, overall

| Item | Outcome | Commit |
|---|---|---|
| N-027, N-041 | closed: apply records links, removes orphans | `e9c6541` |
| N-028, N-033 | closed: one v2 status, new dirs listed, watcher idles | `b63ca22` |
| N-029 | closed: `cfgsync doctor` | `2a31f7e` |
| N-030 | closed: manifest lint | `1d50520` |
| N-032 | closed: `Describe` de-duplicates | `c9d8927` |
| N-036 | closed: no guessed count without a name | `018aae3` |
| N-042 | closed here; config-repo half → rosync N-104 (`301a2c9`) | `9a0f9d9` |
| N-043 | raised and closed: Safari "connecting…" | `3d7e919` |
| N-022 | WebKit checked; Firefox left in Validate | `3d7e919` |
| N-035 | updated: the decision written in, reproduced | `e9c6541`, `017a49c` |

Skipped as needing the user:

- N-004: whether a JetBrains IDE exports settings without its GUI.
- N-005, N-010, N-034, N-040: contingent.
- N-011: should the startup notice fetch?
- N-035: should apply refuse or only warn?
- N-037, N-038: a release, the maintainer's call.

## Files (this batch)

- `internal/web/live.go`, `layout.go`, `pages.go`, `syncpage.go`,
  `server.go` (`serverOptions`), `identity_test.go`, `server_test.go`
- `internal/core/doctor.go`, `mutate.go` (`nestedGitRepo`),
  `files_test.go`
- `cmd/cfgsync/status.go`
- `ai_docs/todo/next-list.md`
- rosync: `ai_docs/todo/next-list.md` (N-104)

## Next

Closed: N-036, N-042, N-043. Declined: None. Raised: N-043.
Deferred: None. Promoted: None. Moved: None.
Updated: N-022. Full list: `ai_docs/todo/next-list.md`.
