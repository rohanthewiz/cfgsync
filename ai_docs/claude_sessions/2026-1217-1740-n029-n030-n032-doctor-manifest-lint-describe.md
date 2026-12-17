# Session: `cfgsync doctor` (N-029), manifest lint (N-030), de-duplicated error fields (N-032)

**Session ID:** `26d9cf5b-2379-45cc-9e3c-20613f7214e1`
**Date:** 2026-12-17
**Branch:** main
**Continues:** `2026-1217-1730-n027-n041-n028-n033-orphan-links-status-v2`

## Ask

The same `/work-next-list` run, second wrap. The triage is in the first
doc of the run (`2026-1217-1730-…`).

## N-029: `cfgsync doctor`

`cmd/cfgsync/doctor.go`: `cfgsync doctor [-q] [--offline]`.

- **Output.** It prints `core.DoctorCLI`'s checks grouped by area, worst
  first, with detail and fix, then a tally ("4 ok, 2 info, 2 warn, 1
  fail").
- **Shared grouping.** The area list and its headings moved from the
  Health page into `core.CheckAreas`, so both front ends group alike.
- **Minor decisions:**
  - It fetches first unless `--offline`, like `status`. The remote checks
    are only as fresh as the last fetch, and the two commands should take
    the same flag.
  - The exit status is 1 when a check *fails*. Warnings and info leave it
    at 0, so a script can gate on real trouble.
  - `-q` lists only warnings and failures; the tally still counts all.
- **`DoctorCLI` vs `Doctor`: one check differs.** "This running server is
  the cfgsync on PATH" compares the binary running the checks with PATH's.
  That means something only inside `cfgsync serve`; from the CLI the
  running binary is the command just typed. `binaryChecks` takes a
  `serving` flag.
- **Fix texts that named only a web page** now give the command too, since
  the same strings reach a terminal:
  - Machines page → `cfgsync machine --tags …` / `--claim <entry>`;
  - dashboard → `cfgsync apply`;
  - Git page → `git rebase --abort`.

Checked:

- `TestRenderChecks`: grouping, order, fix only when not OK, and `-q`.
- The built binary on the scratch repo from the first wrap: a full
  listing, exit 1 on its failing email check, and `-q`.

Commit `2a31f7e`.

## N-030: manifest lint

**(a) Relative dst.** `manifest.Parse` now refuses a `dst` that is not
`~`, `~/…` or absolute. `~user/…` and `$HOME/…` are refused too:
`linker.ExpandDst` expands neither, so both were relative paths in
effect. `Doc.Save` runs `Parse`, so the web form and the raw editor refuse
them the same way. Before this, the user's own manifest (rosync) was
checked: every `dst` there is `~/…` or absolute, so nothing breaks on
upgrade.

**(b) Selectors that match nothing.** `Manifest.Lint(known)` reports:

- a tag no `[machines]` entry carries (the item applies nowhere);
- an `only`/`except` name that nothing goes by.

The premise needed one correction. N-030 said a name without a
`[machines]` entry "silently never matches", but `Select` matches
`only`/`except` by name alone. An unregistered machine running under
that name gets the item. So a name counts as known by:

- its entry;
- a heartbeat file;
- being this machine.

`manifestChecks` turns the findings into two warnings in a new
*Manifest* area (added to `CheckAreas`), on Health and in `cfgsync
doctor`. They are warnings, not failures, because the manifest still
loads and applies; a selector that matches nothing is how a typo fails
quietly. The first wording read badly ("no machine carries
shell/aliases: tags …") and was changed to "shell/aliases needs tag
"wrok"; no machine carries it, so the item applies nowhere".

**(c) Ties.** `Select` collects every item at the top specificity, so a
three-way tie names all three ("items "a", "b" and "c" claim ~/x …"). A
less specific item on the same dst is not named.

Checked:

- `TestParseRequiresAnAnchoredDst`;
- `TestSelectTieIsAnError`, two-way and three-way;
- `TestLint`;
- `TestManifestChecks`, including this machine's own unregistered name;
- the binary: a relative dst stops `status` with the new message, and a
  tag typo and an `only` typo show as two warnings in `doctor -q`.

Commit `1d50520`.

## N-032: each error field once

serr's `FieldsMap` joins a key's values from every wrap level with
" - ". `core.Describe` now reads `FieldsMapOfSliceOfAny`, one value per
level, and keeps each distinct value once, outermost first (the order
`FieldsMap` uses, checked with a probe test). Splitting the joined
string was rejected: it would break a value that itself contains " - ",
which the test covers.

Reproduced with a state file made unreadable (`chmod 000`) under a
scratch `$HOME`:

- The old build's warning ended `path=<db> - <db> - <db>`.
- The new one ends `path=<db>`. The OS error text before it still names
  the path once.

Before that, a state file of random bytes did *not* fail at all. bytdb
took it as a torn tail and opened it, empty. That is N-035's case, seen
for real this time (it was "by reading; not reproduced").

Commit `c9d8927`.

## Noticed, not raised

- **N-035 is now reproduced.** 300 random bytes at
  `~/.config/cfgsync/cfgsync.bytdb` opened cleanly as an empty database,
  and the file grew to 1.6 KB. N-035's text is updated to say so; the
  item stays Open on its decision.
- `cfgsync doctor`'s "Installation" check shows `~/go/bin/cfgsync` as an
  absolute path when `$HOME` is overridden. That is expected; it's
  `ShortDst` against the scratch home.

## Files

- `cmd/cfgsync/doctor.go`, `doctor_test.go`, `main.go`
- `internal/core/doctor.go` (`CheckAreas`, `DoctorCLI`, `manifestChecks`,
  fix wording), `doctor_test.go`, `ops.go` (`Describe`),
  `describe_test.go`
- `internal/manifest/manifest.go`, `manifest_test.go`
- `internal/web/health.go`
- `README.md`: `doctor` in the command list and task table; the Health
  row mentions selector typos
- `ai_docs/todo/next-list.md`

## Next

Closed: N-029, N-030, N-032. Declined: None. Raised: None.
Deferred: None. Promoted: None. Moved: None.
Updated: N-035. Full list: `ai_docs/todo/next-list.md`.
