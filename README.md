# cfgsync

Keep your config files — shell, git, editors, tools — in one git repository
and in step across every machine you use.

Config lives in the repo and is **symlinked** into place, so editing a file
on any machine edits the repo directly; there is no copy to forget to push
back. A manifest, `cfgsync.toml`, says which machines get which files, so
the work laptop can take the work git identity and the home machine the
personal one from the same repo.

```
cfgsync init [dir]      start a config repo, with this machine registered
cfgsync machine         show or set this machine's name and tags; list every machine
cfgsync status          who am I, is the repo current, is every link in place
cfgsync apply           create/repair links; remove links no longer wanted here
cfgsync adopt <path>    move a live file into the repo, link it back, record it
cfgsync sync            commit local edits -> pull --rebase -> apply -> heartbeat -> push
cfgsync doctor          the health checks (the web app's Health page), each with its fix
cfgsync serve           the control panel: all of the above, live, in the browser
cfgsync version         this build, and the command that updates it
```

`cfgsync help` lists every flag. In short: **`init` once, `adopt` to bring
files in, `machine --tags` + `apply` on each new machine, and `sync`
whenever anything changed** — see *Getting started* and *Day to day*.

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

The whole picture first. Each config file is stored once, in your config
repo, and every machine has a clone of that repo. On each machine that
takes a file, the file's usual place holds a symlink into the clone. git
carries changes between the clones, and `cfgsync.toml` says which machine
takes which file:

```
  laptop                                                   desktop
  ~/.zshrc                                                 ~/.zshrc
     │ symlink                                                │ symlink
     ▼                                                        ▼
  ~/dotfiles/  (clone)  ◀── sync ──▶  remote  ◀── sync ──▶  ~/dotfiles/  (clone)
    zshrc                         (private git repo)          zshrc
    cfgsync.toml                                              cfgsync.toml
```

Setting up is two procedures: one, once, on the first machine (create the
repo, bring files in, publish it); the other on every machine after that
(clone, register, link).

### First machine: create a config repo

**1. Create the repo.**

```sh
cfgsync init ~/dotfiles --tags personal,mac
cd ~/dotfiles
```

`init` creates the directory if needed, runs `git init` in it, and writes
`cfgsync.toml` with this machine registered under its short hostname
(`hostname -s`) and the tags you gave; it prints the name it used. The
starter manifest explains the item syntax in comments. Nothing is
committed, linked or pushed yet. Without a directory, `init` uses the
current one.

Tags are free-form labels — `work`, `personal`, `mac`, `linux`, `laptop`,
whatever divides your machines. Items opt in to them later, so a few broad
ones are enough to start; `cfgsync machine --tags …` changes them any time.

If the hostname is a poor name for the machine (a corporate one that gets
reassigned, two laptops both called `MacBook-Pro`), rename the entry now,
giving the name `init` printed:

```sh
cfgsync machine laptop --claim MacBook-Pro
```

`init` refuses a directory that already has a `cfgsync.toml`, and one inside
another git repository (sync stages with `git add --all`, which would sweep
up the enclosing project). The top level of an existing repository is fine:
`cfgsync init` there adds the manifest and leaves its history alone — see
*Starting from an existing dotfiles repo* below.

**2. Bring files in.**

```sh
cfgsync adopt ~/.zshrc --dry-run          # show where it would go; changes nothing
cfgsync adopt ~/.zshrc
cfgsync adopt ~/.gitconfig
cfgsync adopt ~/.config/nvim              # a whole directory works the same way
```

Each `adopt` moves the file into the repo, puts a symlink to it in the old
place, and records an `[[item]]` for it in `cfgsync.toml`. The repo path is
the path under your home with any `.config/` and the leading dot dropped —
`~/.zshrc` becomes `zshrc`, `~/.config/nvim` becomes `nvim` — so the repo's
top level stays readable in a plain `ls`. `--as zsh/.zshrc` chooses a
different one.

An adopted item goes to every machine unless restricted: `--tags work`
gives it only to machines with that tag, `--only laptop` only to the named
machines. This machine must be one of them (adopt refuses otherwise: the
next apply would unlink the file it just adopted). `adopt` also refuses a
path that is already a symlink, one inside the repo, and one outside your
home unless `--as` names its repo path.

The web app (`cfgsync serve`) also suggests files worth adopting.

**3. Make the first commit.**

```sh
cfgsync sync
```

`sync` lists the files it is about to commit and asks before committing
(`-y` skips the question, `-m` sets the message). It runs the secrets check
first — the point of committing with `sync` rather than by hand, since
config files are where tokens hide. With no remote yet it stops after the
commit and says so: `done locally — … to publish: git push -u origin main`.

**4. Publish it.**

Create an **empty, private** repository at your git host — no README or
licence, so that its history starts with yours — and push to it once:

```sh
git remote add origin git@github.com:you/dotfiles.git
git push -u origin HEAD                   # -u: sync pulls and pushes this branch from now on
```

**5. From now on**, `cfgsync sync` is the command to run whenever something
changed: it commits, pulls the other machines' changes, applies them here,
and pushes. *Day to day* below has the rest.

#### Starting from an existing dotfiles repo

Run `cfgsync init --tags …` in the repo's top level. Files `adopt` moved in
are recorded for you; files that are already in the repo need an item
written by hand — `src` the path in the repo, `dst` where it belongs:

```toml
[[item]]
src = "zsh/.zshrc"
dst = "~/.zshrc"
```

Then `cfgsync apply --dry-run` and `cfgsync apply`. A link already pointing
at the file is left as it is, a link pointing anywhere else is replaced,
and a real file in the way is backed up (as below). If the repo already
has an upstream, the first `cfgsync sync` commits the manifest and pushes
it; steps 3 and 4 above are not needed.

### Every other machine

**1. Install cfgsync and clone the repo.**

```sh
go install github.com/rohanthewiz/cfgsync/cmd/cfgsync@latest
git clone git@github.com:you/dotfiles.git ~/dotfiles
cd ~/dotfiles
```

**2. Register the machine.**

```sh
cfgsync machine --tags work,mac
```

This adds `[machines.<hostname>]` with those tags to `cfgsync.toml`, which
decides what the machine receives. Until a machine is registered it has no
tags and gets only the untagged items. `cfgsync status` shows the name and
tags it sees at any point.

If the hostname is unhelpful, name the machine in the same step: `cfgsync
machine laptop --tags work,mac`. The name is stored on the machine (see
*Per-machine state*), not in the repo. If the manifest already has an entry
waiting for this machine, take it over instead (see the end of this
section).

**3. Preview, then link.**

```sh
cfgsync apply --dry-run                   # see what it would do
cfgsync apply                             # create the links
```

A real file found where a link belongs is moved aside to
`<name>.bak-<timestamp>`, never overwritten — check those backups for
anything the repo's version lacks, before or after.

**4. Publish the registration.**

```sh
cfgsync sync -m "add work laptop"
```

This commits the manifest change and writes the machine's first heartbeat
(see *Heartbeats*), so every other machine knows it exists.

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

## Day to day

After setup, the files are just your config files: edit them where they
have always been. Each is a link into the repo, so an edit on any machine
is an edit to the repo, waiting to be synced.

| To | Run |
| --- | --- |
| publish your edits and take everyone else's | `cfgsync sync` |
| see where this machine stands | `cfgsync status` — name, tags, repo state, every link |
| check for drift and its fixes | `cfgsync doctor` (`-q` for problems only; exits 1 if a check fails) |
| be told when there is something to pull | `cfgsync behind` in your shell's startup file (below) |
| bring another file in | `cfgsync adopt <path>`, then `cfgsync sync` |
| … only for some machines | `cfgsync adopt <path> --tags work` (or `--only laptop`) |
| change a machine's tags | on that machine: `cfgsync machine --tags work,mac,linux`, then `apply`, then `sync` |
| see every machine | `cfgsync machine` — each one's last sync and build, from its heartbeat |
| do all of this in a browser | `cfgsync serve --open` |
| update cfgsync | `go install github.com/rohanthewiz/cfgsync/cmd/cfgsync@latest`, on every machine |

What those do, in more detail:

- **`sync`** is the one command for moving changes. It commits what changed
  here (asking first, after the secrets check), pulls the other machines'
  commits, applies the result — so an item another machine added is linked
  here in the same step — and pushes. Run it with nothing to commit to just
  pick up changes. If you and another machine edited the same lines, the
  pull stops without touching your files; see *When the pull conflicts*.
- **`status`** asks the remote whether there is anything to pull (`--offline`
  skips that) and lists each item as linked, missing, blocked by a real file,
  or skipped on this machine, with the reason. `-v` also lists repo files no
  item links. When something needs attention, it names the command.
- **A notice when other machines have pushed.** Put this in the shared
  `.zshrc` (or `.bashrc`):

  ```sh
  command -v cfgsync >/dev/null && cfgsync behind
  ```

  A new shell then prints one line when there is something to pull, and
  nothing otherwise:

  ```
  cfgsync: 3 commits behind origin/main — `cfgsync sync` to pull them
  ```

  The count comes from the last fetch, so it costs one quick local
  `git status` and never waits on the network. To keep it current on a
  machine where nothing else fetches, `behind` also starts a `git fetch` in
  the background when the remote has not been checked for an hour
  (`--fetch-every 30m` to change that). It does not wait for that fetch, so
  what the fetch finds shows up in the *next* shell. The fetch cannot prompt
  for a password and gives up after 6 s. Each one it starts is recorded in
  `.git/cfgsync-fetch-started`, so an offline machine tries once an hour, not
  with every shell. `--offline` never fetches. The exit status is 0 either
  way, so a prompt that shows the last command's status stays clean. The
  web app shows the same count in its top bar.
- **New files on other machines.** An item adopted on one machine reaches
  the others on their next `sync`. A real file already where the link
  belongs there is backed up, as in setup.
- **Tags** are replaced, not added to: `--tags` takes the machine's full
  list. Removing a tag means the items that needed it no longer apply here,
  and the next `apply` (or `sync`) removes their links; the files stay in the
  repo. To retag a machine from elsewhere, edit its entry in `cfgsync.toml`
  or use the web app's Machines page.
- **Stop managing a file.** Delete its `[[item]]` from `cfgsync.toml` (or
  remove it on its page in the web app), then `sync`. The file stays in the
  repo (`status -v` lists it as unlinked), and every machine's link to it
  goes: on the machine you remove it from at once (web app) or at the next
  `apply`, and on the others at their next `sync`. `status` lists such a
  link until then, and `apply` removes only links it recorded making, so a
  link into the repo made by hand is left alone. Where the file should
  stay, keep a plain copy instead — the web app's *Keep it working on this
  machine* does that on the machine you remove the item from; elsewhere,
  copy it back after the `sync` that removed the link, for a file or a
  directory alike:

  ```sh
  cp -R <repo>/<src> ~/.foo
  ```

  Once no machine needs it, `git rm` the repo copy if you no longer want
  it. Doing that in the same commit as the item's removal is fine: the
  links it leaves dangling are removed all the same.
- **From anywhere.** After the first command run inside the repo, cfgsync
  remembers where it is, so every command works from any directory (see
  *Per-machine state* for the full lookup order).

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
this machine no longer takes, or that the manifest no longer lists (only
links it recorded making; see *Per-machine state*). Nothing real is ever destroyed: a file in the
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
pulled or pushed — which is how a new repo's first commit is made, before
it has a remote.

Every git command that reaches the network is bounded: `status` and
`behind`'s background fetch give up on the remote after 6 s and a browser
sync after 5 minutes, and giving up stops git together with everything it
started.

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
| Health | checks for the ways machines drift — unregistered machine, two machines under one name, missing git email, stopped rebase, stale fetch/sync, backups left beside links, a tag or machine name in the manifest that matches nothing, an outdated cfgsync here or on another machine — each with its fix |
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
the repo's location, the links apply has put in place, the apply/sync log,
web app preferences and sync transcripts), the editor's backups and the
Monaco cache.

Deleting the database loses the log and preferences, and one thing that
matters: a name set with `cfgsync machine <name>`. Set it again before the
next apply. The record of links is rebuilt by that apply from the links it
finds in place; a link whose item was removed in the meantime is no longer
recognised as cfgsync's and stays until removed by hand. If the database cannot be read, `apply` and `sync` refuse to run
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
internal/state     per-machine bytdb store: settings, recorded links, event log, sync transcripts
```

The rule that keeps the CLI and the web app honest: `internal/core` returns
plain data and never prints, and nothing outside it decides what an item's
state is.

`go test ./...` runs everything, including git round trips against
throwaway repositories and a multi-process test of the state lock.

## License

MIT — see [LICENSE](LICENSE).
