# Next list

The living list of open follow-ups for cfgsync. Sessions edit this file **in
place** — `/sess-save` moves items between sections and appends new ones — so
nothing is copied forward from one session doc to the next, and an item that
disappears shows up as a deletion in this file's git history. A session doc's
`## Next` records only that session's changes here (`Closed: … Raised: …`).

`/next-list` reads this file, re-checks each item's premise against the code,
and prints a sorted view. Re-checking premises is still the point: a list that
nobody copies is also a list nobody re-reads.

**Origin.** cfgsync was split out of a private config repository, where it
began, on 2026-11-27 (`2026-1127-2000-cfgsync-split`). The items below with an earlier
`raised` were carried over from that repository's list and keep their IDs;
their `raised` stems name session docs that stayed there. Count their age
from the split. Items that concern only that repository's data stayed in its
list, and that list allocates its own IDs from N-101 up, so the two never
collide: this one continues from N-037.

## Conventions

- **IDs are permanent** and never reused. An item keeps its ID through every
  rewording, and through moves to Closed or Non-goals.
- **`raised`** is the stem of the session doc the item first appeared in.
- **Age is computed, never stored**: the number of session docs since `raised`.
- **Value** is the payoff of doing it, not the effort:
  - `high` — something is being worked around today, or a second independent
    consumer has arrived
  - `medium` — it blocks one named thing, or it is a visible defect nobody has
    to route around yet
  - `low` — a gap nobody has bumped into, or contingent on something that does
    not exist
- **Nothing leaves Open without a line in Closed or Non-goals.** Done → top of
  Closed, with `closed <date>, <doc stem>` and one line on how. Declined →
  Non-goals, with the reason. Merged → Closed as `merged into N-xxx`.
- **Open stays in ID order.** Sorting is for the printed view, not the file.
- If an item's text stops being true, correct it in place; keep its ID and
  `raised`.

**Next ID:** N-044

## Open

- **N-004** · raised `2026-0919-2238-rosync-cli-and-web-app` · value low
  IDE settings snapshots (`cfgsync snap goland`): run the IDE's own settings
  export, keep one `settings.zip` in the repo, and let git hold the history —
  replacing hand-dated zips (the repo this came from holds about twenty).
  Depends on the JetBrains command-line launcher (Toolbox installs one under
  its `scripts/` directory); whether it can export settings
  non-interactively is unchecked.

- **N-005** · raised `2026-0919-2238-rosync-cli-and-web-app` · value low
  `mode = "render"` items (chunk markers, `# >>> cfgsync: tags=work`) for
  config formats that cannot include another file. Contingent: layering —
  a shell `layers.d/`, git `include`, whole-file choice by tag — has covered
  every case so far. Adding the key means every machine needs the new binary
  first; Health's "Every machine runs a current cfgsync" shows which do not.

- **N-010** · raised `2026-0919-2238-rosync-cli-and-web-app` · value low
  The web app's remove-item form has no confirmation step. Left as is on
  purpose: removal is recoverable (the file stays in the repo, and "keep it
  working on this machine" is ticked by default). Revisit only if it is ever
  pressed by mistake.

- **N-034** · raised `2026-1125-1448-n025-n026-state-lock-and-identity-gate` · value low
  The state lock is a no-op where there is no `flock` — Windows, Solaris, AIX
  (`internal/state/lock_other.go`) — so two cfgsync processes there can still
  overwrite each other's state. Left out on purpose: an untested `LockFileEx`
  that wrongly refuses would, with the identity gate, stop apply and sync on
  a platform cfgsync has never been run on. Wanted, if cfgsync is ever used
  on Windows: `LockFileEx` through `golang.org/x/sys/windows`, run there
  against `TestConcurrentProcessesLoseNoWrites` (whose build tag would need
  widening).

- **N-035** · raised `2026-1125-1448-n025-n026-state-lock-and-identity-gate` · value low
  A state file that opens but has lost its contents still reads as "no name
  override". The identity gate fires when state cannot be *read*; a file
  truncated to zero length (a full disk, a bad restore), or one whose torn
  tail bytdb repairs silently, opens cleanly and empty, and apply then acts
  on the hostname as before. Reproduced on 2026-12-17 for the torn tail
  (`2026-1217-1740-n029-n030-n032-doctor-manifest-lint-describe`): 300
  random bytes in place of the file opened as an empty database. One way to tell the
  two apart: state that was readable once is never legitimately empty (the
  repo path is recorded on first use), so an empty database beside existing
  links into the repo is a sign of loss rather than of a new machine.
  N-027 (closed) now records the links apply makes, but that record is
  empty too on every machine's first apply after upgrading, so it is no
  sign by itself; "no settings at all" still is.
  **Decision needed before building**: on that sign, should apply refuse
  until the name is confirmed (with `cfgsync machine <name>`, or a new way
  to say "the hostname is right", since a deliberate state reset looks the
  same), or only warn in `status` and Health and carry on?

- **N-037** · raised `2026-1127-2000-cfgsync-split` · value medium
  Tag a first release (`v0.1.0`). Until there is a tag, `go install
  …@latest` resolves to a pseudo-version, so every machine shows its build as
  `<commit> (<date>)` and Health can only order builds by commit time. A tag
  makes versions readable and gives friends something to pin. A release is
  the maintainer's call.

- **N-038** · raised `2026-1127-2000-cfgsync-split` · value low
  Prebuilt binaries (GitHub releases, e.g. GoReleaser) so a machine without
  Go can install cfgsync. Today the only install path is `go install`, which
  needs Go (1.21 or later, which fetches the 1.26 toolchain itself); for a
  friend who does not write Go that is the biggest hurdle. It would also retire hand-maintained no-Go bootstrap scripts like
  the one the original config repo kept.

- **N-040** · raised `2026-1127-2057-machine-id-name-clash` · value low
  Machines cloned from one disk image share a platform identifier — Linux's
  `/etc/machine-id` is copied with the image unless it is reset — so their
  machine IDs agree and two of them under one name are not detected
  (`core.MachineID`). Not met in practice yet: the machines in use are
  separate installs. Options if it is: a `CFGSYNC_MACHINE_ID` override, or
  mixing a random per-state value into the hash (which would bring back the
  false alarm after a state reset that the platform identifier avoids).

## Validate

- **N-022** · raised `2026-1003-0921-control-panel-web-revamp` · value low
  The control panel was checked in Chrome only. It relies on `<dialog>`, Web
  Locks + BroadcastChannel (one shared live stream across tabs; there is a
  per-tab fallback) and CSS `color-mix()`. Worth a look in Safari and Firefox
  before relying on them. By the published support tables, together they need
  Safari 16.2+ and Firefox 113+ (`color-mix()` is the newest of them).
  **Safari: checked 2026-12-17** (`2026-1217-1757-n036-n042-n022-n043-unknown-name-nested-repo-safari`) with
  Playwright's WebKit 26.5, the Safari engine, against `cfgsync serve`. All
  four features are present (`http://127.0.0.1` is a secure context, so Web
  Locks are available). Three tabs shared one stream (Settings: "1
  connected"), the second showed "live (shared)", and it took over when the
  first closed. The ⌘K palette opened as a modal `<dialog>`, filtered, and
  closed on Escape. `color-mix()` resolved in the top bar's background, and
  a sync job ran from the sync page. The check found one defect, N-043
  (fixed): the live indicator stayed "connecting…" for up to 20 s. Not
  covered: the job page's live stream, since the job finished before its
  page loaded.
  **Left: Firefox.** Firefox Developer Edition 149 is installed, but it
  could not start inside the agent's sandbox, neither for a headless
  screenshot nor under Playwright's WebDriver BiDi launcher. To do by hand:
  open the control panel in Firefox and check that the top bar's dot says
  "live" within a second; a second tab says "live (shared)"; ⌘K opens the
  palette; and the top bar is tinted (color-mix).

## Non-goals

- **N-013** · declined `2026-0919-2238-rosync-cli-and-web-app` — A Backups page
  in the web app (find `*.bak-<stamp>` files, diff, restore, delete). Health
  lists them; deciding a backup is no longer needed stays manual.
- **N-014** · declined `2026-0919-2238-rosync-cli-and-web-app` — Loading Monaco
  from a CDN. The page can write to `$HOME`; third-party script there would hold
  the same power, and SRI cannot cover Monaco's dynamically loaded workers. It
  is fetched once, hash-verified, and served locally instead.
- **N-015** · declined `2026-0919-2238-rosync-cli-and-web-app` — Resolving
  rebase conflicts in the browser. Sync stops and shows the conflicting files;
  resolution happens in an editor.
- **N-016** · declined `2026-0919-2238-rosync-cli-and-web-app` — Exposing the
  web app beyond loopback. It binds `127.0.0.1` only, by design.
- **N-017** · declined `2026-0919-2238-rosync-cli-and-web-app` — Switching to
  chezmoi. It copies and renders rather than symlinking, which would give up
  live editing of the repo file, and imposes its own `dot_` naming. Ideas were
  borrowed (adopt, diff); the tool was not.

## Closed

- **N-011** · raised `2026-0919-2238-rosync-cli-and-web-app` · closed
  2026-12-17, `2026-1217-1926-n011-behind-startup-notice` — `cfgsync behind` prints one line when the repo trails its
  upstream (`` cfgsync: 3 commits behind origin/main — `cfgsync sync` to
  pull them ``), nothing otherwise, and exits 0 either way, for a startup file.
  Decided: it fetches, in the background, by default; `--offline` turns
  that off, as for status and doctor. A terminal-only machine that forgets
  to pull seldom fetches either, so a local-only count would stay silent
  exactly where the notice is wanted. The count is one `git status` with
  optional locks off, so a shell never takes `index.lock` from a sync. When
  the remote has gone unchecked for `--fetch-every` (1h), it re-runs itself
  as a hidden `cfgsync _fetch` in its own session, which keeps
  `FetchTimeout`'s process-group kill. `.git/cfgsync-fetch-started` makes a
  failed attempt count against the interval too. `LocateRepo` opens state
  only as the last resort and writes nothing. Checked: `TestTracking`,
  `TestTrackingLeavesTheIndexAlone` (fails without the guard),
  `TestGitPathsQuickMatchesGit`, `TestFetchTimes`, `TestFetchDue`,
  `TestLocateRepo`, `TestBehind`, `TestBehindNotice`. By hand, against a
  remote that accepts and never answers: `behind` returns in 0.10 s; its
  `_fetch` is reparented, a session leader with no tty, and gone by 9 s; a
  second run within the hour starts none.

- **N-043** · raised `2026-1217-1757-n036-n042-n022-n043-unknown-name-nested-repo-safari` · closed
  2026-12-17, `2026-1217-1757-n036-n042-n022-n043-unknown-name-nested-repo-safari` — Safari showed the live indicator as
  "connecting…" for up to 20 s after each page load. Found checking N-022:
  WebKit fires an EventSource's open event only on the first body bytes,
  and rweb's hub sent none until an event or its 20 s heartbeat (measured:
  headers at 0 s, `:keepalive` at 19.4 s). cfgsync now sets rweb's
  `SSECfg.SendConnectedEvent`, so every stream opens with one
  `event: message` / `data: Connected`, which both readers in `ui.js` skip
  as non-JSON. Checked: curl sees the message within the first second, and
  the WebKit run passes "tab 1 leads: live" (it failed before). Also
  `TestStreamsOpenWithAMessage` on `serverOptions`.

- **N-042** · raised `2026-1216-2001-claude-mods-skill-bar-sync` · closed
  2026-12-17, `2026-1217-1757-n036-n042-n022-n043-unknown-name-nested-repo-safari` — cfgsync's part done; the config repo's part moved to
  rosync's list as N-104 (rosync `301a2c9`). `PlanAdopt` refuses a
  directory holding a git repository (a `.git` directory, or the `.git`
  file of a submodule or worktree, the directory itself included). The
  error names the nested path and says why: `git add --all` would record a
  bare gitlink, and the other clones would get an empty directory. Refused
  rather than warned, because nothing else notices. Checked:
  `TestPlanAdoptRefusesANestedRepo` (a clone, a `.git` file, the directory
  itself, and a plain directory that still adopts), and `cfgsync adopt
  --dry-run` on a scratch directory holding `git init`ed `vendor/lib`.

- **N-036** · raised `2026-1125-1448-n025-n026-state-lock-and-identity-gate` · closed
  2026-12-17, `2026-1217-1757-n036-n042-n022-n043-unknown-name-nested-repo-safari` — under an unknown machine name no guessed pending count is
  shown. The dashboard headline reads "no plan: machine name unknown"
  (linked to Health) instead of "N need attention" → `#plan`. The top bar's
  pill and the Dashboard nav badge show "?" and the pill links to Health
  (`pulse.NameUnknown`; the pulse JSON sends "?"). Two more spots repeated
  the same guess: Health's "Every link is in place" (now info, "not known")
  and the sync page's apply step. `cfgsync status` no longer suggests
  `cfgsync apply` then either. Checked: `TestPendingIsUnknownWithoutAName`,
  `TestDashboardWithoutAName` (state file chmod 000; `/` and `/sync`),
  `status` with an unreadable state file, and a headless Chrome screenshot
  of the dashboard in that state.

- **N-032** · raised `2026-1125-1436-reliability-review` · closed
  2026-12-17, `2026-1217-1740-n029-n030-n032-doctor-manifest-lint-describe` — `core.Describe` shows each field value once.
  It reads `FieldsMapOfSliceOfAny`, one value per wrap level, rather than
  splitting `FieldsMap`'s " - "-joined string, which would break a value
  containing " - ". Distinct values stay, outermost first. Checked:
  `TestDescribeDeduplicatesFields`, and an unreadable state file (chmod
  000). The old build's warning had `path=<db> - <db> - <db>`, the new one
  `path=<db>` once; the root error from the OS still names the path itself.

- **N-030** · raised `2026-1125-1436-reliability-review` · closed
  2026-12-17, `2026-1217-1740-n029-n030-n032-doctor-manifest-lint-describe` — manifest lint, all three parts. (a) `manifest.Parse`
  refuses a `dst` that is not `~`, `~/…` or absolute (`~user/…` and
  `$HOME/…` too, since the linker expands neither), so the web form and the
  raw editor refuse it as well. (b) `Manifest.Lint` finds a tag no machine
  carries, and an `only`/`except` name that nothing goes by (no entry, no
  heartbeat, not this machine). Health and `cfgsync doctor` warn about
  them in a new *Manifest* area. Premise corrected: an unregistered machine
  *does* match `only`/`except` by its name, so only a name nothing goes by
  is reported. (c) The tie error names every tied item ("items "a", "b"
  and "c" claim …"). Checked: `TestParseRequiresAnAnchoredDst`,
  `TestSelectTieIsAnError` (two- and three-way), `TestLint`,
  `TestManifestChecks`, and the binary on a scratch repo (a relative dst
  stops `status` with the message; typos show as two warnings).

- **N-029** · raised `2026-1125-1436-reliability-review` · closed
  2026-12-17, `2026-1217-1740-n029-n030-n032-doctor-manifest-lint-describe` — `cfgsync doctor [-q] [--offline]` prints the Health page's
  checks. They are grouped by `core.CheckAreas` (now shared with the web
  page), worst first, each with its fix. `-q` shows only warnings and
  failures, and the exit status is 1 when a check fails. `core.DoctorCLI`
  leaves out "this running server is the cfgsync on PATH", which means
  something only inside `cfgsync serve`. Three fix texts that named only a
  web page now name the command as well. Checked: `TestRenderChecks`, and
  the built binary on a scratch repo (exit 1 on its failing email check;
  `-q` output).

- **N-033** · raised `2026-1125-1436-reliability-review` · closed
  2026-12-17, `2026-1217-1730-n027-n041-n028-n033-orphan-links-status-v2` — both wins taken. `gitx.Repo.Status` is one `git status
  --porcelain=v2 --branch --untracked-files=all` instead of rev-parse,
  status and rev-list. Its entries are rewritten as the v1 lines
  `Info.Dirty` always held, and an unborn branch needs no fallback any
  more. The web app's watcher idles while the SSE hub has no clients,
  auto-fetch included. On waking it refreshes the pulse and does not send
  "changed", so a page that just loaded is not reloaded. Checked:
  `TestV1Line`, `TestStatusAheadBehind` and the existing unborn-branch,
  unmerged and detached tests. `cfgsync serve` with a git wrapper that
  logs each call ran no `git status` in 10 s with no client, 3 in 10 s
  with one `/events` stream, and none once it closed.

- **N-028** · raised `2026-1125-1436-reliability-review` · closed
  2026-12-17, `2026-1217-1730-n027-n041-n028-n033-orphan-links-status-v2` — sync's confirm list and count name every file in a new
  directory. `--untracked-files=all` is part of N-033's single status
  call. Checked: `TestStatusListsFilesInANewDirectory`
  (`newtool/a.toml` and `newtool/sub/b.toml` rather than `newtool/`).

- **N-041** · raised `2026-1128-1100-readme-init-and-use` · closed
  2026-12-17, `2026-1217-1730-n027-n041-n028-n033-orphan-links-status-v2` — removing an item now takes its link down on every machine.
  Premise corrected on the way: the web app's Remove already pruned *this*
  machine's link when unticked, so its help text was true; the wrong text
  was `DeleteItem`'s doc comment, and the README's *Stop managing a file*
  described the old behaviour. The fix is N-027's (apply removes recorded
  links no item names). The comment, the Remove form ("Other machines remove
  their link at their next apply or sync") and the README were rewritten to
  match. Checked as N-027.

- **N-027** · raised `2026-1125-1436-reliability-review` · closed
  2026-12-17, `2026-1217-1730-n027-n041-n028-n033-orphan-links-status-v2` — apply records its links and removes orphans. State has a
  `links` table (dst → src). Apply removes a recorded link that no item
  names and that `linker.Owns` still finds to be cfgsync's (resolves to
  the recorded src, or dangles with exactly the target apply writes, and
  is not inside the repo). It does this before linking items, then updates
  the record from the filesystem; a run that changes nothing writes
  nothing. The first apply after upgrading records the links already in
  place. Adopt records its link. `status`, Health, the top bar and the sync
  page count orphans as pending; `status` lists them as `x`. Checked:
  `orphans_test.go` (deleted elsewhere; a link made by hand into the repo
  is untouched; a repointed link is kept and its record forgotten; a
  `git rm`ed file's dangling link goes; first apply records; adopt
  records), `TestOwns`, `TestLinksRoundTrip`, and the built binary in a
  scratch home (item deleted by hand: `status` lists it, the dry run plans
  it, apply removes it once, and the hand-made link stays).

- **N-021** · raised `2026-1003-0921-control-panel-web-revamp` · closed
  2026-11-28, `2026-1128-1204-n021-rweb-v030-sse-cors` — SSE streams carry no wildcard CORS header.
  Released as rweb v0.3.0 (tag `43a4ae0`, on `acebcbd`); its N-054 (`8c0fced`)
  made CORS on a stream opt-in through `SSECfg.AllowedOrigins`. go.mod moved
  from v0.1.32 to v0.3.0. Checked: build, vet and every test pass (`internal/web`
  also under `-race`); `cfgsync serve` on a scratch repo answers `/events` with
  no `Access-Control-Allow-Origin` at all. `sameOriginSSE` stays as a guard
  (now a no-op), and `TestSSEStreamsAreSameOrigin` refuses `*` or a foreign
  origin and accepts none or the page's own. Dropped: a way to delete a
  response header (wanted only for the wildcard), and the stale "Live tabs"
  count, which is not rweb's. Measured with headless Chrome 158 on v0.1.32 and
  on rweb master, rweb unregisters a hub client within about 1 ms of the
  socket closing (`es.close()`, a closed tab, or a navigation that closes
  the stream on `pagehide` as `ui.js` does). Only a page that navigated away
  *without* closing its EventSource kept it open, about 1.7 s, and that is
  Chrome holding it.

- **N-039** · raised `2026-1127-2057-machine-id-name-clash` · closed
  2026-11-27, `2026-1127-2057-machine-id-name-clash` — two machines under one name are detected.
  Raised and done in one session, after two MacBook Airs turned out to share
  the hostname `MacBook-Air`. Heartbeats carry a machine ID (`core.MachineID`:
  a hash of the macOS hardware UUID or Linux `/etc/machine-id`, else random
  in state). `core.NameClash` compares; sync then leaves the other machine's
  heartbeat alone (step failed, sync carries on); `status` notes it; Health
  warns ("No other machine goes by this name"); `RegisterMachine`,
  `ClaimMachine`, `SetMachineName` and a rename of this machine's entry
  refuse a name in use (`ErrNameTaken`). Renaming this machine removes its
  own heartbeat under the old name, and Health reports such files left on
  other clones instead of calling them unlisted machines. Tested in
  `machineid_test.go` and end to end with the built binary.

- **N-031** · raised `2026-1125-1436-reliability-review` · closed
  2026-11-27, `2026-1127-2000-cfgsync-split` — the unknown-key error now names both causes: "a typo,
  or a key from a newer cfgsync than this one", with `update=<install
  command>` beside the offending keys (`version.InstallCmd`). Checked in
  `TestLoadRejectsUnknownKeys`.

Closures from before the split are recorded in the original repository's
list and session docs.
