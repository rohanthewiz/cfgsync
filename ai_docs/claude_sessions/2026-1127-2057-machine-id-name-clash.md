# Session: machine IDs — two machines under one name are detected (N-039)

**Session ID:** `f849c073-f3fa-4988-b2a5-3d1f2f70d2ba`
**Date:** 2026-11-27
**Branch:** main
**Continues:** `2026-1127-2000-cfgsync-split`

## Ask

The owner has two MacBook Airs (an M3 and an M4), and both report the
short hostname `MacBook-Air`. In the config repo the M3 was given a name of
its own (`air-m3`, entry renamed with `cfgsync machine air-m3 --claim
MacBook-Air`) and an `air-m4` entry was added. Then: build a guard in
cfgsync so this is caught rather than discovered.

What goes wrong without one: two machines under one name share a manifest
entry nobody chose to share, and both write `machines/<name>.json`, so each
sync overwrites the other's heartbeat or conflicts on it. Worse, the second
machine to be set up runs `cfgsync machine --tags …` believing it registers
itself, and retags the first machine's entry. Nothing about a name can
reveal the collision.

## What was built

**Machine ID** (`internal/core/machineid.go`, with `machineid_darwin.go`,
`_linux.go`, `_other.go`). `Env.MachineID()` is 16 hex characters:

- the platform identifier hashed with a cfgsync-specific prefix — macOS's
  `IOPlatformUUID` (from `ioreg`, ~10 ms, read once per process via
  `sync.OnceValue`), Linux's `/etc/machine-id` (or D-Bus's copy). Hashed so
  the repo never holds the identifier; stable across a reset of cfgsync's
  state, so a machine that lost its state is not mistaken for a stranger;
- else a random ID kept in state (`state.KeyMachineID`);
- else none. Every check treats "no ID" as "cannot tell" and stays silent —
  the checks refuse things, and a false refusal is worse than silence.

**Heartbeat** gains `machine_id` (omitempty; format unchanged, readers
ignore unknown fields; files from older builds have none and never count as
a clash). `readHeartbeat`, `NameClash(e, name)`, `ErrNameTaken`,
`NameTakenError(name, other)` — the message names the other machine's
hostname and last sync, says how to pick a name, and covers the one
innocent cause (this machine before its state was reset, on a platform
without an identifier: delete the file and sync).

**Guards:**

- `writeHeartbeat` refuses to overwrite another machine's file; sync's
  heartbeat step is marked failed with the reason and the sync carries on.
- `RegisterMachine` (new; `machine --tags` and the web's register) and
  `ClaimMachine` (new; `--claim` and the web's claim) hold the logic both
  front ends had duplicated, plus the clash checks. Claiming an entry some
  other machine reports under is refused: it is not a placeholder.
- `SetMachineName` refuses a name in use (clearing is checked against the
  hostname it falls back to); `RenameMachine` checks before touching the
  manifest when the entry is this machine's.

**Rename cleanup.** When this machine's entry is renamed (or it claims its
own old name, as the M3 did), its heartbeat under the old name is removed if
it carries this machine's ID; the next sync commits that. That was a manual
`git rm` earlier in the day.

**Reporting.** `cfgsync status` prints a note on a clash. Health: "No other
machine goes by this name" (warn on a clash; OK with the ID otherwise), and
in the fleet area "Every heartbeat is under a machine's current name"
(info): files left under an earlier name — same ID as a newer file, or this
machine's own ID under another name — are reported as that, not as
"reporting without a manifest entry" or stale (`earlierNames`).

**Also fixed:**

- Doctor dereferenced `IdentityErr` whenever state was missing, which
  `core.Open` guarantees but an Env built by hand (Init's probe, tests)
  does not. It now says "cause not recorded".
- `TestPostsNeedOrigin` was flaky (1 in 12 on the previous commit): a POST
  leaves a top-bar refresh running in a goroutine, which opens state under
  the test's temporary `$HOME` while `t.TempDir` removes it ("directory not
  empty"). The refreshes now run through a `sync.WaitGroup`
  (`server.background`, `WaitGroup.Go`), and the test helper waits for it
  before cleanup. 0 in 15 after.

**Docs.** README: two machines must not share a name; a *Machine IDs*
paragraph under Heartbeats; Health's table row. N-038's Go requirement
corrected (1.21+ fetches the toolchain).

## Verification

- `go vet ./...`, `go test ./...` (twice, `-count=1`) pass; builds for
  linux, windows and freebsd.
- New `internal/core/machineid_test.go` (tests stand in for other machines
  by swapping `platformID`): ID derivation is stable, distinct, does not
  reveal the identifier; the random fallback is kept across opens;
  `NameClash` ignores no file, no ID, its own ID, and no local ID; a sync
  with another machine's same-named heartbeat pulled in finishes and leaves
  that file byte-identical; register, claim and naming refuse with
  `ErrNameTaken` and leave the manifest and name untouched; renaming removes
  only this machine's own old heartbeat; the fleet reports earlier names and
  not as unlisted; Doctor warns on a clash.
- End to end with the built binary in a scratch pair of homes and a bare
  remote, with another machine's heartbeat planted under the hostname: sync
  printed "heartbeat: not recorded: … already reports from another machine"
  and still synced; `status` printed the note; `machine --tags` was refused;
  `machine air-a --tags …` registered a new entry and the next sync wrote
  `machines/air-a.json`. (Both sandbox homes run on one Mac and so share its
  hardware ID; the other machine was simulated by its heartbeat.)

## Next

Closed: N-039. Declined: None. Raised: N-039, N-040.
Deferred: None. Promoted: None. Moved: None.
Updated: N-038. Full list: `ai_docs/todo/next-list.md`.
