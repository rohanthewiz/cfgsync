# cfgsync

Keep your config files — shell, git, editors, tools — in one git repository
and in step across every machine you use.

Config lives in the repo and is **symlinked** into place, so editing a file
on any machine edits the repo directly; there is no copy to forget to push
back. A manifest, `cfgsync.toml`, says which machines get which files, so
the work laptop can take the work git identity and the home machine the
personal one from the same repo.

```
cfgsync status          who am I, is the repo current, is every link in place
cfgsync apply           create/repair links; remove links no longer wanted here
cfgsync adopt <path>    move a live file into the repo, link it back, record it
cfgsync sync            commit local edits -> pull --rebase -> apply -> heartbeat -> push
cfgsync serve           the control panel: all of the above, live, in the browser
```

Two repositories are involved, and only one of them is yours:

- **cfgsync** (this one) — the tool. Public; install it with `go install`.
- **your config repo** — your files plus `cfgsync.toml`. Keep it **private**:
  config tends to hold hostnames, email addresses and paths, and now and
  then something worse (cfgsync checks for that; see *Secrets check*).

## Install

Needs git, and Go 1.21 or later: cfgsync requires Go 1.26, and the `go`
command downloads that toolchain by itself when yours is older (unless
`GOTOOLCHAIN=local` is set).

```sh
go install github.com/rohanthewiz/cfgsync/cmd/cfgsync@latest
```

That puts `cfgsync` in `$(go env GOPATH)/bin` (usually `~/go/bin`); make
sure that is on your `PATH`. Run the same command again to update.
`cfgsync version` says what you have.

## Getting started

### First machine: create a config repo

```sh
mkdir ~/dotfiles && cd ~/dotfiles
cfgsync init --tags personal,mac          # git init + cfgsync.toml with this machine registered
cfgsync adopt ~/.zshrc                    # move it into the repo, link it back, record the item
cfgsync adopt ~/.gitconfig
cfgsync adopt ~/.config/starship.toml
git remote add origin git@github.com:you/dotfiles.git   # a private repository
git push -u origin HEAD                   # once, to set the upstream
cfgsync sync                              # from now on: commit, pull, apply, push
```

`adopt` takes `--as <repo/path>` to choose where the file goes in the repo,
`--tags`/`--only` to restrict it, and `--dry-run`. The web app (`cfgsync
serve`) also suggests files worth adopting.

Tags are free-form labels — `work`, `personal`, `mac`, `linux`, `laptop`,
whatever divides your machines.

### Every other machine

```sh
git clone git@github.com:you/dotfiles.git ~/dotfiles
cd ~/dotfiles
cfgsync machine --tags work,mac           # register this machine (its hostname) with its tags
cfgsync apply --dry-run                   # see what it would do
cfgsync apply                             # create the links
cfgsync sync -m "add work laptop"         # publish the manifest change
```

A real file found where a link belongs is moved aside to
`<name>.bak-<timestamp>`, never overwritten — check those backups for
anything the repo's version lacks.

An unregistered machine has no tags and gets only the untagged items.
`cfgsync status` shows the name and tags it sees at any point. If the
hostname is unhelpful (a corporate one that gets reassigned, two laptops
both called `MacBook-Pro`), give the machine a name in the same step:
`cfgsync machine laptop --tags work,mac`. The name is stored on the machine,
not in the repo.

Two machines must not share a name: they would share one manifest entry
and one heartbeat file. cfgsync notices when the name a machine goes by is
already another machine's (see *Heartbeats*) and refuses to register,
claim or rename under it; the second machine is told to pick a name of its
own.

If the manifest already has a stand-in entry for this machine, written from
another machine before its real name was known, take it over rather than
adding a second one; it keeps its tags and every `only`/`except` that refers
to it:

```sh
cfgsync machine --claim workbox
```

## The manifest

```toml
[machines.home-mbp]
tags = ["personal", "mac"]

[machines.work-laptop]
tags = ["work", "mac"]

# Untagged: every machine.
[[item]]
src = "git/.gitconfig"         # path inside the repo (file or directory)
dst = "~/.gitconfig"           # where it is linked; ~ is $HOME

# Same dst, chosen by tag: each machine gets one identity.
[[item]]
src = "git/identity-personal"
dst = "~/.config/git/identity"
tags = ["personal"]

[[item]]
src = "git/identity-work"
dst = "~/.config/git/identity"
tags = ["work"]

# A whole directory.
[[item]]
src = "nvim"
dst = "~/.config/nvim"
except = ["work-laptop"]
```

- `tags` — the machine must carry **all** of them. Omitted: every machine.
- `only` / `except` — by machine name.
- When two items that apply to a machine share a `dst`, the more specific
  wins: `only` beats `tags` beats neither. A tie is an error rather than
  being settled by file order.
- Unknown keys are an error, not ignored: a misspelt `tag = [...]` would
  otherwise make a restricted item apply everywhere.

Edit it by hand, from the web app's forms, or with `adopt` and `machine`;
the tools preserve your comments and layout.

### Varying a config per machine

Prefer the lightest tool that works:

1. **Layers.** Have the base file source every file in a directory, and
   link per-machine extras into that directory by tag. For zsh:

   ```sh
   # in the shared .zshrc
   for f in ~/.config/shell/layers.d/*(N); do source "$f"; done
   ```

   ```toml
   [[item]]
   src = "shell/layers/work"
   dst = "~/.config/shell/layers.d/work"
   tags = ["work"]
   ```

   Git has the same thing built in: `[include] path = ~/.config/git/identity`
   in the shared `.gitconfig`, with the identity chosen by tag as above.
2. **Whole-file choice.** Several items share a `dst`; tags or `only` pick
   which one a machine gets.
3. **An untracked local file** for what must never be committed: have the
   shared file source `~/.config/shell/local` (or include
   `~/.config/git/local`) if it exists, and create it by hand where needed.

## What each command does

`apply` makes this machine match the manifest: it creates missing links,
repairs ones pointing elsewhere, and removes links into the repo for items
this machine no longer takes. Nothing real is ever destroyed: a file in the
way is moved to `<name>.bak-<timestamp>`, and the only thing apply deletes is
a symlink pointing into the repo. Re-running is harmless.

`status -v` also lists what the repo holds that no item links (archives,
exports, stragglers) — a config file showing up there is usually one that
was committed and never wired into the manifest.

`sync` is commit → pull --rebase → apply → heartbeat → push, with these
guards:

**Secrets check.** `sync` stages everything with `git add --all`, so before
it commits it scans what it staged — and any commits made by hand and not
yet pushed — for credentials: private keys, provider tokens (GitHub,
Bitbucket, AWS, Slack, Anthropic/OpenAI, Google, npm),
`scheme://user:password@host` URLs, `password = <literal>` assignments, and
files that are credential containers by name (`.p12`, `.pfx`, `.jks`,
`id_rsa`, `.env`, `.netrc`). A hit stops the sync before anything is
committed or pushed, and is printed redacted. `-y` does not override it.
For a false positive, put `cfgsync:allow-secret` on the line; for a one-off,
`cfgsync sync --allow-secrets`. Only added lines of outgoing changes are
scanned — it is a second pair of eyes, not a guarantee.

**When the pull conflicts.** Managed files are live — links into the repo —
so a rebase left stopped at a conflict would put `<<<<<<<` markers into
config your shell sources. `sync` therefore aborts the rebase: files and
branch go back to where they were, the commit it made is kept locally,
nothing is pushed, and it names the files in conflict. Resolve it
deliberately (`git pull --rebase`, fix, `git rebase --continue`), then sync
again. `--keep-conflict` leaves the rebase stopped instead.

`sync` will not start on a repo that is mid-rebase (or mid-merge,
cherry-pick or revert), on a detached HEAD, or with unresolved conflicts. On
a branch with no upstream it commits and applies, and says that nothing was
pulled or pushed.

Every git command that reaches the network is bounded: `status` gives up on
the remote after 6 s and a browser sync after 5 minutes, and giving up stops
git together with everything it started.

### Heartbeats and versions

After applying, `sync` writes `machines/<name>.json` — when this machine last
synced, its real hostname, the cfgsync version it runs, and the state of each
item it takes — and commits it on its own as `heartbeat: <name>`. Every
other machine reads these after a pull, so the Machines page, Health and
`cfgsync machine` show which machines have gone quiet, which have items
needing attention, and which run an older cfgsync than the rest.

That last one matters: the manifest loader rejects keys it does not know, so
a manifest using a key from a newer cfgsync stops an older one. Before using
a new manifest feature, update cfgsync on every machine; Health warns about
any machine on an older version than the newest one in use.

A machine with no manifest entry reports too, which is how a new machine's
real hostname shows up for `--claim`. Each machine writes only its own file,
so heartbeats never conflict. The file is rewritten only when something
besides its timestamp changed, or once a week otherwise; a machine counts as
stale after 14 days.

**Machine IDs.** Each heartbeat also carries a machine ID, so two machines
that go by the same name — two Macs that share a hostname, typically — can
be told apart. It is a hash of the OS's own machine identifier (the
hardware UUID on macOS, `/etc/machine-id` on Linux), so the repo never holds
the identifier itself and the ID survives a reset of cfgsync's state;
elsewhere it is random and kept in local state. When `machines/<name>.json`
was written by a machine with another ID, this machine's sync leaves that
file alone (the heartbeat step says why; the rest of the sync goes ahead),
`status` and Health say so, and registering, claiming or taking that name
is refused. Renaming a machine, on that machine, removes its heartbeat
under the old name, and Health points out any such file left behind. A
heartbeat without an ID, written by an older cfgsync, is never taken for a
clash.

## The web app

`cfgsync serve` is the control panel, and can be the main way to use
cfgsync: everything the CLI does — including `sync` — plus a live view of the
repo, the links and the fleet. It listens on `http://127.0.0.1:7420`
(`--port` to change, `--open` to launch the browser) and prints a sign-in
link ending in `?token=…`; open that once per browser and a cookie remembers
it, after which the plain address works and can be bookmarked.

| Page | What it does |
| --- | --- |
| Dashboard | headline numbers (links in place, uncommitted, ↑↓, last sync/apply, health), link-health ring, the `apply` plan with its button, repo state with fetch freshness, fleet bars, 30-day activity, failing checks |
| Health | checks for the ways machines drift — unregistered machine, two machines under one name, missing git email, stopped rebase, stale fetch/sync, backups left beside links, an outdated cfgsync here or on another machine — each with its fix |
| Activity | this machine's apply/adopt/edit/sync log, charted and filterable |
| Items | every item with state, machines (dots), git state; filter by state, tag or text |
| Matrix | machines × items with totals, and a **what-if** column: simulate a machine's name and tags before registering it |
| Machines | register this machine or **claim** a placeholder entry; add, retag, rename, remove; name override; each machine's last heartbeat |
| Manifest | `cfgsync.toml` as text, with the same validation as the forms |
| Sync | the plan — files to commit, the secrets check already run on them, unpushed and incoming commits, apply, push — then **Sync now**, streamed live |
| Git | uncommitted files with their diffs, waiting to push/pull, history, remote; fetch; abort a stopped rebase |
| Sync history | every browser sync with its stored transcript |
| Unlinked / Adopt | repo files no item links; bring a live file into the repo |
| Settings | theme (auto/light/dark), live reload, background fetch, density, sync message template; server info, live server log, token rotation |

The top bar carries live numbers (branch, uncommitted, ↑ahead ↓behind, links
to apply, last fetch) and Fetch / Apply / Sync buttons. ⌘K opens a command
palette over every page, item and machine; `g` then `d s i g m` jumps to
Dashboard, Sync, Items, Git, Machines; `/` focuses a list's filter.

**Live.** A watcher fingerprints the repo and every link every 3 s and
pushes changes over Server-Sent Events: the top bar updates in place, and
idle pages reload themselves (never one with a form you are filling in).
All tabs share one stream — a Web Lock elects one tab to hold it and relay
over a BroadcastChannel — because browsers allow only six connections per
host.

**Editing files.** Managed files are live, so a save goes editor → *Review*
(validates, shows the diff, writes nothing) → *Save*. Validation is the
shell's own `-n` parse for shell files (an extensionless fragment is
recognised by where it is linked), and a parse for JSON and TOML. A save is
refused if the file changed on disk after the editor opened it. The previous
version is kept in `~/.config/cfgsync/backups/<timestamp>/` (not beside the
file, which would litter `git status`), and the write is atomic. Only the
manifest and files belonging to an item can be edited.

**Monaco.** The editor is a plain textarea until you press *Install Monaco*
on an edit page (or in Settings). That downloads the pinned release from the
npm registry once (~18 MB), verifies it against a SHA-256 compiled into
cfgsync, and unpacks only the minified build into `~/.config/cfgsync/monaco/`.
From then on it is served locally: no CDN, no third-party script in a page
that can write to your home directory, and it works offline.

**Access** is restricted, since the app can read and change your config: it
binds to loopback only, requires the token cookie (`SameSite=Strict`),
rejects requests whose `Host` is not `127.0.0.1`/`localhost` (DNS
rebinding), requires a same-origin `Origin` on every non-GET, and sends a
Content-Security-Policy that allows scripts from itself only and no inline
script. `internal/web/server.go` has the reasoning.

## Per-machine state

cfgsync keeps a little state on each machine, outside the repo, in
`~/.config/cfgsync/`: a bytdb database (`cfgsync.bytdb`: the name override,
the repo's location, the apply/sync log, web app preferences and sync
transcripts), the editor's backups and the Monaco cache.

Deleting the database loses the log and preferences, and one thing that
matters: a name set with `cfgsync machine <name>`. Set it again before the
next apply. If the database cannot be read, `apply` and `sync` refuse to run
rather than take the machine for its hostname — under the wrong name, apply
would remove the links of every item the hostname does not qualify for.
`status` and the web app still work and say what is wrong.

The repo is found from `--repo <dir>`, then `$CFGSYNC_REPO`, then by walking
up from the working directory, then wherever cfgsync was last used — so
after the first command inside the repo, `cfgsync status` works from
anywhere.

The CLI and `cfgsync serve` can run at the same time: each read or write of
the database takes a lock (`cfgsync.bytdb.lock`) for as long as it lasts. On
Windows there is no such lock yet, and cfgsync has not been tried there.

## Code layout

```
cmd/cfgsync        flag parsing; renders core's results as text
internal/web       the control panel: renders core's results as HTML (rweb + element + go-styl),
                   live updates over SSE, browser sync as background jobs
internal/core      the operations: init, status, apply, adopt, sync, heartbeats, health checks,
                   manifest and file edits — returns data, never prints
internal/manifest  cfgsync.toml: selection rules, and a comment-preserving editor (edit.go)
internal/linker    inspect / create / prune symlinks, adopt
internal/gitx      the git commands needed, via the git binary (incl. a temp-index preview of a commit)
internal/version   build identification from the Go toolchain's stamp, and ordering across machines
internal/monaco    one-time, hash-verified install of the Monaco editor
internal/state     per-machine bytdb store: settings, event log, sync transcripts
```

The rule that keeps the CLI and the web app honest: `internal/core` returns
plain data and never prints, and nothing outside it decides what an item's
state is.

`go test ./...` runs everything, including git round trips against
throwaway repositories and a multi-process test of the state lock.

## License

MIT — see [LICENSE](LICENSE).
