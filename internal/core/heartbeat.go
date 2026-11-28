package core

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/rohanthewiz/cfgsync/internal/gitx"
	"github.com/rohanthewiz/cfgsync/internal/version"
	"github.com/rohanthewiz/serr"
)

// Heartbeats: each machine's own report of itself, committed to the repo.
//
// The manifest says what every machine *should* have. Nothing in it says
// what any other machine actually has, when it last synced, or which cfgsync
// it runs — and the last one matters more than it looks: the manifest loader
// rejects unknown keys, so adding a key on one machine stops every machine
// still on an older binary, and until now there was no way to see which
// those were before adding it.
//
// So sync writes machines/<name>.json after apply and commits it:
//
//	machine A: sync ─▶ apply ─▶ machines/A.json ─commit─▶ push ─┐
//	                                                            ▼
//	machine B: sync ─▶ pull ─▶ reads machines/*.json ─▶ Machines page, Health
//
// Each machine writes only its own file, so two machines can never conflict
// over one.
//
// Commit noise is the cost, and the change gate below keeps it small: the
// file is rewritten only when something other than its timestamp changed,
// or when the timestamp is older than HeartbeatRefresh. A machine that syncs
// daily with nothing changing adds one commit a week. The price is that
// Synced is a lower bound — "synced at least this recently" — accurate to
// within HeartbeatRefresh, which is why a machine is only called stale at
// FleetStaleAfter, comfortably past it.

const (
	// HeartbeatDir holds one heartbeat file per machine, at the repo root.
	HeartbeatDir = "machines"

	// HeartbeatRefresh is how old a recorded timestamp may get before an
	// otherwise unchanged heartbeat is rewritten anyway.
	HeartbeatRefresh = 7 * 24 * time.Hour

	// FleetStaleAfter is when a machine's heartbeat counts as stale. Twice
	// the refresh interval: an unchanged machine that syncs every day can
	// legitimately show a timestamp up to HeartbeatRefresh old, so only a
	// gap past that says it has stopped syncing. Matches the 14 days after
	// which Doctor calls this machine's own last sync stale.
	FleetStaleAfter = 2 * HeartbeatRefresh

	// heartbeatFormat versions the file's layout. Readers ignore fields they
	// do not know (encoding/json's default), so additions do not need a
	// bump; a change of meaning does.
	heartbeatFormat = 1
)

// HeartbeatItem is one item as it stands on the reporting machine. Only
// items that apply there, and leftovers, are recorded: a skipped item has
// no state on that machine, and listing every one would only repeat the
// manifest.
type HeartbeatItem struct {
	Src   string `json:"src"`
	Dst   string `json:"dst"`   // display form, ~/...
	State string `json:"state"` // see kindName
}

// Heartbeat is the content of machines/<name>.json.
type Heartbeat struct {
	Format   int    `json:"format"`
	Machine  string `json:"machine"`   // the name it goes by, and the file's name
	Hostname string `json:"hostname"`  // `hostname -s`, which may differ from Machine
	NameFrom string `json:"name_from"` // Env.MachineSource
	// MachineID tells apart two machines that go by the same name (see
	// machineid.go). Empty in files written before IDs existed, and on a
	// machine that has none; either way it then proves nothing.
	MachineID string `json:"machine_id,omitempty"`
	// InManifest is false for a machine with no [machines] entry. Its
	// heartbeat is how its real hostname reaches the other machines, which
	// is what an entry written in advance (workmac) needs to be claimed by.
	InManifest bool            `json:"in_manifest"`
	Tags       []string        `json:"tags"`
	Synced     time.Time       `json:"synced"` // see the package note: a lower bound
	Build      version.Build   `json:"build"`  // the cfgsync that wrote the file
	Items      []HeartbeatItem `json:"items"`
}

// Counts tallies the recorded items by state, for one-line summaries.
func (h *Heartbeat) Counts() (ok, attention int) {
	for _, it := range h.Items {
		if it.State == kindName(KindOK) {
			ok++
		} else {
			attention++
		}
	}
	return ok, attention
}

// kindName is a Kind as written to a heartbeat. Words rather than Marker's
// two-character codes or the iota values: the file is read by other
// machines, possibly on other cfgsync versions, and by people.
func kindName(k Kind) string {
	return [...]string{"ok", "missing", "wrong-link", "blocked", "src-missing", "skipped", "leftover"}[k]
}

// HeartbeatPath is the repo-relative path of a machine's heartbeat.
func HeartbeatPath(machine string) string {
	return HeartbeatDir + "/" + machine + ".json"
}

// buildHeartbeat describes this machine as it is now. It inspects the links
// afresh rather than reading apply's report, so it records what is actually
// at each destination — including an item apply failed on.
func buildHeartbeat(e *Env, now time.Time) (*Heartbeat, error) {
	items, err := ItemStatuses(e, e.Machine)
	if err != nil {
		return nil, err
	}
	host, _ := os.Hostname()
	host, _, _ = strings.Cut(host, ".") // as MachineName does
	mach, known := e.Man.Machines[e.Machine]

	h := &Heartbeat{
		Format: heartbeatFormat, Machine: e.Machine, Hostname: host, NameFrom: e.MachineSource, MachineID: e.MachineID(),
		InManifest: known, Tags: mach.Tags, Synced: now.UTC().Truncate(time.Second),
		Build: version.Current(), Items: []HeartbeatItem{},
	}
	if h.Tags == nil {
		h.Tags = []string{} // "tags": [] rather than null, for anyone reading the file
	}
	for _, it := range items {
		if it.Kind == KindSkipped {
			continue
		}
		h.Items = append(h.Items, HeartbeatItem{Src: it.Item.Src, Dst: it.Dst, State: kindName(it.Kind)})
	}
	return h, nil
}

// encodeHeartbeat is the file's bytes: indented, so a diff of it in `git
// log -p` reads line by line, with a trailing newline.
func encodeHeartbeat(h *Heartbeat) ([]byte, error) {
	out, err := json.MarshalIndent(h, "", "  ")
	if err != nil {
		return nil, serr.Wrap(err, "could not encode heartbeat")
	}
	return append(out, '\n'), nil
}

// heartbeatChanged is the change gate. It compares the two records with
// their timestamps blanked, so a sync that changed nothing does not count
// as a change — except when the recorded timestamp has grown older than
// HeartbeatRefresh, which is the "still alive" rewrite.
//
// Anything wrong with the old file (missing, unparseable, from another
// format) counts as changed: rewriting it is the repair.
func heartbeatChanged(old []byte, next *Heartbeat) bool {
	var prev Heartbeat
	if len(old) == 0 || json.Unmarshal(old, &prev) != nil || prev.Format != next.Format {
		return true
	}
	if next.Synced.Sub(prev.Synced) >= HeartbeatRefresh {
		return true
	}
	// Re-encode the old record rather than comparing raw bytes: a file
	// reformatted by hand, or written by a version that omitted an empty
	// field, should not count as a change by itself.
	a, b := prev, *next
	a.Synced, b.Synced = time.Time{}, time.Time{}
	ea, err1 := encodeHeartbeat(&a)
	eb, err2 := encodeHeartbeat(&b)
	return err1 != nil || err2 != nil || !bytes.Equal(ea, eb)
}

// validMachineFileName reports whether a machine name can be a file name
// inside HeartbeatDir. Manifest keys are free-form TOML strings, so a name
// with a slash (or "..") would otherwise write outside the directory.
func validMachineFileName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, `/\`) && !strings.ContainsRune(name, 0)
}

// readHeartbeat reads machines/<name>.json. A missing file is (nil, nil).
func readHeartbeat(e *Env, name string) (*Heartbeat, error) {
	if !validMachineFileName(name) {
		return nil, nil
	}
	data, err := os.ReadFile(filepath.Join(e.Repo, filepath.FromSlash(HeartbeatPath(name))))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var h Heartbeat
	if err := json.Unmarshal(data, &h); err != nil {
		return nil, err
	}
	return &h, nil
}

// NameClash is the heartbeat another machine left under name: the file
// machines/<name>.json, when it carries a machine ID that is not this
// machine's. nil means no clash is known — no file, an unreadable one, one
// without an ID, or no ID here to compare with. "Cannot tell" is never
// reported as a clash: the checks built on this refuse things, and a false
// refusal would be worse than the silence it replaces.
func NameClash(e *Env, name string) *Heartbeat {
	h, err := readHeartbeat(e, name)
	if err != nil || h == nil || h.MachineID == "" {
		return nil
	}
	if mine := e.MachineID(); mine == "" || mine == h.MachineID {
		return nil
	}
	return h
}

// ErrNameTaken is wrapped by every refusal caused by a NameClash.
var ErrNameTaken = errors.New("another machine goes by this name")

// NameTakenError words a clash for the person at this machine: who else is
// using the name, and how to get out of it. The last sentence covers the
// one innocent way to get here — this machine itself, before its state was
// reset on a platform without a stable identifier.
func NameTakenError(name string, other *Heartbeat) error {
	return fmt.Errorf("%w: %q already reports from another machine (hostname %s, last synced %s). "+
		"Give this machine a name of its own: `cfgsync machine <name> --tags …`. "+
		"If that heartbeat is really this machine's, from before its local state was reset, delete %s and sync again",
		ErrNameTaken, name, orUnknown(other.Hostname), Ago(other.Synced), HeartbeatPath(name))
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}

// writeHeartbeat writes this machine's heartbeat if the gate lets it, and
// reports whether it did.
//
// It refuses to overwrite another machine's heartbeat (NameClash): that
// file is the other machine's only report, and two machines rewriting one
// file would make each sync undo the other's — or conflict on it. The sync
// carries on without a heartbeat and says why.
func writeHeartbeat(e *Env, now time.Time) (changed bool, err error) {
	if !validMachineFileName(e.Machine) {
		return false, serr.New("machine name cannot be used as a file name", "machine", e.Machine)
	}
	if other := NameClash(e, e.Machine); other != nil {
		return false, NameTakenError(e.Machine, other)
	}
	next, err := buildHeartbeat(e, now)
	if err != nil {
		return false, err
	}
	path := filepath.Join(e.Repo, filepath.FromSlash(HeartbeatPath(e.Machine)))
	old, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, serr.Wrap(err, "could not read heartbeat", "path", path)
	}
	if !heartbeatChanged(old, next) {
		return false, nil
	}
	data, err := encodeHeartbeat(next)
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, serr.Wrap(err, "could not create heartbeat directory", "path", filepath.Dir(path))
	}
	// Write to a temp file and rename, so a reader on this machine (the web
	// app's Machines page) never sees half a file.
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return false, serr.Wrap(err, "could not write heartbeat", "path", tmp)
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return false, serr.Wrap(err, "could not write heartbeat", "path", path)
	}
	return true, nil
}

// commitHeartbeat is sync's heartbeat step: write the file if it changed,
// then commit it — that path only — as "heartbeat: <machine>". note says
// what happened, in words fit for the step list.
//
// A file that is unchanged by the gate but differs from HEAD (written by a
// run whose commit failed, say) is committed too: the gate decides whether
// the record is worth rewriting, git decides whether there is anything to
// commit.
func commitHeartbeat(e *Env, git gitx.Repo, now time.Time) (committed bool, note string, err error) {
	rel := HeartbeatPath(e.Machine)
	wrote, err := writeHeartbeat(e, now)
	if err != nil {
		return false, "", err
	}
	if !wrote {
		if diff, _ := git.Diff(rel); diff == "" && git.IsTracked(rel) {
			return false, "unchanged; " + rel + " is rewritten weekly when nothing else changes", nil
		}
	}
	if err := git.CommitPaths("heartbeat: "+e.Machine, rel); err != nil {
		return false, "", err
	}
	return true, rel + " updated", nil
}

// ── reading the fleet ────────────────────────────────────────────────────

// FleetMachine is one machine as the fleet view shows it: every manifest
// entry, plus every heartbeat file, matched up by name.
type FleetMachine struct {
	Name       string
	InManifest bool       // has a [machines] entry
	This       bool       // is the machine reading
	Beat       *Heartbeat // nil: no heartbeat file
	Err        string     // the file exists but could not be read

	// Behind is true when the recorded build is known to be older than
	// Newest, the newest build seen anywhere in the fleet (this binary
	// included). Newest, not "the latest release": a release nobody runs
	// yet cannot have written anything into the manifest, while a build on
	// any machine can. A build without a usable version is never Behind —
	// see version.Older.
	Behind bool
	Newest version.Build
}

// Stale reports a heartbeat older than FleetStaleAfter.
func (f FleetMachine) Stale(now time.Time) bool {
	return f.Beat != nil && now.Sub(f.Beat.Synced) > FleetStaleAfter
}

// Fleet reads every heartbeat in the repo and matches them to the
// manifest's machines, sorted by name. It reads the working tree, so it
// shows what this machine last pulled; it never fetches.
//
// A file that cannot be read is reported on its machine's row rather than
// returned as an error: one bad file must not hide the rest of the fleet.
func Fleet(e *Env) []FleetMachine {
	byName := map[string]*FleetMachine{}
	get := func(name string) *FleetMachine {
		if f, ok := byName[name]; ok {
			return f
		}
		_, known := e.Man.Machines[name]
		f := &FleetMachine{Name: name, InManifest: known, This: name == e.Machine}
		byName[name] = f
		return f
	}
	for name := range e.Man.Machines {
		get(name)
	}

	files, _ := filepath.Glob(filepath.Join(e.Repo, HeartbeatDir, "*.json"))
	for _, p := range files {
		f := get(strings.TrimSuffix(filepath.Base(p), ".json"))
		data, err := os.ReadFile(p)
		if err != nil {
			f.Err = "could not read: " + err.Error()
			continue
		}
		var h Heartbeat
		if err := json.Unmarshal(data, &h); err != nil {
			f.Err = "not valid JSON: " + err.Error()
			continue
		}
		f.Beat = &h
	}

	// Two passes, because "behind" is relative: the newest build is only
	// known once every file has been read. The running binary counts too —
	// it is what is editing the manifest right now.
	builds := []version.Build{version.Current()}
	for _, f := range byName {
		if f.Beat != nil {
			builds = append(builds, f.Beat.Build)
		}
	}
	newest, _ := version.Newest(builds...)

	out := make([]FleetMachine, 0, len(byName))
	for _, f := range byName {
		f.Newest = newest
		f.Behind = f.Beat != nil && version.Older(f.Beat.Build, newest)
		out = append(out, *f)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// BuildNote words a fleet row's binary for display: "v0.3.0, current",
// "v0.2.1, behind v0.3.0", "unknown version".
func (f FleetMachine) BuildNote() string {
	if f.Beat == nil {
		return ""
	}
	b := f.Beat.Build
	switch {
	case !b.Known():
		// Kept short: it fills a column in `cfgsync machine`. Health's
		// check says why the version is unknown.
		return "unknown version"
	case f.Behind:
		return b.Short() + ", behind " + f.Newest.Short()
	default:
		return b.Short() + ", current"
	}
}

// earlierNames finds heartbeat files left under a name a machine no longer
// uses, keyed by file name, valued with the name it goes by now. A machine
// renamed in the manifest starts writing machines/<new>.json, but nothing
// removes machines/<old>.json on the other clones, and the old file would
// otherwise read as a machine reporting without a manifest entry.
//
// Same machine ID, different names: the file synced most recently is the
// current one. A file with this machine's own ID is an earlier name of this
// machine even before this machine's new file exists.
func earlierNames(fleet []FleetMachine, mine, me string) map[string]string {
	newest := map[string]FleetMachine{} // machine ID → its most recent file
	for _, f := range fleet {
		if f.Beat == nil || f.Beat.MachineID == "" {
			continue
		}
		if cur, ok := newest[f.Beat.MachineID]; !ok || f.Beat.Synced.After(cur.Beat.Synced) {
			newest[f.Beat.MachineID] = f
		}
	}
	out := map[string]string{}
	for _, f := range fleet {
		if f.This || f.Beat == nil || f.Beat.MachineID == "" {
			continue
		}
		id := f.Beat.MachineID
		switch {
		case id == mine:
			out[f.Name] = me
		case newest[id].Name != f.Name:
			out[f.Name] = newest[id].Name
		}
	}
	return out
}

// fleetChecks are Doctor's view of the fleet. This machine is left out:
// its own sync and binary have sharper checks of their own (the remote and
// install areas), which read the live state rather than a report of it.
func fleetChecks(e *Env, now time.Time) []Check {
	var silent, stale, old, unknownBuild, unlisted, broken, earlier []string
	others := 0
	fleet := Fleet(e)
	former := earlierNames(fleet, e.MachineID(), e.Machine)
	for _, f := range fleet {
		if !f.This {
			others++
		}
		switch {
		case f.This:
			continue
		case f.Err != "":
			broken = append(broken, HeartbeatPath(f.Name)+": "+f.Err)
			continue
		case f.Beat == nil:
			silent = append(silent, f.Name)
			continue
		case former[f.Name] != "":
			// Not a machine at all, so none of the checks below apply:
			// reporting it as unlisted or stale would send the person
			// looking for a machine that does not exist.
			earlier = append(earlier, fmt.Sprintf("%s (now %s)", HeartbeatPath(f.Name), former[f.Name]))
			continue
		}
		if !f.InManifest {
			unlisted = append(unlisted, fmt.Sprintf("%s (hostname %s)", f.Name, f.Beat.Hostname))
		}
		if f.Stale(now) {
			stale = append(stale, f.Name+", "+Ago(f.Beat.Synced))
		}
		switch {
		case !f.Beat.Build.Known():
			unknownBuild = append(unknownBuild, f.Name)
		case f.Behind:
			old = append(old, fmt.Sprintf("%s (%s)", f.Name, f.BuildNote()))
		}
	}

	var out []Check
	add := func(c Check) { out = append(out, c) }
	if len(earlier) > 0 {
		add(Check{Area: "fleet", Name: "Every heartbeat is under a machine's current name", Level: CheckInfo,
			Detail: strings.Join(earlier, "; ") + ": left behind when a machine was renamed; its newer heartbeat carries the same machine ID",
			Fix:    "Delete the old file (git rm it) and sync"})
	}
	if len(broken) > 0 {
		add(Check{Area: "fleet", Name: "Every heartbeat file can be read", Level: CheckWarn,
			Detail: strings.Join(broken, "; "),
			Fix:    "That machine's next sync rewrites its file; or fix or delete it by hand"})
	}
	if len(silent) > 0 {
		add(Check{Area: "fleet", Name: "Every machine has reported in", Level: CheckInfo,
			Detail: "no heartbeat yet from " + strings.Join(silent, ", "),
			Fix:    "A machine reports on its first sync with a current cfgsync (" + version.InstallCmd + " there)"})
	}
	if len(stale) > 0 {
		add(Check{Area: "fleet", Name: "Every machine has synced recently", Level: CheckWarn,
			Detail: "last heartbeat: " + strings.Join(stale, "; "),
			Fix:    "Sync on those machines — they have not seen what was pushed since"})
	}
	switch {
	case len(old) > 0:
		add(Check{Area: "fleet", Name: "Every machine runs a current cfgsync", Level: CheckWarn,
			Detail: strings.Join(old, "; ") + ". A manifest key newer than a machine's build stops cfgsync there",
			Fix:    version.InstallCmd + " on those machines before adding a manifest key"})
	case len(unknownBuild) > 0:
		add(Check{Area: "fleet", Name: "Every machine runs a current cfgsync", Level: CheckInfo,
			Detail: "cannot tell for " + strings.Join(unknownBuild, ", ") + ": its build carries no version (go run, or stamping turned off)",
			Fix:    "Install there with " + version.InstallCmd})
	}
	if len(unlisted) > 0 {
		add(Check{Area: "fleet", Name: "Every reporting machine is in the manifest", Level: CheckInfo,
			Detail: strings.Join(unlisted, "; ") + " reported but has no [machines] entry, so it gets only untagged items",
			Fix:    "On that machine: cfgsync machine --claim <placeholder>, or --tags …"})
	}
	// Only problems are listed above. When there are none, say so once, so
	// a healthy fleet reads as checked rather than as not looked at.
	if len(out) == 0 && others > 0 {
		add(Check{Area: "fleet", Name: "The other machines are reporting in",
			Detail: fmt.Sprintf("%d machine(s): each synced in the last %d days on a current cfgsync",
				others, int(FleetStaleAfter.Hours()/24))})
	}
	return out
}
