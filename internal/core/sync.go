package core

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/rohanthewiz/cfgsync/internal/gitx"
	"github.com/rohanthewiz/cfgsync/internal/manifest"
	"github.com/rohanthewiz/serr"
)

// Sync is the whole round trip in one step:
//
//	preflight ──▶ local edits ──stage──▶ secrets check ──commit──▶ unpushed check
//	     ──▶ pull --rebase ──▶ apply ──▶ heartbeat ──▶ push
//	              │
//	              └─ conflict ──▶ rebase --abort (local commit kept) ──▶ stop
//
// Preflight comes first because every later step assumes an ordinary repo: on
// a branch, with nothing stopped half-way. Staging is the step that makes the
// assumption dangerous — see SyncBlockers.
//
// Commit comes before pull so the rebase replays a real commit instead of
// juggling a dirty tree through an autostash, where a conflict is harder to
// read and to recover from. Apply comes after pull because the pull may have
// changed the manifest — new items from another machine get linked in the
// same run that fetched them. Push is last so nothing is published until the
// local side is known to be consistent.
//
// It lived in the CLI until the web app needed it too. Both front ends now
// call this one function and differ only in how they show its progress:
// the CLI prints (and asks y/N through Confirm), the browser streams the
// git output and draws the phases as a step list. That is the package rule
// (see env.go) applied to sync: what happens, and in what order, is decided
// here and nowhere else.

// SyncPhase names a step, for front ends that show progress.
type SyncPhase string

const (
	PhaseCommit SyncPhase = "commit" // stage, scan what is staged, commit
	PhaseCheck  SyncPhase = "check"  // scan commits made by hand and not yet pushed
	PhasePull   SyncPhase = "pull"
	PhaseApply  SyncPhase = "apply"
	// PhaseHeartbeat records this machine's state in machines/<name>.json and
	// commits it when it changed (see heartbeat.go). It sits between apply
	// and push because what it records is apply's outcome, and the push is
	// what lets the other machines see it.
	PhaseHeartbeat SyncPhase = "heartbeat"
	PhasePush      SyncPhase = "push"
)

// SyncPhases is the order the phases run in.
var SyncPhases = []SyncPhase{PhaseCommit, PhaseCheck, PhasePull, PhaseApply, PhaseHeartbeat, PhasePush}

// PhaseState is where a phase stands.
type PhaseState string

const (
	PhaseRunning PhaseState = "running"
	PhaseDone    PhaseState = "done"
	PhaseSkipped PhaseState = "skipped"
	PhaseFailed  PhaseState = "failed"
)

// SyncOptions are the caller's choices.
type SyncOptions struct {
	Message      string // commit message for local edits; "" = DefaultSyncMessage
	AllowSecrets bool   // continue past secrets-check hits (logged as an event)

	// KeepConflict leaves a rebase that stopped at a conflict in place, for
	// resolving where it stands, instead of aborting it. Off by default: the
	// files in conflict are live config (see Sync's pull step).
	KeepConflict bool

	// GitOut receives the output of the git commands that talk to the user
	// (add, commit, pull, push); nil leaves them on the terminal. Ctx bounds
	// them. See gitx.Repo for what each mode means.
	GitOut io.Writer
	Ctx    context.Context
}

// SyncHooks let a front end watch, and in one place steer, a sync. Every
// hook is optional.
type SyncHooks struct {
	// Confirm is asked, with the `git status --porcelain` lines, before local
	// edits are committed. Returning false stops the sync with
	// ErrSyncDeclined, nothing staged. The CLI asks y/N here; the browser
	// leaves it nil because its sync page listed the files before the button
	// that started the run.
	Confirm func(dirty []string) bool

	// Phase reports each step starting and ending. note says why a phase
	// was skipped or failed, in words fit for showing.
	Phase func(p SyncPhase, s PhaseState, note string)

	// Secrets receives the hits whenever the check finds any — before the
	// sync stops, or before it continues because AllowSecrets is set.
	// unpushed distinguishes commits already made from what is being staged,
	// because the advice differs: an unpushed commit has to be rewritten.
	Secrets func(unpushed bool, hits []SecretHit, allowed bool)

	// Applied receives apply's report.
	Applied func(r *ApplyReport)
}

// SyncResult is what a sync did, as far as it got.
type SyncResult struct {
	Branch    string
	Committed bool
	Message   string // the commit message used, when Committed
	Pulled    bool
	Apply     *ApplyReport
	Pushed    int
	Heartbeat bool        // a heartbeat commit was made (and counted in Pushed when pushed)
	Hits      []SecretHit // every hit met, whether it stopped the sync or not
	Conflicts []string    // files the pull's rebase stopped on

	// RebaseAborted: the pull hit a conflict and its rebase was undone, so
	// the working tree is as it was before the pull.
	RebaseAborted bool
	// NoUpstream: the branch tracks no remote, so nothing was pulled or
	// pushed. The run still succeeds — it committed and applied — but a front
	// end should not call that "synced".
	NoUpstream bool
}

// ErrSyncDeclined is returned when Confirm says no.
var ErrSyncDeclined = serr.New("sync declined before committing")

// ErrSecretsFound is returned when the secrets check stops a sync.
var ErrSecretsFound = serr.New("stopped by the secrets check")

// ErrSyncBlocked is returned when the preflight refuses to start a sync. The
// returned error wraps it and adds the reasons (SyncBlockers); nothing has
// been staged, committed or pulled when it is returned.
var ErrSyncBlocked = serr.New("sync not started")

// abortTimeout bounds the `git rebase --abort` that follows a conflicted
// pull. It is a local operation that takes milliseconds; the bound only
// keeps a wedged git from holding the web app's lock.
const abortTimeout = 30 * time.Second

// SyncBlockers are the states of the repo in which a sync must not start,
// each worded as what is wrong and what to do. Empty means go ahead.
//
// The hazard they guard is the commit step. Sync stages with `git add --all`,
// and staging a conflicted file is git's way of saying "this is the
// resolution" — so on a repo stopped mid-rebase, sync used to do this:
//
//	UU shell/aliases          (conflict markers in the file)
//	  └─ git add --all        markers staged as the resolved content
//	     └─ git commit        committed, onto the rebase's detached HEAD
//	        └─ no upstream    pull and push skipped
//	           └─ "synced", exit 0
//
// and the failed pull's own advice ("resolve, then run sync again") is what
// led there. Three independent conditions each open that path, so each is
// checked rather than only the rebase that was first seen:
//
//   - an operation stopped half-way (rebase, merge, cherry-pick, revert)
//   - a detached HEAD, which has no upstream to pull from or push to
//   - unmerged paths with no operation recorded (a `git stash pop` that
//     conflicted leaves exactly that)
//
// It is a function of the repo alone, shared by Sync (which enforces it) and
// PlanSync (which shows it beside the button), so the page and the run cannot
// disagree about whether a sync may start.
func SyncBlockers(git gitx.Repo, info gitx.Info) []string {
	var unmerged []string
	for _, c := range gitx.ParsePorcelain(info.Dirty) {
		if c.Unmerged() {
			unmerged = append(unmerged, c.Path)
		}
	}

	var out []string
	switch op := git.Operation(); {
	case op != "":
		msg := fmt.Sprintf("a %s is stopped half-way in the repo; finish it (`git %s --continue`) or abort it (`git %s --abort`) first", op, op, op)
		if len(unmerged) > 0 {
			msg += " — in conflict: " + strings.Join(unmerged, ", ")
		}
		out = append(out, msg)
	case info.Detached():
		// Reported only when no operation explains it: a rebase detaches
		// HEAD too, and "finish the rebase" is the more useful thing to say.
		out = append(out, "HEAD is detached (not on a branch), so there is nothing to pull into or push from; switch to a branch first (`git switch <branch>`)")
	}
	if len(unmerged) > 0 && len(out) == 0 {
		out = append(out, fmt.Sprintf("%d file(s) have unresolved conflicts (%s); resolve them and `git add` them first",
			len(unmerged), strings.Join(unmerged, ", ")))
	}
	return out
}

// syncPreflight is everything that stops a sync before it starts: not
// knowing which machine this is, then SyncBlockers' reasons about the repo.
// Sync enforces this list and PlanSync shows it, so both call this and
// neither assembles it.
//
// Identity is checked here, at the start, rather than left to the apply
// step (which refuses on its own): by then sync has committed and pulled,
// and a run that stops there has published nothing yet changed the repo —
// under a commit message naming a machine that may not be this one. A sync
// that cannot apply should not begin.
func syncPreflight(e *Env, git gitx.Repo, info gitx.Info) []string {
	var out []string
	if err := e.RequireIdentity(); err != nil {
		out = append(out, Describe(err))
	}
	return append(out, SyncBlockers(git, info)...)
}

// DefaultSyncMessage is the commit message used when none is given.
func DefaultSyncMessage(e *Env) string {
	return fmt.Sprintf("cfgsync: sync from %s, %s", e.Machine, time.Now().Format("2006-01-02"))
}

// Sync runs the round trip. On error the result still says how far it got,
// which is what a front end needs to show what to do next.
func Sync(e *Env, o SyncOptions, h SyncHooks) (*SyncResult, error) {
	phase := func(p SyncPhase, s PhaseState, note string) {
		if h.Phase != nil {
			h.Phase(p, s, note)
		}
	}
	git := gitx.Repo{Dir: e.Repo, Out: o.GitOut, Ctx: o.Ctx}
	info, err := git.Status(false, 0) // no fetch; the pull below is the fetch
	if err != nil {
		return nil, err
	}
	res := &SyncResult{Branch: info.Branch, NoUpstream: !info.HasUpstream}

	// ── preflight ── before Confirm, so nobody is asked to approve a commit
	// that is then refused, and before anything is staged. Reported against
	// the commit phase because that is the step it stops.
	if blockers := syncPreflight(e, git, info); len(blockers) > 0 {
		why := strings.Join(blockers, "; ")
		phase(PhaseCommit, PhaseFailed, why)
		return res, fmt.Errorf("%w: %s", ErrSyncBlocked, why)
	}

	// gate turns secrets-check hits into a refusal, or — with AllowSecrets —
	// into an event in the log. A hit is never a y/N question: Confirm is
	// answered by reflex (and skipped entirely by the CLI's -y), so the
	// override is a separate, deliberate choice.
	gate := func(unpushed bool, hits []SecretHit) error {
		if len(hits) == 0 {
			return nil
		}
		res.Hits = append(res.Hits, hits...)
		if h.Secrets != nil {
			h.Secrets(unpushed, hits, o.AllowSecrets)
		}
		if o.AllowSecrets {
			e.LogEvent("sync", fmt.Sprintf("secrets check overridden, %d hit(s)", len(hits)))
			return nil
		}
		return ErrSecretsFound
	}

	// ── commit ──
	if len(info.Dirty) > 0 {
		if h.Confirm != nil && !h.Confirm(info.Dirty) {
			return res, ErrSyncDeclined
		}
		phase(PhaseCommit, PhaseRunning, fmt.Sprintf("%d changed file(s)", len(info.Dirty)))
		msg := o.Message
		if msg == "" {
			msg = DefaultSyncMessage(e)
		}
		// Stage, look at exactly what was staged, and only then commit.
		if err := git.StageAll(); err != nil {
			phase(PhaseCommit, PhaseFailed, Describe(err))
			return res, err
		}
		hits, err := StagedSecrets(e)
		if err != nil {
			phase(PhaseCommit, PhaseFailed, Describe(err))
			return res, err
		}
		if err := gate(false, hits); err != nil {
			phase(PhaseCommit, PhaseFailed, "possible secrets in the staged changes; nothing committed")
			return res, err
		}
		if err := git.Commit(msg); err != nil {
			phase(PhaseCommit, PhaseFailed, Describe(err))
			return res, err
		}
		res.Committed, res.Message = true, msg
		phase(PhaseCommit, PhaseDone, msg)
	} else {
		phase(PhaseCommit, PhaseSkipped, "no local edits")
	}

	// Commits made by hand since the last push go out with this sync too, and
	// nothing has looked at them. Checked here rather than at the push so a
	// hit stops the run before the pull rewrites those commits and before
	// apply changes anything; the commit made above is included, which is
	// harmless — it was either clean or explicitly allowed.
	if info.HasUpstream {
		phase(PhaseCheck, PhaseRunning, "")
		hits, err := UnpushedSecrets(e)
		if err != nil {
			phase(PhaseCheck, PhaseFailed, Describe(err))
			return res, err
		}
		if err := gate(true, hits); err != nil {
			phase(PhaseCheck, PhaseFailed, "possible secrets in commits not yet pushed")
			return res, err
		}
		phase(PhaseCheck, PhaseDone, "")
	} else {
		phase(PhaseCheck, PhaseSkipped, "no upstream; nothing would be pushed")
	}

	// ── pull ──
	if info.HasUpstream {
		phase(PhasePull, PhaseRunning, "")
		if err := git.PullRebase(); err != nil {
			return res, pullFailed(e, o, git, res, err, phase)
		}
		res.Pulled = true
		phase(PhasePull, PhaseDone, "")
	} else {
		phase(PhasePull, PhaseSkipped, fmt.Sprintf("branch %s has no upstream; skipping pull and push", info.Branch))
	}

	// ── apply ── against the manifest as it is after the pull.
	phase(PhaseApply, PhaseRunning, "")
	if e.Man, err = manifest.Load(e.Repo); err != nil {
		phase(PhaseApply, PhaseFailed, Describe(err))
		return res, err
	}
	r, err := Apply(e, false)
	if err != nil {
		phase(PhaseApply, PhaseFailed, Describe(err))
		return res, err
	}
	res.Apply = r
	if h.Applied != nil {
		h.Applied(r)
	}
	if r.Failed > 0 {
		phase(PhaseApply, PhaseFailed, r.Summary())
		return res, fmt.Errorf("%d item(s) could not be applied", r.Failed)
	}
	phase(PhaseApply, PhaseDone, r.Summary())

	// ── heartbeat ── apply's outcome, recorded where the other machines can
	// read it. Only with an upstream: the file says "this machine last
	// reached the remote at …", and a local-only run did not.
	//
	// A failure here does not fail the sync. Everything the person asked for
	// — commit, pull, apply — has happened, and the push still should: the
	// heartbeat is a report about the sync, not part of it. The step is shown
	// as failed, with the reason, and logged. A file written but left
	// uncommitted is picked up by the next sync's ordinary commit.
	//
	// Its commit is made after the secrets check, so it goes out unscanned.
	// That is deliberate: the content is generated here from the manifest
	// and the build (names, paths, states), never from a file's contents.
	if info.HasUpstream {
		phase(PhaseHeartbeat, PhaseRunning, "")
		committed, note, err := commitHeartbeat(e, git, time.Now())
		switch {
		case err != nil:
			phase(PhaseHeartbeat, PhaseFailed, "not recorded: "+Describe(err)+"; the sync carries on")
			e.LogEvent("heartbeat", "not recorded: "+Describe(err))
		case committed:
			res.Heartbeat = true
			phase(PhaseHeartbeat, PhaseDone, note)
		default:
			phase(PhaseHeartbeat, PhaseSkipped, note)
		}
	} else {
		phase(PhaseHeartbeat, PhaseSkipped, "no upstream")
	}

	// ── push ──
	if info.HasUpstream {
		after, err := git.Status(false, 0)
		if err != nil {
			return res, err
		}
		if after.Ahead > 0 {
			phase(PhasePush, PhaseRunning, fmt.Sprintf("%d commit(s)", after.Ahead))
			if err := git.Push(); err != nil {
				phase(PhasePush, PhaseFailed, Describe(err))
				return res, err
			}
			res.Pushed = after.Ahead
			phase(PhasePush, PhaseDone, fmt.Sprintf("%d commit(s) pushed", res.Pushed))
		} else {
			phase(PhasePush, PhaseSkipped, "nothing to push")
		}
	} else {
		phase(PhasePush, PhaseSkipped, "no upstream")
	}
	if res.NoUpstream {
		// Logged for what it was. "Last sync" on the dashboard and the
		// stale-sync health check read this log, and a run that reached no
		// remote should not look like contact with one.
		e.LogEvent("sync", fmt.Sprintf("local only: branch %s has no upstream, nothing pulled or pushed", info.Branch))
	} else {
		e.LogEvent("sync", fmt.Sprintf("%d commit(s) pushed", res.Pushed))
	}
	return res, nil
}

// pullFailed decides what a failed `git pull --rebase` leaves behind, and
// returns the error Sync reports. There are three ways a pull fails:
//
//	failed before rebasing        offline, auth, the remote hung: nothing
//	(no rebase in progress)       here changed; say so and stop
//
//	rebase stopped at a conflict  the conflicted files now hold <<<<<<<
//	                              markers — and they are *live*: a managed
//	                              config is a symlink into this repo, so
//	                              every new shell sources those markers
//
//	rebase cut off part-way       the browser sync's deadline killed git
//	                              mid-rebase; same half-applied tree
//
// In the last two the rebase is aborted, unless KeepConflict asks otherwise.
// Abort restores the branch and the files to where they were before the pull:
// the commit sync made is kept, nothing is pushed, and the machine's config
// works again. The conflict is not solved — the next sync will meet it again
// — but it is now a thing to resolve deliberately rather than a broken shell
// found by opening a terminal.
//
// Aborting is safe to do unasked because the rebase is known to be ours: the
// preflight refused to start with any operation in progress, so one that
// exists now was begun by this pull.
func pullFailed(e *Env, o SyncOptions, git gitx.Repo, res *SyncResult, pullErr error,
	phase func(SyncPhase, PhaseState, string)) error {

	// Read before any abort: afterwards there is nothing in conflict to list.
	res.Conflicts = git.Conflicts()

	if !git.RebaseInProgress() {
		phase(PhasePull, PhaseFailed, "pull failed")
		return serr.Wrap(pullErr, "pull failed before anything here was rebased; local commits are kept and nothing was pushed — "+
			"see git's output, then run sync again")
	}

	// Why the rebase stopped. An expired context means git was killed, not
	// that it found a conflict, and the advice differs.
	what, files := "stopped at a conflict", joinOr(res.Conflicts, "none listed")
	if o.Ctx != nil && o.Ctx.Err() != nil {
		what = "was cut off part-way (timed out)"
	}

	if o.KeepConflict {
		phase(PhasePull, PhaseFailed, "pull "+what+"; the rebase is left in place")
		return serr.Wrap(pullErr, "pull "+what+" and the rebase was left in place, as asked; resolve the files, "+
			"`git rebase --continue`, then run sync again", "conflicted", files)
	}

	// A fresh context: o.Ctx may be the very deadline that just expired, and
	// a command started under a dead context is killed at once.
	ctx, cancel := context.WithTimeout(context.Background(), abortTimeout)
	defer cancel()
	if abortErr := (gitx.Repo{Dir: e.Repo, Out: o.GitOut, Ctx: ctx}).AbortRebase(); abortErr != nil {
		phase(PhasePull, PhaseFailed, "pull "+what+", and the rebase could not be aborted")
		return serr.Wrap(abortErr, "pull "+what+", and `git rebase --abort` then failed: the repo is still mid-rebase and "+
			"linked config files may hold conflict markers — resolve or abort it by hand", "conflicted", files)
	}
	res.RebaseAborted = true
	e.LogEvent("sync", "pull "+what+" ("+files+"); rebase aborted, local commit kept")
	phase(PhasePull, PhaseFailed, "pull "+what+"; rebase aborted, your files are as they were")
	return serr.Wrap(pullErr, "pull "+what+". The rebase was aborted, so your files are as they were and your commit is kept "+
		"locally; nothing was pushed. To resolve it: `git pull --rebase` in the repo, fix the files, `git rebase --continue`, "+
		"then sync again", "conflicted", files)
}

// ── preview ──────────────────────────────────────────────────────────────

// SyncPlan is everything a sync would do, worked out without doing any of
// it — the web app's sync page before the button is pressed.
type SyncPlan struct {
	Info           gitx.Info
	Changes        []gitx.Change // what the commit step would stage
	StagedHits     []SecretHit   // the secrets check on that, run now
	Unpushed       []gitx.Commit // commits already made, going out with the push
	UnpushedHits   []SecretHit
	Incoming       []gitx.Commit // what the pull would bring, as of LastFetch
	LastFetch      time.Time
	Pending        int // items apply would change now (the pull may change this)
	Email          string
	Rebase         bool     // a previous pull stopped mid-rebase
	Conflicts      []string // and left these files conflicted
	DefaultMessage string

	// Blocked is syncPreflight as of now: the reasons Sync itself would
	// refuse to start (the machine's name unknown, or the repo in a state
	// SyncBlockers lists). Kept on the plan so Blockers() shows exactly what
	// the run enforces.
	Blocked []string
}

// PlanSync builds the preview. With fetch set it contacts the remote first,
// so "Incoming" is current rather than as of the last fetch.
//
// The staged-secrets preview uses gitx.PreviewPatch (a temporary index), so
// it sees untracked files exactly as `git add --all` will, and the real index
// is left alone: looking at the page stages nothing.
func PlanSync(e *Env, fetch bool) (*SyncPlan, error) {
	git := gitx.Repo{Dir: e.Repo}
	info, err := git.Status(fetch, FetchTimeout)
	if err != nil {
		return nil, err
	}
	p := &SyncPlan{
		Info:           info,
		Changes:        gitx.ParsePorcelain(info.Dirty),
		LastFetch:      git.LastFetch(),
		Email:          git.UserEmail(),
		Rebase:         git.RebaseInProgress(),
		DefaultMessage: DefaultSyncMessage(e),
		Blocked:        syncPreflight(e, git, info),
	}
	if p.Rebase {
		p.Conflicts = git.Conflicts()
	}
	if len(info.Dirty) > 0 {
		patch, err := git.PreviewPatch()
		if err != nil {
			return nil, err
		}
		p.StagedHits = ScanPatch("staged", patch)
	}
	if info.HasUpstream {
		p.Unpushed = git.Unpushed()
		p.Incoming = git.Incoming()
		if len(p.Unpushed) > 0 {
			if p.UnpushedHits, err = UnpushedSecrets(e); err != nil {
				return nil, err
			}
		}
	}
	statuses, err := ItemStatuses(e, e.Machine)
	if err != nil {
		return nil, err
	}
	for _, s := range statuses {
		if s.Kind.NeedsAction() {
			p.Pending++
		}
	}
	return p, nil
}

// Blockers are the reasons a sync, started now, would stop before pushing.
// Shown on the sync page next to the button rather than discovered mid-run.
//
// Two kinds. Blocked is what Sync's preflight enforces (a stopped rebase used
// to be listed here from its own check, worded separately; it now comes from
// the same syncPreflight the run uses, along with the cases that check did
// not cover). The email is advice only: git refuses that commit itself, so the
// run stops safely either way — the page just says so up front.
func (p *SyncPlan) Blockers() []string {
	out := append([]string(nil), p.Blocked...)
	if len(p.Info.Dirty) > 0 && p.Email == "" {
		out = append(out, "git has no user.email for this repo, so the commit would be refused; run apply to link the identity")
	}
	return out
}
