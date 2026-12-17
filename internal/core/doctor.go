package core

import (
	"fmt"
	"maps"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/rohanthewiz/cfgsync/internal/gitx"
	"github.com/rohanthewiz/cfgsync/internal/manifest"
	"github.com/rohanthewiz/cfgsync/internal/state"
	"github.com/rohanthewiz/cfgsync/internal/version"
)

// Doctor runs the health checks: a list of the things that, in this repo's
// short history, have actually gone wrong or nearly gone wrong, each phrased
// as a question with a pass/fail answer and — when it fails — the fix.
//
// The checks read; none changes anything. They are cheap: a few git calls,
// stats, the heartbeat files, and the build stamp of the cfgsync on PATH.

// CheckLevel orders results from fine to broken.
type CheckLevel int

const (
	CheckOK   CheckLevel = iota
	CheckInfo            // worth knowing, nothing wrong
	CheckWarn            // will cause trouble eventually
	CheckFail            // causing trouble now
)

func (l CheckLevel) String() string { return [...]string{"ok", "info", "warn", "fail"}[l] }

// Check is one result.
type Check struct {
	Area   string // a CheckAreas key: "machine", "links", "manifest", "git", "remote", "fleet", "install"
	Name   string // the question, phrased so that OK is "yes"
	Level  CheckLevel
	Detail string // what was found
	Fix    string // what to do; empty when Level is OK
}

// CheckArea is one group of checks, in the order front ends show them.
type CheckArea struct{ Key, Title string }

// CheckAreas lists every Check.Area, in display order, with its heading.
// Shared so the Health page and `cfgsync doctor` group alike.
var CheckAreas = []CheckArea{
	{"machine", "This machine"}, {"links", "Links"}, {"manifest", "Manifest"}, {"git", "Repository"},
	{"remote", "Remote"}, {"fleet", "Other machines"}, {"install", "Installation"},
}

// Doctor runs every check, as the web app's Health page shows them. r is
// the status report the caller already has, so the links are not inspected
// twice.
func Doctor(e *Env, r *StatusReport) []Check { return runChecks(e, r, true) }

// DoctorCLI is Doctor for `cfgsync doctor`. The difference is one check:
// "this running server is the cfgsync on PATH" compares the binary running
// the checks with PATH's, which means something only when the binary
// running them is `cfgsync serve`. From the CLI it is the command just
// typed, so the check would report on the wrong thing.
func DoctorCLI(e *Env, r *StatusReport) []Check { return runChecks(e, r, false) }

func runChecks(e *Env, r *StatusReport, serving bool) []Check {
	git := gitx.Repo{Dir: e.Repo}
	var out []Check
	add := func(c Check) { out = append(out, c) }

	// ── machine ──
	if r.Known {
		add(Check{Area: "machine", Name: "This machine is described in the manifest",
			Detail: fmt.Sprintf("%s, tags %s", r.Machine, joinOr(r.Tags, "none"))})
	} else {
		add(Check{Area: "machine", Name: "This machine is described in the manifest", Level: CheckWarn,
			Detail: r.Machine + " has no [machines] entry, so only untagged items apply",
			Fix:    "Register it (cfgsync machine --tags …, or the Machines page), or claim a placeholder entry (cfgsync machine --claim <entry>)"})
	}
	// Two checks, because they fail differently. State being unavailable
	// costs the log and the preferences, which is an inconvenience. Not
	// knowing the machine's name stops apply and sync (RequireIdentity),
	// which is a failure — and it can happen with state available, when
	// only the read of the name failed.
	if e.St == nil {
		// Open always records why state is missing, but an Env built by
		// hand (Init's probe, tests) may not, so the cause is optional.
		why := "cause not recorded"
		if e.IdentityErr != nil {
			why = e.IdentityErr.Error()
		}
		add(Check{Area: "machine", Name: "Local state is available", Level: CheckWarn,
			Detail: "the state database could not be opened, so the log and the preferences are unavailable: " + why,
			Fix:    e.IdentityAdvice()})
	} else {
		add(Check{Area: "machine", Name: "Local state is available", Detail: e.Link.ShortDst(state.DefaultPath(e.Home))})
	}
	if e.IdentityErr != nil {
		add(Check{Area: "machine", Name: "This machine's name is known", Level: CheckFail,
			Detail: "a name set with `cfgsync machine` is kept in local state, which could not be read; " + r.Machine +
				" is the hostname, shown as a guess. Apply and sync are refused until the name is known",
			Fix: e.IdentityAdvice()})
	}

	// Two machines under one name (two Macs that share a hostname) share an
	// entry nobody chose to share, and only one of them can keep a heartbeat.
	if other := NameClash(e, e.Machine); other != nil {
		add(Check{Area: "machine", Name: "No other machine goes by this name", Level: CheckWarn,
			Detail: fmt.Sprintf("%s is another machine's heartbeat (hostname %s, last synced %s). Both machines take %s's items, "+
				"and this one's heartbeat is not written", HeartbeatPath(e.Machine), orUnknown(other.Hostname), Ago(other.Synced), e.Machine),
			Fix: "Give one of them a name of its own: cfgsync machine <name> --tags … on that machine"})
	} else if id := e.MachineID(); id != "" {
		add(Check{Area: "machine", Name: "No other machine goes by this name", Detail: "machine ID " + id})
	}

	// ── links ──
	// r.Pending already counts the orphaned links (recorded links whose item
	// left the manifest); they are leftovers in all but name, so the detail
	// counts them with the leftovers.
	pending, leftovers, srcMissing := r.Pending, len(r.Orphans), 0
	for _, it := range r.Items {
		switch it.Kind {
		case KindLeftover:
			leftovers++
		case KindSrcMissing:
			srcMissing++
		}
	}
	switch {
	case e.IdentityErr != nil:
		// The counts are under the hostname, a guess, and the fix this
		// check would give ("Apply") is refused until the name is known. The
		// failing "This machine's name is known" check above carries the
		// fix; this one only says why it has no answer of its own.
		add(Check{Area: "links", Name: "Every link is in place", Level: CheckInfo,
			Detail: "not known: which items apply depends on this machine's name, which could not be read"})
	case pending == 0:
		add(Check{Area: "links", Name: "Every link is in place", Detail: fmt.Sprintf("%d item(s) apply here", applying(r))})
	default:
		add(Check{Area: "links", Name: "Every link is in place", Level: CheckWarn,
			Detail: fmt.Sprintf("%d item(s) need attention (%d leftover)", pending, leftovers),
			Fix:    "Apply (cfgsync apply; the plan is on the dashboard)"})
	}
	if srcMissing > 0 {
		add(Check{Area: "links", Name: "Every item's repo path exists", Level: CheckFail,
			Detail: fmt.Sprintf("%d item(s) name a path the repo does not have", srcMissing),
			Fix:    "Fix the src on the item, or restore the file (it may be uncommitted on another machine)"})
	}
	if baks := ApplyBackups(e); len(baks) > 0 {
		add(Check{Area: "links", Name: "No backups left beside links", Level: CheckInfo,
			Detail: fmt.Sprintf("%d *.bak-<stamp> file(s) from earlier applies: %s", len(baks), strings.Join(baks, ", ")),
			Fix:    "Delete them once you are sure the links replaced them correctly"})
	}

	// ── manifest ──
	out = append(out, manifestChecks(e)...)

	// ── git ──
	info := r.Git
	if email := git.UserEmail(); email == "" {
		add(Check{Area: "git", Name: "Commits here have an author email", Level: CheckFail,
			Detail: "git config user.email is empty for this repo; with useConfigOnly set, git refuses to commit",
			Fix:    "Apply, so the identity file for this machine's tag is linked"})
	} else {
		add(Check{Area: "git", Name: "Commits here have an author email", Detail: email})
	}
	if git.RebaseInProgress() {
		add(Check{Area: "git", Name: "No rebase is stopped half-way", Level: CheckFail,
			Detail: "a pull --rebase stopped; conflicted: " + joinOr(git.Conflicts(), "none listed"),
			Fix:    "Resolve in an editor and `git rebase --continue`, or abort it (`git rebase --abort`, or from the Git page)"})
	}
	if !info.HasUpstream {
		add(Check{Area: "git", Name: "The branch tracks a remote", Level: CheckWarn,
			Detail: "branch " + info.Branch + " has no upstream; sync will neither pull nor push",
			Fix:    "git branch -u origin/" + info.Branch})
	}
	if n := len(info.Dirty); n > 0 {
		add(Check{Area: "git", Name: "Nothing waiting to be committed", Level: CheckInfo,
			Detail: fmt.Sprintf("%d uncommitted change(s)", n), Fix: "Sync to publish them"})
	}
	if info.Ahead > 0 {
		add(Check{Area: "git", Name: "Nothing waiting to be pushed", Level: CheckInfo,
			Detail: fmt.Sprintf("%d commit(s) not pushed", info.Ahead), Fix: "Sync"})
	}

	// ── remote ──
	if info.HasUpstream {
		lf := git.LastFetch()
		age := time.Since(lf)
		switch {
		case lf.IsZero():
			add(Check{Area: "remote", Name: "The remote was checked recently", Level: CheckWarn,
				Detail: "never fetched", Fix: "Check the remote"})
		case age > 7*24*time.Hour:
			add(Check{Area: "remote", Name: "The remote was checked recently", Level: CheckWarn,
				Detail: "last fetch " + Ago(lf), Fix: "Check the remote — other machines may have pushed"})
		default:
			add(Check{Area: "remote", Name: "The remote was checked recently", Detail: "last fetch " + Ago(lf)})
		}
		if info.Behind > 0 {
			add(Check{Area: "remote", Name: "Up to date with the remote", Level: CheckWarn,
				Detail: fmt.Sprintf("%d commit(s) behind, as of the last fetch", info.Behind),
				Fix:    "Sync to pull and apply them"})
		}
	}
	if r.LastSync == nil {
		add(Check{Area: "remote", Name: "This machine has synced", Level: CheckInfo,
			Detail: "no sync recorded on this machine", Fix: "Sync"})
	} else if time.Since(r.LastSync.At) > 14*24*time.Hour {
		add(Check{Area: "remote", Name: "This machine has synced recently", Level: CheckWarn,
			Detail: "last sync " + Ago(r.LastSync.At), Fix: "Sync"})
	}

	// ── fleet ── the other machines, as their heartbeats report them.
	out = append(out, fleetChecks(e, time.Now())...)

	// ── install ──
	out = append(out, binaryChecks(e, serving)...)
	return out
}

// manifestChecks turns manifest.Lint's findings into two checks: tags no
// machine carries, and machine names nothing goes by. Both are warnings, not
// failures — the manifest loads and every machine applies it — because a
// selector that matches nothing is the quiet way a typo fails: the item
// applies nowhere, or reaches a machine it was meant to skip.
//
// A machine counts as known by its [machines] entry, its heartbeat, or by
// being this machine, since only/except match the name whether or not the
// machine is registered.
func manifestChecks(e *Env) []Check {
	known := []string{e.Machine}
	for _, f := range Fleet(e) { // [machines] entries and heartbeat files
		known = append(known, f.Name)
	}
	var tags, names []string
	for _, is := range e.Man.Lint(known) {
		if is.Key == "tags" {
			tags = append(tags, fmt.Sprintf("%s needs tag %q", is.Src, is.Value))
		} else {
			names = append(names, fmt.Sprintf("%s: %s %q", is.Src, is.Key, is.Value))
		}
	}
	// One sentence whether there is one finding or several.
	pl := func(n int, one, many string) string {
		if n == 1 {
			return one
		}
		return many
	}

	var out []Check
	const tagName, machName = "Every tag an item needs is on some machine", "Every machine an item names exists"
	if len(tags) > 0 {
		out = append(out, Check{Area: "manifest", Name: tagName, Level: CheckWarn,
			Detail: strings.Join(tags, "; ") + pl(len(tags), "; no machine carries it, so the item applies nowhere",
				"; no machine carries them, so those items apply nowhere"),
			Fix: "Correct the tag, or give a machine that tag (cfgsync machine --tags … on it)"})
	} else {
		out = append(out, Check{Area: "manifest", Name: tagName, Detail: "every item can apply somewhere"})
	}
	if len(names) > 0 {
		out = append(out, Check{Area: "manifest", Name: machName, Level: CheckWarn,
			Detail: strings.Join(names, "; ") + pl(len(names), "; nothing goes by that name", "; nothing goes by those names") +
				" (no [machines] entry, no heartbeat)",
			Fix: "Correct the name, or register that machine"})
	} else {
		out = append(out, Check{Area: "manifest", Name: machName, Detail: "every only/except names a known machine"})
	}
	return out
}

func applying(r *StatusReport) int {
	n := 0
	for _, it := range r.Items {
		if it.Kind != KindSkipped && it.Kind != KindLeftover {
			n++
		}
	}
	return n
}

func joinOr(ss []string, empty string) string {
	if len(ss) == 0 {
		return empty
	}
	return strings.Join(ss, ", ")
}

// ApplyBackups lists the *.bak-<stamp> files apply left beside this
// machine's destinations (real files that were in the way of a link), in
// display form. It reports, it does not offer to delete: deciding a backup
// is no longer needed is the user's call, and the Backups page that would
// have offered it is a declined feature (N-013).
func ApplyBackups(e *Env) []string {
	seen := map[string]bool{}
	var out []string
	for _, it := range e.Man.Items {
		matches, _ := filepath.Glob(e.Link.ExpandDst(it.Dst) + ".bak-*")
		for _, m := range matches {
			if !seen[m] {
				seen[m] = true
				out = append(out, e.Link.ShortDst(m))
			}
		}
	}
	return out
}

// binaryChecks compares this machine's cfgsync binaries — the one on PATH,
// which the CLI runs, and the one running this check, which is `cfgsync
// serve` — with each other and with the newest build any other machine
// reports in its heartbeat.
//
// A stale binary matters more than usual here: an old one fails to load a
// manifest that uses a key it does not know, so a key added from a machine
// on a newer cfgsync stops every machine that has not updated.
//
// The comparison is by stamped version (see internal/version), not by file
// time: cfgsync's sources are not in the config repo, so there is nothing
// local to compare a binary's age against. "Newest" means newest in use
// across the fleet, which is what can have written into the manifest.
//
// serving is false from the CLI, which leaves out the running-server check
// (see DoctorCLI).
func binaryChecks(e *Env, serving bool) []Check {
	// This machine's own heartbeat is left out: it records the binary that
	// last synced, which may since have been replaced by the one checked
	// below.
	var reported []version.Build
	reportedBy := map[string]string{} // version → a machine that runs it
	for _, f := range Fleet(e) {
		if !f.This && f.Beat != nil && f.Beat.Build.Known() {
			reported = append(reported, f.Beat.Build)
			reportedBy[f.Beat.Build.Version] = f.Name
		}
	}
	fleetNewest, haveFleet := version.Newest(reported...)

	var out []Check
	const onPathName = "The cfgsync on PATH is current"
	p, err := exec.LookPath("cfgsync")
	if err != nil {
		return append(out, Check{Area: "install", Name: onPathName, Level: CheckInfo,
			Detail: "cfgsync is not on PATH", Fix: version.InstallCmd})
	}
	onPath, err := version.Read(p)
	switch {
	case err != nil:
		out = append(out, Check{Area: "install", Name: onPathName, Level: CheckInfo,
			Detail: e.Link.ShortDst(p) + ": could not read its build (" + err.Error() + ")", Fix: version.InstallCmd})
	case haveFleet && version.Older(onPath, fleetNewest):
		out = append(out, Check{Area: "install", Name: onPathName, Level: CheckWarn,
			Detail: fmt.Sprintf("%s is %s, older than the %s %s runs; a manifest key that build knows would stop this one",
				e.Link.ShortDst(p), onPath.Short(), fleetNewest.Short(), reportedBy[fleetNewest.Version]),
			Fix: version.InstallCmd + ", then restart cfgsync serve"})
	case !onPath.Known():
		out = append(out, Check{Area: "install", Name: onPathName, Level: CheckInfo,
			Detail: e.Link.ShortDst(p) + " carries no version (built with go run, or with stamping off), so it cannot be compared",
			Fix:    version.InstallCmd})
	default:
		detail := e.Link.ShortDst(p) + ", " + onPath.Short()
		if !haveFleet {
			detail += " (no other machine has reported a version to compare with)"
		}
		out = append(out, Check{Area: "install", Name: onPathName, Detail: detail})
	}

	// The server keeps the binary it was started with, so after an update
	// it is the one that is out of date. Compared field by field rather
	// than by "is it older": a server started from a different checkout, or
	// with go run, is just as much "not what the CLI runs".
	if err == nil && serving {
		running := version.Current()
		const servingName = "This running server is the cfgsync on PATH"
		switch {
		case running == onPath:
			out = append(out, Check{Area: "install", Name: servingName, Detail: running.Short()})
		case !running.Known():
			out = append(out, Check{Area: "install", Name: servingName, Level: CheckInfo,
				Detail: "the server carries no version (started with go run?); PATH has " + onPath.Short()})
		default:
			// Which side to fix depends on which is older: restarting a
			// server that is newer than PATH would downgrade it.
			fix := "Restart cfgsync serve"
			if version.Older(onPath, running) {
				fix = "Update the cfgsync on PATH (" + version.InstallCmd + "); the server is the newer of the two"
			}
			out = append(out, Check{Area: "install", Name: servingName, Level: CheckWarn,
				Detail: "serving with " + running.Short() + "; PATH has " + onPath.Short(), Fix: fix})
		}
	}
	return out
}

// Ago renders a time relative to now, coarsely: "just now", "5 min ago",
// "3 h ago", "2 days ago". Shared so every page words freshness alike.
func Ago(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	d := time.Since(t)
	switch {
	case d < 0:
		return "just now"
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%d days ago", int(d.Hours()/24))
	}
}

// ── what-if ──────────────────────────────────────────────────────────────

// Simulate evaluates the manifest for a machine that does not exist (yet):
// "if I register the new laptop with tags personal,mac — what does it get?"
// It works on a copy, so the manifest is untouched, and it runs the real
// Select, so a destination tie the new machine would cause is reported
// exactly as apply on that machine would report it.
func Simulate(e *Env, name string, tags []string) ([]manifest.Decision, error) {
	if name == "" {
		name = "(what-if)"
	}
	trial := *e.Man
	trial.Machines = maps.Clone(e.Man.Machines)
	if trial.Machines == nil {
		trial.Machines = map[string]manifest.Machine{}
	}
	trial.Machines[name] = manifest.Machine{Tags: cleanList(tags)}
	return trial.Select(name)
}
