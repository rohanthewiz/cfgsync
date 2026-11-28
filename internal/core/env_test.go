package core

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rohanthewiz/cfgsync/internal/manifest"
	"github.com/rohanthewiz/cfgsync/internal/state"
	"github.com/rohanthewiz/serr"
)

// openSandbox points Open at a throwaway home and repo through the
// environment, the way a real run finds them, and returns both paths. The
// manifest describes a machine "work" that takes one tagged item on top of
// the untagged one — so which machine this is decides what apply does.
func openSandbox(t *testing.T) (home, repo string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home, repo = filepath.Join(root, "home"), filepath.Join(root, "repo")
	t.Setenv("HOME", home)
	t.Setenv("CFGSYNC_REPO", repo)
	for _, d := range []string{home, filepath.Join(repo, "shell")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite(t, filepath.Join(repo, "shell", "aliases"), "alias ll='ls -l'\n")
	mustWrite(t, filepath.Join(repo, "shell", "work"), "alias vpn='true'\n")
	mustWrite(t, filepath.Join(repo, manifest.FileName), `[machines.work]
tags = ["work"]

[[item]]
src = "shell/aliases"
dst = "~/.aliases"

[[item]]
src = "shell/work"
dst = "~/.work"
tags = ["work"]
`)
	return home, repo
}

func mustOpen(t *testing.T) *Env {
	t.Helper()
	e, err := Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Close)
	return e
}

func isLink(p string) bool {
	fi, err := os.Lstat(p)
	return err == nil && fi.Mode()&os.ModeSymlink != 0
}

// The fault this guards: a machine that goes by a stored name, whose
// state then becomes unreadable. Open used to fall back to the hostname and
// say nothing that apply listened to, and apply removed the links of every
// item the hostname did not qualify for.
func TestUnreadableStateStopsApply(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read a file with no permission bits")
	}
	home, _ := openSandbox(t)

	// A working machine: named "work" by override, both items linked.
	e := mustOpen(t)
	if err := SetMachineName(e, "work"); err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(e, false); err != nil {
		t.Fatal(err)
	}
	workLink := filepath.Join(home, ".work")
	if !isLink(workLink) || !isLink(filepath.Join(home, ".aliases")) {
		t.Fatal("setup: apply did not create both links")
	}
	e.Close()

	// The state database becomes unreadable.
	db := state.DefaultPath(home)
	if err := os.Chmod(db, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(db, 0o644) })

	e = mustOpen(t) // opening still succeeds: reading is allowed
	if e.IdentityErr == nil {
		t.Fatal("IdentityErr is nil with the state database unreadable")
	}
	if e.Machine == "work" {
		t.Fatal("setup: the override was read from an unreadable database")
	}
	if len(e.Warnings) == 0 {
		t.Error("no warning was recorded")
	}
	if !strings.Contains(e.MachineSource, "could not be read") {
		t.Errorf("MachineSource = %q, want it to say the stored name was not read", e.MachineSource)
	}

	for _, dry := range []bool{true, false} {
		r, err := Apply(e, dry)
		if !errors.Is(err, ErrIdentityUnknown) {
			t.Errorf("Apply(dry=%v): err = %v, want ErrIdentityUnknown", dry, err)
		}
		if r != nil {
			t.Errorf("Apply(dry=%v) returned a report for a guessed machine: %s", dry, r.Summary())
		}
	}
	if !isLink(workLink) {
		t.Fatal("the tagged item's link was removed")
	}
	if msg := Describe(e.RequireIdentity()); !strings.Contains(msg, "cfgsync machine <name>") {
		t.Errorf("the refusal does not say how to recover: %s", msg)
	}

	// What the gate is holding back. With it lifted, the plan for the
	// guessed name is exactly the damage: the link that is in use, removed.
	// If this stops being true the test above proves nothing.
	e.IdentityErr = nil
	r, err := Apply(e, true)
	if err != nil {
		t.Fatal(err)
	}
	if r.Pruned != 1 {
		t.Errorf("ungated dry run: %d link(s) to remove, want 1 — the hazard is not being exercised", r.Pruned)
	}

	// Recovery: readable state again, and the machine is itself.
	if err := os.Chmod(db, 0o644); err != nil {
		t.Fatal(err)
	}
	e = mustOpen(t)
	if e.IdentityErr != nil || e.Machine != "work" {
		t.Fatalf("after repair: machine %q, IdentityErr %v; want work and nil", e.Machine, e.IdentityErr)
	}
	if r, err := Apply(e, true); err != nil || r.Pruned != 0 || r.Changed != 0 {
		t.Errorf("after repair: apply would change things (%v, %+v)", err, r)
	}
}

// State that was read and holds no override is not an unknown identity: the
// hostname is then the answer, and apply runs. Guards against the gate
// refusing every machine that never set a name.
func TestNoOverrideIsAKnownIdentity(t *testing.T) {
	home, _ := openSandbox(t)
	e := mustOpen(t)
	if e.IdentityErr != nil {
		t.Fatalf("IdentityErr = %v on a fresh state database", e.IdentityErr)
	}
	if e.MachineSource != "hostname" {
		t.Errorf("MachineSource = %q, want hostname", e.MachineSource)
	}
	if _, err := Apply(e, false); err != nil {
		t.Fatal(err)
	}
	if !isLink(filepath.Join(home, ".aliases")) {
		t.Error("the untagged item was not linked")
	}
}

// Sync refuses before it asks, stages or commits, and the plan the sync page
// shows carries the same reason.
func TestSyncRefusesAnUnknownIdentity(t *testing.T) {
	e, _, git := syncSandbox(t)
	mustWrite(t, filepath.Join(e.Repo, "shell", "aliases"), "alias ll='ls -la'\n")
	head := git(e.Repo, "rev-parse", "HEAD")
	e.IdentityErr = errors.New("state database unreadable")

	asked := false
	_, err := Sync(e, SyncOptions{GitOut: new(strings.Builder)}, SyncHooks{
		Confirm: func([]string) bool { asked = true; return true },
	})
	if !errors.Is(err, ErrSyncBlocked) {
		t.Fatalf("err = %v, want ErrSyncBlocked", err)
	}
	if asked {
		t.Error("Confirm was asked about a sync that could not start")
	}
	if got := git(e.Repo, "rev-parse", "HEAD"); got != head {
		t.Error("a commit was made")
	}
	if staged := git(e.Repo, "diff", "--cached", "--name-only"); staged != "" {
		t.Errorf("files were staged: %s", staged)
	}

	p, err := PlanSync(e, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Blocked) != 1 || !strings.Contains(p.Blocked[0], "not known") {
		t.Errorf("plan blockers = %q, want the identity reason alone", p.Blocked)
	}
}

// The two causes get opposite advice: wait, or repair.
func TestIdentityAdviceTellsBusyFromBroken(t *testing.T) {
	e := sandboxEnv(t)
	e.IdentityErr = serr.Wrap(serr.Wrap(state.ErrBusy, "waited", "3s"), "could not read setting")
	if a := e.IdentityAdvice(); !strings.Contains(a, "again") || strings.Contains(a, "move it aside") {
		t.Errorf("busy: advice = %q", a)
	}
	e.IdentityErr = errors.New("log file is corrupt")
	if a := e.IdentityAdvice(); !strings.Contains(a, "move it aside") {
		t.Errorf("broken: advice = %q", a)
	}
}

// Open records the repo once, not on every call. Each unconditional write
// appended to the state file — and, before the lock, was a write that could
// land on another process's.
func TestOpenWritesTheRepoOnlyWhenItChanges(t *testing.T) {
	home, repo := openSandbox(t)
	mustOpen(t).Close() // first run: creates the database, records the repo
	db := state.DefaultPath(home)
	size := func() int64 {
		fi, err := os.Stat(db)
		if err != nil {
			t.Fatal(err)
		}
		return fi.Size()
	}
	before := size()
	for i := 0; i < 3; i++ {
		mustOpen(t).Close()
	}
	if after := size(); after != before {
		t.Errorf("state file grew from %d to %d bytes over three more opens", before, after)
	}

	// A different repo is still recorded.
	other := filepath.Join(filepath.Dir(repo), "repo2")
	if err := os.CopyFS(other, os.DirFS(repo)); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CFGSYNC_REPO", other)
	e := mustOpen(t)
	if got, err := e.St.Get(state.KeyRepo); err != nil || got != other {
		t.Errorf("recorded repo = %q, %v; want %q", got, err, other)
	}
}
