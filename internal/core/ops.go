package core

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/rohanthewiz/cfgsync/internal/gitx"
	"github.com/rohanthewiz/cfgsync/internal/linker"
	"github.com/rohanthewiz/cfgsync/internal/manifest"
	"github.com/rohanthewiz/cfgsync/internal/state"
	"github.com/rohanthewiz/serr"
)

// FetchTimeout bounds status's contact with the remote. Status is run
// casually and often; offline it should hesitate, not hang.
const FetchTimeout = 6 * time.Second

// Kind is the state of one manifest item on this machine. It folds together
// the two questions a front end would otherwise have to combine itself —
// "does the manifest give this item to this machine?" (manifest.Decision)
// and "what is at its destination?" (linker.State) — into one value per row.
type Kind int

const (
	KindOK         Kind = iota // applies, correct link in place
	KindMissing                // applies, nothing at dst
	KindWrongLink              // applies, a link pointing elsewhere
	KindBlocked                // applies, a real file sits at dst
	KindSrcMissing             // applies, but the repo path does not exist
	KindSkipped                // does not apply here; nothing to do
	KindLeftover               // does not apply here, yet its link is still in place
)

// Marker is the two-character state column, kept from the shell link script
// cfgsync grew out of, so every rendering of cfgsync's output reads alike.
func (k Kind) Marker() string {
	return [...]string{"ok", "+ ", "~>", "->", "!!", "--", "x "}[k]
}

// NeedsAction reports whether `apply` would change something for this item.
func (k Kind) NeedsAction() bool { return k != KindOK && k != KindSkipped }

func kindOf(s linker.State) Kind {
	switch s {
	case linker.OK:
		return KindOK
	case linker.Missing:
		return KindMissing
	case linker.WrongLink:
		return KindWrongLink
	case linker.Blocked:
		return KindBlocked
	default:
		return KindSrcMissing
	}
}

// ItemStatus is one row of the status listing.
type ItemStatus struct {
	Index  int // position in the manifest's [[item]] order; the item's identity for edits and URLs
	Item   manifest.Item
	Dst    string // display form: ~/...
	Kind   Kind
	Reason string // why it is skipped or a leftover
	Target string // WrongLink: where the link currently points
	State  linker.State
}

// StatusReport is everything `status` shows.
type StatusReport struct {
	Machine       string
	MachineSource string
	Tags          []string
	Known         bool // machine has an entry in the manifest
	RepoShort     string
	Git           gitx.Info
	Offline       bool
	LastApply     *state.Event
	LastSync      *state.Event
	Items         []ItemStatus
	Orphans       []OrphanLink // recorded links whose item has left the manifest (orphans.go)
	Pending       int          // changes apply would make: items needing action, plus orphans
}

// Status gathers the report. fetch controls whether the remote is contacted.
func Status(e *Env, fetch bool) (*StatusReport, error) {
	mach, known := e.Man.Machines[e.Machine]
	r := &StatusReport{
		Machine:       e.Machine,
		MachineSource: e.MachineSource,
		Tags:          mach.Tags,
		Known:         known,
		RepoShort:     e.Link.ShortDst(e.Repo),
		Offline:       !fetch,
	}

	var err error
	if r.Git, err = (gitx.Repo{Dir: e.Repo}).Status(fetch, FetchTimeout); err != nil {
		return nil, err
	}
	if e.St != nil {
		r.LastApply, _ = e.St.Last("apply")
		r.LastSync, _ = e.St.Last("sync")
	}
	if r.Items, err = ItemStatuses(e, e.Machine); err != nil {
		return nil, err
	}
	r.Orphans = Orphans(e)
	r.Pending = len(r.Orphans)
	for _, it := range r.Items {
		if it.Kind.NeedsAction() {
			r.Pending++
		}
	}
	return r, nil
}

// ItemStatuses evaluates every manifest item for this machine's filesystem
// under the selection rules of the named machine. The two are separate so
// the matrix view can ask "what would workmac get?" — though destinations
// are only ever inspected when machine is this machine, since another
// machine's filesystem is not ours to look at.
func ItemStatuses(e *Env, machine string) ([]ItemStatus, error) {
	decisions, err := e.Man.Select(machine)
	if err != nil {
		return nil, err
	}
	local := machine == e.Machine
	claimed := claimedDsts(e, decisions)

	out := make([]ItemStatus, len(decisions))
	for i, d := range decisions {
		is := ItemStatus{Index: i, Item: d.Item, Dst: e.ShortDst(d.Item.Dst), Reason: d.Reason}
		switch {
		case !d.Applies && local && isLeftover(e, d, claimed):
			is.Kind = KindLeftover
		case !d.Applies:
			is.Kind = KindSkipped
		case local:
			rep := e.Link.Inspect(d.Item.Src, d.Item.Dst)
			is.Kind, is.State, is.Target = kindOf(rep.State), rep.State, rep.Target
		default:
			is.Kind = KindOK // "would apply there"; nothing to inspect from here
		}
		out[i] = is
	}
	return out, nil
}

// isLeftover reports whether a skipped item still has its link in place on
// this machine, i.e. it was consumed here once and should now be removed.
//
// Two kinds of skipped item are never leftovers, because their dst rightly
// holds (or is about to hold) another item's link: one that lost its dst to
// a more specific item, and one whose dst is claimed by any applying item —
// the work git identity seen from a personal machine, say. Repointing that
// link is the applying item's job; reporting it here too would count it twice.
func isLeftover(e *Env, d manifest.Decision, claimed map[string]bool) bool {
	if d.Applies || d.Overridden || claimed[e.Link.ExpandDst(d.Item.Dst)] {
		return false
	}
	return e.Link.IsLeftover(d.Item.Src, d.Item.Dst)
}

// claimedDsts is the set of destinations owned by the applying items.
func claimedDsts(e *Env, decisions []manifest.Decision) map[string]bool {
	claimed := map[string]bool{}
	for _, d := range decisions {
		if d.Applies {
			claimed[e.Link.ExpandDst(d.Item.Dst)] = true
		}
	}
	return claimed
}

// Action is what apply did, or would do, for one item.
type Action int

const (
	ActNone    Action = iota // already correct
	ActLink                  // created a new link
	ActRepoint               // replaced a link that pointed elsewhere
	ActBackup                // moved a real file aside, then linked
	ActPrune                 // removed a leftover or orphaned link
	ActSkip                  // item does not apply; nothing in place
	ActFailed
)

// ApplyStep is one line of an apply run.
type ApplyStep struct {
	Index  int           // manifest position; -1 for an orphaned link, which has no item
	Item   manifest.Item // for an orphan: only Src and Dst, as recorded
	Dst    string        // display form
	Action Action
	Reason string // ActPrune/ActSkip: why the item does not apply
	Target string // ActRepoint: the previous link target
	Backup string // ActBackup: absolute path the real file was moved to
	Err    error  // ActFailed
}

// ApplyReport is the result of an apply run, real or dry.
type ApplyReport struct {
	Machine   string
	RepoShort string
	DryRun    bool
	Stamp     string // shared backup suffix for this run
	Steps     []ApplyStep

	OK, Changed, Skipped, Pruned, Saved, Failed int
}

// Summary is the one-line tally, also what gets written to the event log.
func (r *ApplyReport) Summary() string {
	var b strings.Builder
	b.WriteString(itoa(r.OK) + " ok, " + itoa(r.Changed) + " changed, " + itoa(r.Skipped) + " skipped")
	if r.Pruned > 0 {
		b.WriteString(", " + itoa(r.Pruned) + " removed")
	}
	if r.Saved > 0 {
		b.WriteString(", " + itoa(r.Saved) + " backed up (*.bak-" + r.Stamp + ")")
	}
	if r.Failed > 0 {
		b.WriteString(", " + itoa(r.Failed) + " failed")
	}
	return b.String()
}

// Apply makes this machine's links match the manifest.
//
// One item failing does not stop the rest: the items are independent, and
// on a new machine it is better to end up with nine links and one clear
// error than with whatever happened to precede the failure. Failures are
// counted in the report; the returned error is reserved for problems that
// prevent the run altogether (an inconsistent manifest, or not knowing
// which machine this is).
//
// The identity check covers the dry run too. A dry run changes nothing, but
// its output is a plan, and a plan worked out for a guessed machine name is
// a list of links "to remove" that should not be removed — better to say
// why there is no plan than to print that one.
//
// A run has three passes:
//
//	orphans ─▶ remove recorded links whose item is gone   (orphans.go)
//	items   ─▶ link, repoint, back up, or prune leftovers (manifest order)
//	record  ─▶ note in state the links now in place       (not when dry)
func Apply(e *Env, dry bool) (*ApplyReport, error) {
	if err := e.RequireIdentity(); err != nil {
		return nil, err
	}
	decisions, err := e.Man.Select(e.Machine)
	if err != nil {
		return nil, err
	}
	r := &ApplyReport{
		Machine:   e.Machine,
		RepoShort: e.Link.ShortDst(e.Repo),
		DryRun:    dry,
		Stamp:     linker.Stamp(time.Now()),
	}
	claimed := claimedDsts(e, decisions)

	// Read once, before anything changes: both the orphan pass and the
	// record update at the end compare against the record as it was.
	rec := e.recordedLinks()
	pruneOrphans(e, rec, r)

	// applied collects the applying items whose link is in place after
	// this run, for the record (reconcileLinks).
	applied := map[string]string{}

	for i, d := range decisions {
		step := ApplyStep{Index: i, Item: d.Item, Dst: e.ShortDst(d.Item.Dst), Reason: d.Reason}

		if !d.Applies {
			r.Skipped++
			step.Action = ActSkip
			// A skipped item whose link is still in place was consumed here
			// once and is not any more. Left alone it would keep working —
			// a dropped shell layer would go on being sourced — so the
			// manifest would say one thing and the machine do another.
			if isLeftover(e, d, claimed) {
				step.Action = ActPrune
				r.Pruned++
				if !dry {
					if err := e.Link.Prune(d.Item.Src, d.Item.Dst); err != nil {
						step.Action, step.Err = ActFailed, err
						r.Failed++
					}
				}
			}
			r.Steps = append(r.Steps, step)
			continue
		}

		res, err := e.Link.Apply(d.Item.Src, d.Item.Dst, r.Stamp, dry)
		switch {
		case err != nil:
			step.Action, step.Err = ActFailed, err
			r.Failed++
		case !res.Changed:
			step.Action = ActNone
			r.OK++
		case res.State == linker.WrongLink:
			step.Action, step.Target = ActRepoint, res.Target
			r.Changed++
		case res.State == linker.Blocked:
			step.Action, step.Backup = ActBackup, res.Backup
			r.Changed++
			r.Saved++
		default:
			step.Action = ActLink
			r.Changed++
		}
		if step.Action != ActFailed {
			applied[e.Link.ExpandDst(d.Item.Dst)] = d.Item.Src
		}
		r.Steps = append(r.Steps, step)
	}

	if !dry {
		reconcileLinks(e, rec, applied)
		e.LogEvent("apply", r.Summary())
	}
	return r, nil
}

// UnlinkedGroup is a top-level repo entry holding files no item links.
type UnlinkedGroup struct {
	Name  string   // "ide/" for a directory, "bootstrap.sh" for a root file
	Files []string // repo-relative paths
}

// ownFiles are the repo's own files rather than config: the manifest, the
// heartbeat directory (sync writes it and nothing links it; see
// heartbeat.go) and git's own housekeeping. They are tracked but nobody
// would link them, so they are left out of the "recorded but unlinked"
// accounting. A root README or LICENSE is treated the same way (see
// isRepoDoc).
//
// cfgsync's source is not among them: it lives in its own repository, and
// the config repo holds only config.
var ownFiles = []string{manifest.FileName, HeartbeatDir + "/", ".gitignore", ".gitattributes"}

// isOwnFile matches f against ownFiles — an entry ending in "/" covers the
// directory's contents, any other entry only that exact path, so a config
// file such as .gitignore_global at the root is not mistaken for git's own
// .gitignore — and against isRepoDoc.
func isOwnFile(f string) bool {
	for _, own := range ownFiles {
		if f == own || (strings.HasSuffix(own, "/") && strings.HasPrefix(f, own)) {
			return true
		}
	}
	return isRepoDoc(f)
}

// isRepoDoc reports a root-level README or LICENSE, in any of the usual
// spellings (README.md, Readme, LICENSE.txt). Only at the root: a README
// inside a config directory belongs to that config.
func isRepoDoc(f string) bool {
	if strings.Contains(f, "/") {
		return false
	}
	up := strings.ToUpper(f)
	return strings.HasPrefix(up, "README") || strings.HasPrefix(up, "LICENSE")
}

// Unlinked lists what the repo records but no item consumes, grouped by
// top-level directory. This is the "sum of things" view: IDE exports and
// archives live here on purpose, but a config file showing up in this list
// is usually one that was committed and never wired into the manifest.
func Unlinked(e *Env) ([]UnlinkedGroup, error) {
	files, err := (gitx.Repo{Dir: e.Repo}).TrackedFiles()
	if err != nil {
		return nil, err
	}
	groups := map[string][]string{}
	for _, f := range files {
		if isOwnFile(f) || linkedByAnyItem(e.Man, f) {
			continue
		}
		top, _, nested := strings.Cut(f, "/")
		if nested {
			top += "/"
		}
		groups[top] = append(groups[top], f)
	}
	out := make([]UnlinkedGroup, 0, len(groups))
	for name, fs := range groups {
		out = append(out, UnlinkedGroup{Name: name, Files: fs})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// linkedByAnyItem reports whether f is an item's src or lies under one.
// Every item counts, not just this machine's: the question is whether the
// manifest knows about the file at all.
func linkedByAnyItem(m *manifest.Manifest, f string) bool {
	for _, it := range m.Items {
		if f == it.Src || strings.HasPrefix(f, strings.TrimSuffix(it.Src, "/")+"/") {
			return true
		}
	}
	return false
}

// MatrixRow is one item evaluated against every machine in the manifest.
type MatrixRow struct {
	Index int
	Item  manifest.Item
	Dst   string
	Cells []MatrixCell // parallel to Matrix.Machines
}

// MatrixCell says whether one machine consumes one item.
type MatrixCell struct {
	Applies bool
	Reason  string
}

// MatrixReport is the machines × items grid.
type MatrixReport struct {
	Machines []string // sorted; this machine is included even if unlisted
	This     string
	Rows     []MatrixRow
}

// Matrix evaluates the selection rules for every machine at once. It uses
// only the manifest — no filesystem — so it is equally valid for machines
// that are not this one, which is the point: deciding what another machine
// should take before sitting down at it.
func Matrix(e *Env) (*MatrixReport, error) {
	names := make([]string, 0, len(e.Man.Machines)+1)
	for n := range e.Man.Machines {
		names = append(names, n)
	}
	if _, ok := e.Man.Machines[e.Machine]; !ok {
		names = append(names, e.Machine) // show what an undescribed machine gets
	}
	sort.Strings(names)

	m := &MatrixReport{Machines: names, This: e.Machine}
	for i, it := range e.Man.Items {
		m.Rows = append(m.Rows, MatrixRow{Index: i, Item: it, Dst: e.ShortDst(it.Dst), Cells: make([]MatrixCell, len(names))})
	}
	for col, name := range names {
		decisions, err := e.Man.Select(name)
		if err != nil {
			return nil, serr.Wrap(err, "manifest is inconsistent for a machine", "machine", name)
		}
		for i, d := range decisions {
			m.Rows[i].Cells[col] = MatrixCell{Applies: d.Applies, Reason: d.Reason}
		}
	}
	return m, nil
}

// GitSummary is the repo's sync state in a few words: "clean, up to date",
// "3 uncommitted, 2 behind". Shared so both front ends phrase it alike.
func GitSummary(info gitx.Info) string {
	var parts []string
	if n := len(info.Dirty); n > 0 {
		parts = append(parts, itoa(n)+" uncommitted")
	} else {
		parts = append(parts, "clean")
	}
	switch {
	case !info.HasUpstream:
		parts = append(parts, "no upstream")
	case info.Ahead == 0 && info.Behind == 0:
		parts = append(parts, "up to date")
	default:
		if info.Behind > 0 {
			parts = append(parts, itoa(info.Behind)+" behind")
		}
		if info.Ahead > 0 {
			parts = append(parts, itoa(info.Ahead)+" ahead")
		}
	}
	return strings.Join(parts, ", ")
}

// Describe renders an error for a person. serr keeps the wrapping messages
// and key/values as fields beside the root error rather than in Error(), so
// they are gathered here; the location/function fields it also records are
// for logs and would only be noise in front of a user.
//
// Each key's values are de-duplicated, outermost first. Wrapping levels
// often repeat a field — every layer of the state database's open names its
// path — and serr's FieldsMap joins them all, so one failure used to print
// "path=/x - /x - /x - /x". The values are taken from FieldsMapOfSliceOfAny,
// one per wrap level, rather than by splitting FieldsMap's joined string,
// which would break a value that itself contains " - ". Distinct values
// are kept, in the same outer-to-inner order FieldsMap uses.
func Describe(err error) string {
	var se *serr.SErr
	if !errors.As(err, &se) {
		return err.Error()
	}
	fields := map[string]string{}
	for k, vals := range se.FieldsMapOfSliceOfAny() {
		var uniq []string
		for _, v := range vals {
			if s := fmt.Sprint(v); s != "" && !slices.Contains(uniq, s) {
				uniq = append(uniq, s)
			}
		}
		fields[k] = strings.Join(uniq, " - ")
	}
	msg := err.Error()
	if m := fields["msg"]; m != "" {
		msg = m + ": " + msg
	}
	var extra []string
	for k, v := range fields {
		switch k {
		case "msg", "location", "function", "error":
		default:
			if v != "" {
				extra = append(extra, k+"="+v)
			}
		}
	}
	sort.Strings(extra) // map order is random; keep output stable
	if len(extra) > 0 {
		msg += " (" + strings.Join(extra, ", ") + ")"
	}
	return msg
}

func itoa(n int) string { return strconv.Itoa(n) }
