package core

import (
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
// config away from the machine doing the deleting; without it, the next
// apply removes the link as a leftover.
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
func RenameMachine(e *Env, oldName, newName string) error {
	newName = strings.TrimSpace(newName)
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
	return nil
}

func DeleteMachine(e *Env, name string) error {
	if err := e.editManifest(func(d *manifest.Doc) error { return d.DeleteMachine(name) }); err != nil {
		return err
	}
	e.LogEvent("edit", "deleted machine "+name)
	return nil
}

// SetMachineName stores (or, with "", clears) the name this machine goes by.
func SetMachineName(e *Env, name string) error {
	if e.St == nil {
		return serr.New("local state is unavailable, so the name cannot be changed")
	}
	name = strings.TrimSpace(name)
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
	if err := e.editManifest(func(d *manifest.Doc) error { d.AddItem(p.Item); return nil }); err != nil {
		return serr.Wrap(err, "file was moved and linked, but the manifest entry must be added by hand")
	}
	e.LogEvent("adopt", p.Item.Dst+" as "+p.Item.Src)
	return nil
}
