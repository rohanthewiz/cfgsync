package core

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/rohanthewiz/cfgsync/internal/manifest"
)

// deleteItemElsewhere removes item index from the manifest the way a pull
// does after another machine removed it: the manifest changes, and nothing
// on this machine is touched.
func deleteItemElsewhere(t *testing.T, e *Env, index int) {
	t.Helper()
	doc, err := manifest.LoadDoc(e.Repo)
	if err != nil {
		t.Fatal(err)
	}
	if err := doc.DeleteItem(index); err != nil {
		t.Fatal(err)
	}
	if err := doc.Save(e.Repo); err != nil {
		t.Fatal(err)
	}
	if err := e.reloadManifest(); err != nil {
		t.Fatal(err)
	}
}

func recorded(t *testing.T, e *Env) map[string]string {
	t.Helper()
	rec, err := e.St.Links()
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

// The case N-027 reproduced: an item removed on another machine left its
// link here, and neither apply nor status mentioned it. Now status lists
// it, a dry run plans its removal, apply removes it — and a link into the
// repo that a person made by hand is left alone throughout.
func TestOrphanedLinkIsListedAndRemoved(t *testing.T) {
	e := sandboxEnv(t)
	withState(t, e) // the record of links lives in state
	if _, err := Apply(e, false); err != nil {
		t.Fatal(err)
	}
	if got := len(recorded(t, e)); got != 3 {
		t.Fatalf("after the first apply, %d links recorded; want 3", got)
	}

	// A link into the repo that cfgsync did not make.
	handmade := filepath.Join(e.Home, "handmade")
	if err := os.Symlink(filepath.Join(e.Repo, "secret/archive.txt"), handmade); err != nil {
		t.Fatal(err)
	}

	deleteItemElsewhere(t, e, 0) // shell/aliases → ~/.config/shell/aliases
	live := filepath.Join(e.Home, ".config/shell/aliases")

	// What status reports (Status itself also asks git, which the sandbox
	// repo is not, so its two inputs are checked directly).
	orphans := Orphans(e)
	if len(orphans) != 1 || orphans[0].Src != "shell/aliases" || orphans[0].Dst != "~/.config/shell/aliases" {
		t.Fatalf("orphans = %+v; want the removed item's link only", orphans)
	}
	items, err := ItemStatuses(e, e.Machine)
	if err != nil {
		t.Fatal(err)
	}
	if n := PendingCount(e, items); n != 1 {
		t.Errorf("pending = %d; want 1", n)
	}

	dry, err := Apply(e, true)
	if err != nil {
		t.Fatal(err)
	}
	if dry.Pruned != 1 || dry.Steps[0].Action != ActPrune || dry.Steps[0].Index != -1 || dry.Steps[0].Reason != OrphanReason {
		t.Fatalf("dry run: pruned %d, first step %+v; want the orphan planned first", dry.Pruned, dry.Steps[0])
	}
	if !isLink(live) {
		t.Fatal("a dry run removed the link")
	}

	real, err := Apply(e, false)
	if err != nil {
		t.Fatal(err)
	}
	if real.Pruned != 1 || real.Failed != 0 {
		t.Errorf("apply: %s; want 1 removed, no failures", real.Summary())
	}
	if _, err := os.Lstat(live); err == nil {
		t.Error("the orphaned link is still in place")
	}
	if !pathExists(filepath.Join(e.Repo, "shell/aliases")) {
		t.Error("apply removed the repo file")
	}
	if !isLink(handmade) {
		t.Error("apply removed a link into the repo that it never recorded")
	}
	if _, still := recorded(t, e)[live]; still {
		t.Error("the removed link is still recorded")
	}

	// Done once: the next run finds nothing to remove and writes nothing.
	again, err := Apply(e, false)
	if err != nil {
		t.Fatal(err)
	}
	if again.Pruned != 0 {
		t.Errorf("second apply removed %d more", again.Pruned)
	}
}

// The record is not trusted over the filesystem. A recorded link repointed
// by hand is no longer cfgsync's: apply leaves it and forgets the record. A
// recorded link left dangling because its repo file was `git rm`ed along
// with the item still carries the exact target apply wrote, and goes.
func TestOrphanPassTrustsTheFilesystem(t *testing.T) {
	e := sandboxEnv(t)
	withState(t, e) // the record of links lives in state
	if _, err := Apply(e, false); err != nil {
		t.Fatal(err)
	}
	aliases := filepath.Join(e.Home, ".config/shell/aliases")
	settings := filepath.Join(e.Home, ".config/micro/settings.json")

	// Repoint aliases somewhere of the person's own choosing.
	mine := filepath.Join(e.Home, "my-aliases")
	if err := os.WriteFile(mine, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(aliases); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(mine, aliases); err != nil {
		t.Fatal(err)
	}
	// Remove the settings item and its repo file together.
	if err := os.Remove(filepath.Join(e.Repo, "micro/settings.json")); err != nil {
		t.Fatal(err)
	}
	deleteItemElsewhere(t, e, 1) // micro/settings.json
	deleteItemElsewhere(t, e, 0) // shell/aliases

	r, err := Apply(e, false)
	if err != nil {
		t.Fatal(err)
	}
	if r.Pruned != 1 {
		t.Errorf("apply: %s; want only the dangling link removed", r.Summary())
	}
	if _, err := os.Lstat(settings); err == nil {
		t.Error("the dangling link to the removed repo file is still there")
	}
	if target, _ := os.Readlink(aliases); target != mine {
		t.Errorf("the repointed link was touched: now -> %q", target)
	}
	rec := recorded(t, e)
	for _, p := range []string{aliases, settings} {
		if _, still := rec[p]; still {
			t.Errorf("%s is still recorded", p)
		}
	}
}

// Links made before cfgsync recorded them (or on a machine whose state was
// reset) are taken into the record by the first apply that finds them in
// place — so an item removed after that is followed here too.
func TestFirstApplyRecordsExistingLinks(t *testing.T) {
	e := sandboxEnv(t) // no state: as an older cfgsync would have run
	if _, err := Apply(e, false); err != nil {
		t.Fatal(err)
	}
	withState(t, e)
	if got := len(recorded(t, e)); got != 0 {
		t.Fatalf("fresh state holds %d links", got)
	}
	r, err := Apply(e, false)
	if err != nil {
		t.Fatal(err)
	}
	if r.OK != 3 || r.Changed != 0 {
		t.Errorf("apply over existing links: %s; want 3 ok, nothing changed", r.Summary())
	}
	if got := len(recorded(t, e)); got != 3 {
		t.Errorf("%d links recorded; want the 3 already in place", got)
	}
}

// Adopt records the link it leaves behind, so an item adopted and then
// deleted (here or elsewhere) before any apply is still recognised.
func TestAdoptRecordsItsLink(t *testing.T) {
	e := sandboxEnv(t)
	withState(t, e) // the record of links lives in state
	live := filepath.Join(e.Home, ".foorc")
	if err := os.WriteFile(live, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := PlanAdopt(e, live, "", []string{"x"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := Adopt(e, p); err != nil {
		t.Fatal(err)
	}
	if src := recorded(t, e)[live]; src != "foorc" {
		t.Errorf("recorded src for the adopted link = %q; want foorc", src)
	}
	deleteItemElsewhere(t, e, len(e.Man.Items)-1)
	if o := Orphans(e); len(o) != 1 || o[0].AbsDst != live {
		t.Errorf("orphans after deleting the adopted item = %+v", o)
	}
}
