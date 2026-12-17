# Session: Claude Code plugins and mods across machines; the skill-bar mod synced

**Session ID:** `2178c27a-56c6-4a21-a148-da8f1b715a1a`
**Date:** 2026-12-16
**Branch:** main
**Continues:** `2026-1128-1204-n021-rweb-v030-sse-cors`

## Ask

1. `/next-list seed`. Refused, because `ai_docs/todo/next-list.md` already
   exists: five commits, Next ID N-042. The skill seeds only when there is
   no list, and replacing this one would lose its IDs and closures. Running
   `/next-list` without `seed` reviews the existing file instead.
2. "Add a todo to the Next-list for including claude plugins dir in the
   sync — if that makes sense."
3. "But I have a skill-bar mod on this machine that I don't have on others."
4. "Don't we want to sync the whole mods directory?" Answered with tests,
   then: "Don't sync the whole mods folder then. Just do the skill-bar for
   now", using a shell export rather than `settings.json`.

## Should `~/.claude/plugins` be synced? No

cfgsync itself knows nothing about Claude. The only mentions are a
placeholder tag in a form and a test path. The user's config repo (rosync,
`~/projs/go/rosync`) already carries `~/.claude/CLAUDE.md`, `commands` and
`skills` under `claude/`, tagged `claude`. Adopting `~/.claude/plugins`
beside them would not work:

- **It is 36 MB, mostly a git clone.** `marketplaces/claude-plugins-official`
  has its own `.git`. Sync stages with `git add --all`, and git records a
  nested repo as a bare gitlink (mode 160000) with only a warning. This was
  reproduced in a scratch repo. Other clones would get an empty directory.
- **Its JSON is tied to the machine.** `installed_plugins.json` and
  `known_marketplaces.json` hold absolute `/Users/<name>/` paths.
  `known_marketplaces.json` also gets a new `lastUpdated` whenever Claude
  Code refreshes it, so syncing it would mean a commit and a cross-machine
  conflict every time.
- **The rest is caches and Claude Code's own state:**
  `plugin-directory-cache-v2.json` (4.7 MB), `synced/`, `store/` and
  `data/`.

The choice of marketplace plugins is already declarative: `enabledPlugins`
in `~/.claude/settings.json` (here `gopls-lsp` and `rust-analyzer-lsp`),
plus `extraKnownMarketplaces` for a non-official marketplace. That file is
not managed, and syncing it raises three open questions:

- Does a machine install an enabled plugin it lacks?
- Does Claude Code write `settings.json` through a symlink, or replace the
  symlink with a regular file?
- Its `env` and `permissions` may be secret or differ per machine.

The cfgsync-side gap found on the way: `PlanAdopt`
(`internal/core/mutate.go`) neither refuses nor warns about a directory
that contains a git repository. All of this went into **N-042**.

## The skill-bar mod

The mod the user wanted elsewhere is not under `plugins/`. It is a local
plugin folder, `~/.claude/mods/skill-bar`: one-click buttons for
`/commit`, `/sess-save`, `/next-list` and others, version 0.7.0. It is
loaded by `env.CLAUDE_CODE_PLUGIN_DIRS = ~/.claude/mods/skill-bar` in
`~/.claude/settings.json`. It is a good fit for adopting:

- Six hand-written files: `.claude-plugin/plugin.json`,
  `hooks/hooks.json`, `hooks/register.tsx`, `tests/skill-bar.test.ts`,
  `tsconfig.json` and `types/index.d.ts`. There is no `.git` and no
  absolute path.
- Its 1 MB of generated type declarations under `.claude-plugin/types/`,
  rewritten by Claude Code that day, are ignored by that folder's own
  `.gitignore` (`*`).
- The skills its buttons run are already synced through `claude/skills`.

### How Claude Code reads `CLAUDE_CODE_PLUGIN_DIRS`, tested

The Claude Code binary's strings didn't settle it. Plugin docs aren't on
disk, and the variable's parsing isn't readable in the bundle. So it was
tested: `claude plugin list --json` with `CLAUDE_CONFIG_DIR` pointed at an
empty scratch folder, so `settings.json` could not interfere, and the
variable set each way. This was on Claude Code 2.1.351.

| Value | Result |
|---|---|
| the mod's real path | `skill-bar@inline`, enabled |
| a symlink to the mod | loads |
| a path through a symlinked parent | loads |
| the parent `~/.claude/mods` | loads skill-bar |
| a scratch parent holding two mods | loads both |
| the same parent through a symlink | loads both |
| `~/.claude/mods/skill-bar` with a literal `~` | loads (Claude Code expands it) |
| two folders joined with `:` | both load |
| two folders joined with `,` | one `inline[0]` entry, enabled false, "Path not found" for the joined string |

An error string in the binary, "The path to the folder goes through a link
… Use its real path", looked like it might refuse a symlinked mod. It
doesn't, as far as `plugin list` shows. The string belongs to the
sandbox, worktree and Remote Control paths.

### The whole `mods` folder, or one mod per item

Since a parent folder loads every mod in it, adopting all of
`~/.claude/mods` and exporting the parent would sync and load any future
mod with no further edit. The costs:

- Every mod would go to every `claude` machine, with no per-mod choice.
- A future mod with build output, such as `node_modules`, would be swept
  into the repo. Sync's confirm list shows a new folder as one line,
  without its contents (N-028).

The user chose one item per mod.

The shell export has one limit, recorded in the layer's comment and in
N-042. Only Claude Code started from a shell that sourced it sees the
variable. A session started from the desktop app, or a background Claude
process that was already running, may not.

## What changed in rosync (commit `37499d0`, pushed; heartbeat `7e38762`)

- **Adopted the mod.** `cfgsync adopt ~/.claude/mods/skill-bar --tags
  claude` (dry run first) moved it to `claude/mods/skill-bar` and left a
  symlink in its place. Adopt appended the `[[item]]` at the end of
  `cfgsync.toml`, after the shell layers. It was moved by hand into the
  `# claude` section, with a comment saying mods are one item each, and
  why.
- **Added `shell/layers/claude`** (new item, tag `claude`, linked to
  `~/.config/rocfg/shell/layers.d/claude`). It exports
  `CLAUDE_CODE_PLUGIN_DIRS="$HOME/.claude/mods/skill-bar"`. Its comments
  cover:
  - the colon-separated list;
  - why mods are listed one by one;
  - keeping the list in step with the items' tags, since a missing folder
    shows up as a plugin that failed to load;
  - the not-started-from-a-shell limit;
  - `$HOME` rather than a quoted `~`.
- **`cfgsync apply`** made the new layer link: 12 ok, 1 changed, 1
  skipped.
- **`cfgsync sync -y`** committed, found the branch up to date, applied
  (13 ok), wrote the heartbeat and pushed `040e8ac..7e38762`.

**Checked:**

- A fresh `zsh -i` sets the variable, and `bash` sourcing the layer does
  too.
- With `CLAUDE_CONFIG_DIR` empty and only the shell export set, `claude
  plugin list --json` lists `skill-bar@inline` from
  `~/.claude/mods/skill-bar`, which is now a symlink into rosync.

**Not yet seen:**

- The bar in a new interactive session.
- The mod on another machine after its next `cfgsync sync`. Open a new
  terminal there before starting `claude`.

**Left alone:** this machine's `settings.json` keeps its own
`CLAUDE_CODE_PLUGIN_DIRS` line. It names the same folder as the export, so
it does no harm. It also keeps the mod loading here when Claude Code isn't
started from a shell. Removing it was proposed only for the whole-folder
plan, where it would have hidden new mods.

## What changed in cfgsync

Only `ai_docs/todo/next-list.md`. N-042 was raised, then rewritten twice
as the session went on:

1. "plugins dir: don't, sync `enabledPlugins` instead", value low;
2. plus the skill-bar mod, value medium;
3. its final form, value low: skill-bar done, with two loose ends left.

The loose ends are cfgsync's nested-repo check in `PlanAdopt`, and, for
the config repo's list, marketplace plugins through `settings.json` and
mods outside a shell.

## Noticed, not raised

- `adopt` appends its `[[item]]` at the end of the manifest, wherever
  related items sit. It is cosmetic; a hand move fixed it here.
- `.claude-plugin/types/.gitignore` contains `*`, which also ignores the
  `.gitignore` itself. A fresh clone therefore has no
  `.claude-plugin/types/` at all until Claude Code writes it. The mod's
  `tsconfig.json` extends a file in there. This affects type-checking and
  `claude plugin test` on another machine, and very likely not loading.
  It would show up on the first machine to pull the mod.

## Files

- `ai_docs/todo/next-list.md`: N-042 added; Next ID N-043.
- `ai_docs/claude_sessions/2026-1216-2001-claude-mods-skill-bar-sync.md`:
  this doc.
- rosync (separate repo, already pushed): `cfgsync.toml`,
  `claude/mods/skill-bar/**`, `shell/layers/claude`.

## Next

Closed: None. Declined: None. Raised: N-042.
Deferred: None. Promoted: None. Moved: None.
Updated: None. Full list: `ai_docs/todo/next-list.md`.
