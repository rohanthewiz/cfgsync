package core

import (
	"sort"

	"github.com/rohanthewiz/cfgsync/internal/manifest"
)

// Orphaned links: links cfgsync put in place for an item that has since
// left the manifest.
//
// Leftovers (ops.go) cover an item that is still listed but no longer
// applies here; the manifest still names its dst and src, so apply can
// recognise the link and remove it. Deleting the item outright — by hand in
// cfgsync.toml, or with the web app's Remove on another machine — takes that
// evidence away, and before links were recorded the link simply stayed,
// pointing at a repo file nothing managed, with neither apply nor status
// saying so.
//
// Apply now records every link it has in place (state's links table) and
// works from that record:
//
//	recorded dst ──▶ does any item name it? ── yes ─▶ the item's business
//	                         │                        (link, repoint, leftover)
//	                         no
//	                         ▼
//	                 linker.Owns(src, dst)? ── no ─▶ not ours (gone, a real
//	                         │                        file, repointed by hand):
//	                         yes                      forget the record
//	                         ▼
//	                 orphan: status lists it, apply removes the link
//
// A link into the repo that cfgsync never recorded — one made by hand, or
// on a machine whose state was reset — is never an orphan, however much it
// looks like one. Missing a link is recoverable by hand; removing one a
// person made is not something cfgsync should be able to do.

// OrphanReason is the Reason on an orphan's apply step, and the note status
// gives it.
const OrphanReason = "its item is no longer in the manifest"

// OrphanLink is a recorded link whose item no manifest entry names any more.
type OrphanLink struct {
	Src    string // repo-relative, as recorded
	Dst    string // display form: ~/...
	AbsDst string
}

// recordedLinks is the record, or nil when there is none to go by: no state
// store, or one that could not be read just now. Nil switches the orphan
// pass off for the run rather than failing it — the record is an aid, and
// without it apply behaves as it did before links were recorded.
func (e *Env) recordedLinks() map[string]string {
	if e.St == nil {
		return nil
	}
	rec, err := e.St.Links()
	if err != nil {
		return nil
	}
	return rec
}

// namedDsts is the set of destinations any manifest item names, applying
// here or not. A dst in it belongs to the item logic in ops.go; only a dst
// outside it can be an orphan.
func namedDsts(e *Env) map[string]bool {
	named := make(map[string]bool, len(e.Man.Items))
	for _, it := range e.Man.Items {
		named[e.Link.ExpandDst(it.Dst)] = true
	}
	return named
}

// orphansIn picks the orphans out of a record, sorted by destination so
// status and apply list them in the same, stable order.
func orphansIn(e *Env, rec map[string]string) []OrphanLink {
	named := namedDsts(e)
	var out []OrphanLink
	for dst, src := range rec {
		if named[dst] || !e.Link.Owns(src, dst) {
			continue
		}
		out = append(out, OrphanLink{Src: src, Dst: e.Link.ShortDst(dst), AbsDst: dst})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].AbsDst < out[j].AbsDst })
	return out
}

// Orphans lists the links apply would remove because their item is gone.
// Read-only: it inspects and reads state, and writes neither.
func Orphans(e *Env) []OrphanLink {
	return orphansIn(e, e.recordedLinks())
}

// PendingCount is how many changes apply would make: the items that need
// action plus the orphaned links. Every place that shows "N to apply" uses
// it, so the dashboard, the top bar, the sync page and status agree.
func PendingCount(e *Env, items []ItemStatus) int {
	n := len(Orphans(e))
	for _, it := range items {
		if it.Kind.NeedsAction() {
			n++
		}
	}
	return n
}

// pruneOrphans is apply's orphan pass: one ActPrune step per orphan, the
// link removed unless dry. It runs before the items are applied, so that an
// orphaned directory link is gone before an item whose dst lies under that
// directory is linked — otherwise creating the new link's parent would
// follow the old link into the repo and put the link inside the checkout.
func pruneOrphans(e *Env, rec map[string]string, r *ApplyReport) {
	for _, o := range orphansIn(e, rec) {
		step := ApplyStep{
			Index:  -1, // no manifest item; nothing renders a link to it
			Item:   manifest.Item{Src: o.Src, Dst: o.Dst},
			Dst:    o.Dst,
			Action: ActPrune,
			Reason: OrphanReason,
		}
		r.Pruned++
		if !r.DryRun {
			if _, err := e.Link.PruneOwned(o.Src, o.AbsDst); err != nil {
				step.Action, step.Err = ActFailed, err
				r.Pruned--
				r.Failed++
			}
		}
		r.Steps = append(r.Steps, step)
	}
}

// reconcileLinks brings the record in line with the filesystem after a real
// apply. The record should hold exactly the links cfgsync has in place, so
// every recorded or just-applied dst is checked with linker.Owns:
//
//	owned, src unchanged   ─▶ nothing to write
//	owned, new or changed  ─▶ record dst → src
//	not owned (removed, a real file now, repointed elsewhere) ─▶ forget it
//
// applied holds the applying items whose link is now in place, so the first
// apply after upgrading records every link that was already there: those
// links resolve to their item's file, the same evidence the leftover logic
// already acts on.
//
// Best effort, as the event log is: failing to record means only that a
// later removal of the item is not followed here, which is how apply
// behaved before the record existed.
func reconcileLinks(e *Env, rec, applied map[string]string) {
	if e.St == nil || rec == nil {
		return
	}
	set := map[string]string{}
	var forget []string
	consider := func(dst, src string) {
		if !e.Link.Owns(src, dst) {
			if _, was := rec[dst]; was {
				forget = append(forget, dst)
			}
			return
		}
		if rec[dst] != src {
			set[dst] = src
		}
	}
	for dst, src := range applied {
		consider(dst, src)
	}
	for dst, src := range rec {
		if _, done := applied[dst]; !done {
			consider(dst, src)
		}
	}
	_ = e.St.UpdateLinks(set, forget)
}

// recordLink notes one link made outside apply (adopt), best effort.
func (e *Env) recordLink(absDst, src string) {
	if e.St != nil {
		_ = e.St.UpdateLinks(map[string]string{absDst: src}, nil)
	}
}
