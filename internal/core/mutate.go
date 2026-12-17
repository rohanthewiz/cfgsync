package core

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/rohanthewiz/cfgsync/internal/manifest"
	"github.com/rohanthewiz/cfgsync/internal/state"
	"github.com/rohanthewiz/serr"
)

// This file holds the operations that change cfgsync.toml or the machine's
// identity. Each one follows the same shape:
//
//	load Doc ─▶ edit one table ─▶ Doc.Save (validates, writes atomically)
//	                                 │
//	                                 └─▶ reload e.Man so the caller's Env
//	                                     reflects what is now on disk
//
// Validation lives in Doc.Save, not here, so no path to the manifest — CLI,
// web form, or the raw-text editor — can write one that does not load or
// that ties two items on a destination.

// reloadManifest refreshes e.Man after a successful save.
func (e *Env) reloadManifest() error {
	m, err := manifest.Load(e.Repo)
	if err != nil {
		return err
	}
	e.Man = m
	return nil
}

func (e *Env) editManifest(edit func(d *manifest.Doc) error) error {
	doc, err := manifest.LoadDoc(e.Repo)
	if err != nil {
		return err
	}
	if err := edit(doc); err != nil {
		return err
	}
	if err := doc.Save(e.Repo); err != nil {
		return err
	}
	return e.reloadManifest()
}

// NormalizeItem tidies user input into the form the manifest stores: slashes
// in src, ~ for home in dst, and no empty or repeated list entries.
func (e *Env) NormalizeItem(it manifest.Item) manifest.Item {
	it.Src = filepath.ToSlash(filepath.Clean(strings.TrimSpace(it.Src)))
	it.Dst = e.Link.ShortDst(filepath.Clean(e.Link.ExpandDst(strings.TrimSpace(it.Dst))))
	it.Tags, it.Only, it.Except = cleanList(it.Tags), cleanList(it.Only), cleanList(it.Except)
	return it
}

func cleanList(in []string) []string {
	var out []string
	for _, v := range in {
		if v = strings.TrimSpace(v); v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

// SplitList parses a comma- or space-separated field into a clean list.
func SplitList(s string) []string {
	return cleanList(strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' }))
}

// UpdateItem replaces item index. The repo path must exist: an item whose
// src is missing can never be applied, and a typo in a form is the likely
// cause, so it is refused here rather than discovered at the next apply.
func UpdateItem(e *Env, index int, it manifest.Item) error {
	it = e.NormalizeItem(it)
	if err := e.requireSrc(it.Src); err != nil {
		return err
	}
	if err := e.editManifest(func(d *manifest.Doc) error { return d.UpdateItem(index, it) }); err != nil {
		return err
	}
	e.LogEvent("edit", "item "+it.Src)
	return nil
}

// AddItem links a file that is already in the repo (the Unlinked page's
// "wire it up"). Bringing in a file from outside the repo is Adopt's job.
func AddItem(e *Env, it manifest.Item) error {
	it = e.NormalizeItem(it)
	if err := e.requireSrc(it.Src); err != nil {
		return err
	}
	if err := e.editManifest(func(d *manifest.Doc) error { d.AddItem(it); return nil }); err != nil {
		return err
	}
	e.LogEvent("edit", "added item "+it.Src)
	return nil
}

func (e *Env) requireSrc(src string) error {
	if src == "" || src == "." {
		return serr.New("repo path is required")
	}
	if !pathExists(e.Link.SrcPath(src)) {
		return serr.New("repo path does not exist", "src", src)
	}
	return nil
}

// DeleteItem removes item index from the manifest. The repo file stays (it
// will show up under Unlinked). With keepLive, this machine's link is first
// replaced by a real copy, so deleting the item does not take a working
// config away from the machine doing the deleting; without it, this
// machine's link is removed here and now.
//
// Other machines are not this call's to change. They see the deletion at
// their next pull, and their next apply removes the link as an orphan —
// recognised from the record of links apply has made there (orphans.go),
// since the manifest no longer names it. keepLive covers only this machine.
//
// Restore runs before the manifest edit: if the copy fails, nothing has
// changed yet and the error is the whole story.
func DeleteItem(e *Env, index int, keepLive bool) error {
	if index < 0 || index >= len(e.Man.Items) {
		return serr.NewF("no item %d", index)
	}
	it := e.Man.Items[index]
	if keepLive {
		if err := e.Link.Restore(it.Src, it.Dst); err != nil {
			return err
		}
	}
	if err := e.editManifest(func(d *manifest.Doc) error { return d.DeleteItem(index) }); err != nil {
		return err
	}
	// Without keepLive, take the link down now rather than leaving it for
	// the next apply: once the item is gone from the manifest nothing would
	// identify the link as ours any more, and it would dangle forever.
	if !keepLive {
		if err := e.Link.Prune(it.Src, it.Dst); err != nil {
			return err
		}
	}
	e.LogEvent("edit", "deleted item "+it.Src)
	return nil
}

// ── machines ─────────────────────────────────────────────────────────────

func AddMachine(e *Env, name string, tags []string) error {
	name = strings.TrimSpace(name)
	if err := e.editManifest(func(d *manifest.Doc) error { return d.AddMachine(name, cleanList(tags)) }); err != nil {
		return err
	}
	e.LogEvent("edit", "added machine "+name)
	return nil
}

func SetMachineTags(e *Env, name string, tags []string) error {
	if err := e.editManifest(func(d *manifest.Doc) error { return d.SetMachineTags(name, cleanList(tags)) }); err != nil {
		return err
	}
	e.LogEvent("edit", "tags of "+name)
	return nil
}

// RenameMachine renames the manifest entry. If it is this machine, and this
// machine is known by a stored override, the override follows — otherwise
// the machine would stop recognising itself the moment it was renamed.
//
// When the entry is this machine's own, its heartbeat under the old name is
// removed as well (the next sync commits the removal and writes the file
// under the new name). Left in place it would read, on every other machine,
// as a machine reporting without a manifest entry. Only a file carrying this
// machine's ID is removed: whose a file is, is otherwise unknown.
func RenameMachine(e *Env, oldName, newName string) error {
	newName = strings.TrimSpace(newName)
	if e.Machine == oldName {
		// Checked before the manifest is touched, since SetMachineName
		// below would refuse the name only after the entry had moved.
		if other := NameClash(e, newName); other != nil {
			return NameTakenError(newName, other)
		}
	}
	if err := e.editManifest(func(d *manifest.Doc) error { return d.RenameMachine(oldName, newName) }); err != nil {
		return err
	}
	if e.Machine == oldName {
		// A hostname-derived name cannot follow a rename by itself, so the
		// new name is pinned as an override in either case.
		if err := SetMachineName(e, newName); err != nil {
			return err
		}
	}
	e.LogEvent("edit", "renamed machine "+oldName+" to "+newName)
	if h, err := readHeartbeat(e, oldName); err == nil && h != nil && h.MachineID != "" && h.MachineID == e.MachineID() {
		if err := os.Remove(filepath.Join(e.Repo, filepath.FromSlash(HeartbeatPath(oldName)))); err == nil {
			e.LogEvent("edit", "removed "+HeartbeatPath(oldName)+", this machine's heartbeat under its old name")
		}
	}
	return nil
}

// RegisterMachine is `cfgsync machine --tags` and the web's "register":
// add this machine's entry under the name it goes by, or retag it.
//
// Refused when another machine already reports under that name. The entry
// is then that machine's, and retagging it from here would change what the
// other machine receives — the quiet failure of two machines sharing a
// hostname (two MacBook Airs, say), where the second one to be set up
// believes it is registering itself.
func RegisterMachine(e *Env, tags []string) error {
	if err := e.RequireIdentity(); err != nil {
		return err
	}
	if other := NameClash(e, e.Machine); other != nil {
		return NameTakenError(e.Machine, other)
	}
	if _, exists := e.Man.Machines[e.Machine]; exists {
		return SetMachineTags(e, e.Machine, tags)
	}
	return AddMachine(e, e.Machine, tags)
}

// ClaimMachine is `cfgsync machine --claim <entry>` and the web's "claim":
// rename a placeholder entry to this machine's name, keeping its tags and
// every only/except that names it.
//
// A placeholder is an entry no machine reports under yet. One that a
// heartbeat (from another machine) already uses is a real machine's, and
// claiming it would take its entry away from it, so that is refused; so is
// claiming while this machine's own name belongs to another machine.
func ClaimMachine(e *Env, entry string) error {
	if err := e.RequireIdentity(); err != nil {
		return err
	}
	if entry == e.Machine {
		return serr.New("this machine already goes by that name; nothing to claim", "entry", entry)
	}
	if other := NameClash(e, entry); other != nil {
		return fmt.Errorf("%w: %q is not a placeholder; a machine with hostname %s reports under it (last synced %s). "+
			"Claim a placeholder, or register this machine with `cfgsync machine <name> --tags …`",
			ErrNameTaken, entry, orUnknown(other.Hostname), Ago(other.Synced))
	}
	if other := NameClash(e, e.Machine); other != nil {
		return NameTakenError(e.Machine, other)
	}
	return RenameMachine(e, entry, e.Machine)
}

func DeleteMachine(e *Env, name string) error {
	if err := e.editManifest(func(d *manifest.Doc) error { return d.DeleteMachine(name) }); err != nil {
		return err
	}
	e.LogEvent("edit", "deleted machine "+name)
	return nil
}

// SetMachineName stores (or, with "", clears) the name this machine goes by.
//
// A name another machine already reports under is refused (NameClash):
// taking it would make this machine apply that machine's items and fight it
// over one heartbeat file. Clearing is checked the same way, against the
// hostname it falls back to.
func SetMachineName(e *Env, name string) error {
	if e.St == nil {
		return serr.New("local state is unavailable, so the name cannot be changed")
	}
	name = strings.TrimSpace(name)
	target := name
	if target == "" {
		target, _, _ = MachineName(nil) // the hostname
	}
	if target != e.Machine {
		if other := NameClash(e, target); other != nil {
			return NameTakenError(target, other)
		}
	}
	var err error
	if name == "" {
		err = e.St.Delete(state.KeyMachine)
	} else {
		err = e.St.Set(state.KeyMachine, name)
	}
	if err != nil {
		return err
	}
	// Read it back rather than assume: the result is then what the next
	// command will see. A write that succeeded means state is usable, so a
	// name that was unknown when the Env was opened is known from here on —
	// unless this read is the one that fails.
	e.Machine, e.MachineSource, e.IdentityErr = MachineName(e.St)
	return nil
}

// ── adopt ────────────────────────────────────────────────────────────────

// AdoptPlan is what an adopt will do, worked out before anything moves.
type AdoptPlan struct {
	Live string        // absolute path of the file being adopted
	Item manifest.Item // the manifest entry that will be added
}

// PlanAdopt validates an adopt and returns its plan without changing
// anything. Every refusal happens here, so a caller that shows the plan and
// then calls Adopt is showing the truth.
func PlanAdopt(e *Env, path, as string, tags, only []string) (*AdoptPlan, error) {
	// A quoted "~/x" reaches us unexpanded by the shell; ExpandDst handles it.
	live, err := filepath.Abs(e.Link.ExpandDst(strings.TrimSpace(path)))
	if err != nil {
		return nil, serr.Wrap(err, "could not resolve path", "path", path)
	}
	for _, it := range e.Man.Items {
		if filepath.Clean(e.Link.ExpandDst(it.Dst)) == live {
			return nil, serr.New("already managed by the manifest", "dst", it.Dst, "src", it.Src)
		}
	}
	// Adopting something inside the repo would move the repo into itself.
	if rel, err := filepath.Rel(e.Repo, live); err == nil && !strings.HasPrefix(rel, "..") {
		return nil, serr.New("that path is inside the config repo; add it as an item instead", "path", path)
	}
	if nested := nestedGitRepo(live); nested != "" {
		where := "contains a git repository (" + nested + ")"
		if nested == "." {
			where = "is itself a git repository"
		}
		return nil, serr.New("that directory "+where+". "+
			"Sync stages with `git add --all`, which records a repository inside the config repo as a bare "+
			"pointer to a commit, not its files, so every other machine would get an empty directory. "+
			"Adopt the files beside it one by one, or leave the directory out",
			"path", path, "repository", nested)
	}

	repoRel := strings.TrimSpace(as)
	if repoRel == "" {
		if repoRel, err = e.Link.DefaultRepoPath(live); err != nil {
			return nil, err
		}
	}
	item := e.NormalizeItem(manifest.Item{Src: repoRel, Dst: live, Tags: tags, Only: only})

	// Evaluate the would-be manifest before touching anything. If the new
	// item's own restrictions exclude this machine, the next apply would
	// treat the fresh link as a leftover and remove it — the file would be
	// safe in the repo but would quietly stop being live here, on the one
	// machine known to use it. Also catches a dst tie with an existing item.
	trial := *e.Man
	trial.Items = append(slices.Clone(e.Man.Items), item)
	decisions, err := trial.Select(e.Machine)
	if err != nil {
		return nil, err
	}
	if d := decisions[len(decisions)-1]; !d.Applies {
		return nil, serr.New("this machine would not receive the item it is adopting; "+
			"give the machine the tag first, or relax the tags/only restriction",
			"machine", e.Machine, "reason", d.Reason)
	}
	// Dry-run the move itself: catches "already a symlink", "nothing there",
	// and a repo path that is taken.
	if err := e.Link.Adopt(live, item.Src, true); err != nil {
		return nil, err
	}
	return &AdoptPlan{Live: live, Item: item}, nil
}

// nestedGitRepo returns the first git repository found in the directory at
// live — its path relative to live, such as "marketplaces/x" or "." for
// live itself — or "" when there is none (or live is not a directory).
//
// A repository is recognised by a ".git" entry, directory or file: a
// submodule or a linked worktree has a .git *file* naming where its git
// directory lives, and git treats it as a repository all the same. The walk
// stops at the first one, and symlinks are not followed (WalkDir does not),
// matching what `git add` would see.
//
// This is a refusal rather than a warning because the failure is silent
// where it matters: on the adopting machine everything still works (the
// files are in the repo directory, under the nested .git), `git add --all`
// prints only a hint, and the other clones get an empty directory.
// Reproduced in a scratch repo: the nested repo was committed as a gitlink
// (mode 160000) and nothing else.
func nestedGitRepo(live string) string {
	if fi, err := os.Stat(live); err != nil || !fi.IsDir() {
		return ""
	}
	found := ""
	_ = filepath.WalkDir(live, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil // an unreadable corner; adopt's own move will report real trouble
		}
		if d.Name() == ".git" && p != live {
			if rel, err := filepath.Rel(live, filepath.Dir(p)); err == nil {
				found = rel
			}
			return filepath.SkipAll
		}
		return nil
	})
	return found
}

// Adopt carries out a plan:
//
//  1. move   ~/.config/foo/bar.toml  ->  <repo>/foo/bar.toml
//  2. link   ~/.config/foo/bar.toml  ->  <repo>/foo/bar.toml
//  3. record an [[item]] for it in cfgsync.toml
//
// The move and link come before the manifest edit. If step 3 fails the file
// is still live through its link and the fix is a hand-written item; the
// other order could leave a manifest entry naming a src that does not exist.
func Adopt(e *Env, p *AdoptPlan) error {
	if err := e.Link.Adopt(p.Live, p.Item.Src, false); err != nil {
		return err
	}
	// Recorded now rather than left to the next apply, so the link is
	// known to be cfgsync's even if the item is deleted before then.
	e.recordLink(p.Live, p.Item.Src)
	if err := e.editManifest(func(d *manifest.Doc) error { d.AddItem(p.Item); return nil }); err != nil {
		return serr.Wrap(err, "file was moved and linked, but the manifest entry must be added by hand")
	}
	e.LogEvent("adopt", p.Item.Dst+" as "+p.Item.Src)
	return nil
}
