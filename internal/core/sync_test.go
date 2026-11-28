package core

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rohanthewiz/cfgsync/internal/linker"
	"github.com/rohanthewiz/cfgsync/internal/manifest"
)

// syncSandbox builds a repo with a manifest, a bare remote it tracks, and a
// second clone standing in for another machine. Git is isolated from the
// developer's own config — through the process environment, since Sync's
// git commands inherit it — so hooks, signing and aliases cannot interfere.
func syncSandbox(t *testing.T) (e *Env, other string, git func(dir string, args ...string) string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{
		"GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@t", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@t",
	} {
		t.Setenv(k, v)
	}
	repo, remote, home := filepath.Join(root, "repo"), filepath.Join(root, "remote.git"), filepath.Join(root, "home")
	other = filepath.Join(root, "other")
	git = func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git(root, "init", "-q", "--bare", "-b", "main", remote)
	git(root, "init", "-q", "-b", "main", repo)
	git(repo, "remote", "add", "origin", remote)
	if err := os.MkdirAll(filepath.Join(repo, "shell"), 0o755); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(repo, "shell", "aliases"), "alias ll='ls -l'\n")
	mustWrite(t, filepath.Join(repo, manifest.FileName), "[[item]]\nsrc = \"shell/aliases\"\ndst = \"~/.aliases\"\n")
	git(repo, "add", "--all")
	git(repo, "commit", "-q", "-m", "base")
	git(repo, "push", "-q", "-u", "origin", "main")
	git(root, "clone", "-q", remote, other)
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}

	m, err := manifest.Load(repo)
	if err != nil {
		t.Fatal(err)
	}
	return &Env{Home: home, Repo: repo, Machine: "box", Man: m, Link: linker.Linker{Repo: repo, Home: home}}, other, git
}

func mustWrite(t *testing.T, p, content string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The round trip: a local edit is committed, rebased onto a commit another
// machine pushed, the links are applied, and the result is pushed — with
// the phases reported in order and git's output going to GitOut, not the
// terminal.
func TestSyncRoundTrip(t *testing.T) {
	e, other, git := syncSandbox(t)

	mustWrite(t, filepath.Join(other, "notes"), "from the other machine\n")
	git(other, "add", "--all")
	git(other, "commit", "-q", "-m", "other machine")
	git(other, "push", "-q")

	mustWrite(t, filepath.Join(e.Repo, "shell", "aliases"), "alias ll='ls -l'\nalias la='ls -a'\n")

	var out bytes.Buffer
	var phases []string
	res, err := Sync(e, SyncOptions{Message: "test sync", GitOut: &out}, SyncHooks{
		Phase: func(p SyncPhase, s PhaseState, _ string) { phases = append(phases, string(p)+":"+string(s)) },
	})
	if err != nil {
		t.Fatalf("Sync: %v\n%s", err, out.String())
	}
	// Two commits pushed: the local edit and this machine's first heartbeat.
	if !res.Committed || !res.Pulled || !res.Heartbeat || res.Pushed != 2 || res.Apply == nil || res.Apply.Changed != 1 {
		t.Errorf("result = %+v", res)
	}
	want := "commit:running commit:done check:running check:done pull:running pull:done apply:running apply:done heartbeat:running heartbeat:done push:running push:done"
	if got := strings.Join(phases, " "); got != want {
		t.Errorf("phases:\n got %s\nwant %s", got, want)
	}
	if !strings.Contains(out.String(), "$ git pull --rebase") {
		t.Errorf("git output did not reach GitOut:\n%s", out.String())
	}
	// The remote now has both machines' commits, ours on top, and the
	// heartbeat after the edit it reports on.
	log := git(e.Repo, "log", "--format=%s", "origin/main")
	if !strings.HasPrefix(log, "heartbeat: box\ntest sync\nother machine\n") {
		t.Errorf("remote history:\n%s", log)
	}
	if st := e.Link.Inspect("shell/aliases", "~/.aliases"); st.State != linker.OK {
		t.Errorf("link not applied: %v", st.State)
	}
}

// conflictingEdits sets up the situation a sync cannot rebase through: the
// other machine has pushed a change to the one line this machine has also
// changed (and not yet committed). It returns this machine's version of the
// file, to compare against after the sync has been and gone.
func conflictingEdits(t *testing.T, e *Env, other string, git func(dir string, args ...string) string) (local string) {
	t.Helper()
	mustWrite(t, filepath.Join(other, "shell", "aliases"), "alias ll='ls -lh'   # the other machine's idea\n")
	git(other, "commit", "-q", "-am", "other machine")
	git(other, "push", "-q")
	local = "alias ll='ls -la'   # this machine's idea\n"
	mustWrite(t, filepath.Join(e.Repo, "shell", "aliases"), local)
	return local
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A pull that meets a conflict has its rebase aborted. The file in conflict
// is live config — a link into the repo — so what matters afterwards is that
// it holds this machine's version again and not git's <<<<<<< markers, that
// the commit sync made is still there, and that nothing went to the remote.
func TestSyncAbortsAConflictedPull(t *testing.T) {
	e, other, git := syncSandbox(t)
	local := conflictingEdits(t, e, other, git)
	remoteBefore := git(other, "rev-parse", "HEAD")

	var out bytes.Buffer
	var pullNote string
	res, err := Sync(e, SyncOptions{Message: "local edit", GitOut: &out}, SyncHooks{
		Phase: func(p SyncPhase, s PhaseState, note string) {
			if p == PhasePull && s == PhaseFailed {
				pullNote = note
			}
		},
	})
	if err == nil {
		t.Fatalf("Sync succeeded through a conflict:\n%s", out.String())
	}
	if errors.Is(err, ErrSyncBlocked) {
		t.Fatalf("a conflicted pull was reported as a refusal to start: %v", err)
	}
	if !res.Committed || !res.RebaseAborted || res.Pushed != 0 {
		t.Errorf("result = %+v", res)
	}
	if len(res.Conflicts) != 1 || res.Conflicts[0] != "shell/aliases" {
		t.Errorf("Conflicts = %v, want [shell/aliases]", res.Conflicts)
	}
	if !strings.Contains(pullNote, "rebase aborted") {
		t.Errorf("pull phase note = %q", pullNote)
	}
	// The error is what both front ends print; it has to name the file.
	if msg := Describe(err); !strings.Contains(msg, "shell/aliases") || !strings.Contains(msg, "aborted") {
		t.Errorf("error does not say what happened: %s", msg)
	}

	if got := readFile(t, filepath.Join(e.Repo, "shell", "aliases")); got != local {
		t.Errorf("the live file was not restored:\n%s", got)
	}
	if st := git(e.Repo, "status", "--porcelain"); st != "" {
		t.Errorf("tree not clean after the abort: %q", st)
	}
	if br := git(e.Repo, "rev-parse", "--abbrev-ref", "HEAD"); br != "main" {
		t.Errorf("left on %q, want main", br)
	}
	if subj := git(e.Repo, "log", "-1", "--format=%s"); subj != "local edit" {
		t.Errorf("the local commit was not kept; HEAD is %q", subj)
	}
	git(other, "fetch", "-q")
	if now := git(other, "rev-parse", "origin/main"); now != remoteBefore {
		t.Error("something was pushed despite the conflict")
	}

	// And it is repeatable: the next sync meets the same conflict and leaves
	// the same clean state, rather than compounding the first.
	res, err = Sync(e, SyncOptions{GitOut: &bytes.Buffer{}}, SyncHooks{})
	if err == nil || !res.RebaseAborted || res.Committed {
		t.Errorf("second sync: err=%v result=%+v", err, res)
	}
	if got := readFile(t, filepath.Join(e.Repo, "shell", "aliases")); got != local {
		t.Errorf("the live file changed on the second sync:\n%s", got)
	}
}

// The regression this guards: with a rebase stopped at a conflict, sync used
// to stage the conflicted file as it stood — markers and all — commit it onto
// the rebase's detached HEAD, find no upstream there, skip pull and push, and
// report success. It must refuse before staging, and before asking anyone to
// confirm a commit.
func TestSyncRefusesToStartMidRebase(t *testing.T) {
	e, other, git := syncSandbox(t)
	conflictingEdits(t, e, other, git)

	// KeepConflict is the supported way to end up mid-rebase.
	res, err := Sync(e, SyncOptions{GitOut: &bytes.Buffer{}, KeepConflict: true}, SyncHooks{})
	if err == nil || res.RebaseAborted {
		t.Fatalf("first sync: err=%v result=%+v", err, res)
	}
	if st := git(e.Repo, "status", "--porcelain"); st != "UU shell/aliases" {
		t.Fatalf("expected the rebase stopped on shell/aliases, got %q", st)
	}
	head := git(e.Repo, "rev-parse", "HEAD")

	// The page shows the same refusal the run enforces.
	p, err := PlanSync(e, false)
	if err != nil {
		t.Fatal(err)
	}
	// Blocked, not Blockers(): the latter also carries the advisory about a
	// missing user.email, which this sandbox (identity from the environment)
	// triggers and which is not the preflight's business.
	if bl := p.Blocked; len(bl) != 1 || !strings.Contains(bl[0], "rebase") || !strings.Contains(bl[0], "shell/aliases") {
		t.Errorf("Blocked = %q", bl)
	}
	if all := strings.Join(p.Blockers(), "\n"); !strings.Contains(all, "rebase") {
		t.Errorf("Blockers() does not show the preflight's reason: %q", all)
	}

	asked := false
	var commitNote string
	_, err = Sync(e, SyncOptions{GitOut: &bytes.Buffer{}}, SyncHooks{
		Confirm: func([]string) bool { asked = true; return true },
		Phase: func(p SyncPhase, s PhaseState, note string) {
			if p == PhaseCommit && s == PhaseFailed {
				commitNote = note
			}
		},
	})
	if !errors.Is(err, ErrSyncBlocked) {
		t.Fatalf("err = %v, want ErrSyncBlocked", err)
	}
	if asked {
		t.Error("Confirm was asked about a commit that was then refused")
	}
	if !strings.Contains(commitNote, "rebase") {
		t.Errorf("commit phase note = %q", commitNote)
	}
	if now := git(e.Repo, "rev-parse", "HEAD"); now != head {
		t.Error("a commit was made mid-rebase")
	}
	if st := git(e.Repo, "status", "--porcelain"); st != "UU shell/aliases" {
		t.Errorf("the conflicted file was staged: %q", st)
	}
}

// A detached HEAD has no upstream, so sync would commit there and reach no
// remote. It is refused for itself, not only as a symptom of a rebase.
func TestSyncRefusesADetachedHead(t *testing.T) {
	e, _, git := syncSandbox(t)
	git(e.Repo, "checkout", "-q", "--detach")
	head := git(e.Repo, "rev-parse", "HEAD")
	mustWrite(t, filepath.Join(e.Repo, "shell", "aliases"), "alias ll='ls -la'\n")

	_, err := Sync(e, SyncOptions{GitOut: &bytes.Buffer{}}, SyncHooks{})
	if !errors.Is(err, ErrSyncBlocked) || !strings.Contains(err.Error(), "detached") {
		t.Fatalf("err = %v, want ErrSyncBlocked naming the detached HEAD", err)
	}
	if now := git(e.Repo, "rev-parse", "HEAD"); now != head {
		t.Error("a commit was made on a detached HEAD")
	}
}

// A branch with no upstream is legitimate — commit and apply still happen —
// but the result has to say that no remote was reached, so a front end does
// not report it as synced.
func TestSyncWithoutUpstreamSaysSo(t *testing.T) {
	e, _, git := syncSandbox(t)
	git(e.Repo, "checkout", "-q", "-b", "solo")
	mustWrite(t, filepath.Join(e.Repo, "shell", "aliases"), "alias ll='ls -la'\n")

	res, err := Sync(e, SyncOptions{GitOut: &bytes.Buffer{}}, SyncHooks{})
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if !res.NoUpstream || !res.Committed || res.Pulled || res.Pushed != 0 || res.Branch != "solo" {
		t.Errorf("result = %+v", res)
	}
}

// A secret in an untracked file stops the sync before anything is
// committed, and the error says why.
func TestSyncStopsOnSecrets(t *testing.T) {
	e, _, git := syncSandbox(t)
	head := git(e.Repo, "rev-parse", "HEAD")
	mustWrite(t, filepath.Join(e.Repo, "leak"), "export GH="+fakeGitHub+"\n")

	var reported []SecretHit
	_, err := Sync(e, SyncOptions{GitOut: &bytes.Buffer{}}, SyncHooks{
		Secrets: func(_ bool, hits []SecretHit, allowed bool) {
			if allowed {
				t.Error("hits reported as allowed without AllowSecrets")
			}
			reported = append(reported, hits...)
		},
	})
	if !errors.Is(err, ErrSecretsFound) {
		t.Fatalf("err = %v, want ErrSecretsFound", err)
	}
	if len(reported) != 1 || reported[0].File != "leak" {
		t.Errorf("hits = %+v", reported)
	}
	if now := git(e.Repo, "rev-parse", "HEAD"); now != head {
		t.Error("a commit was made despite the secrets check")
	}
}

// PlanSync sees the secret in an untracked file — which `git diff` would
// not — without staging anything for real.
func TestPlanSyncPreviewLeavesIndexAlone(t *testing.T) {
	e, _, git := syncSandbox(t)
	mustWrite(t, filepath.Join(e.Repo, "leak"), "export GH="+fakeGitHub+"\n")

	p, err := PlanSync(e, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.StagedHits) != 1 || p.StagedHits[0].File != "leak" {
		t.Errorf("StagedHits = %+v", p.StagedHits)
	}
	if staged := git(e.Repo, "diff", "--cached", "--name-only"); staged != "" {
		t.Errorf("PlanSync staged files: %q", staged)
	}
	if st := git(e.Repo, "status", "--porcelain"); st != "?? leak" {
		t.Errorf("status changed: %q", st)
	}
}

// Simulate answers for a machine that is not in the manifest, without
// adding it.
func TestSimulate(t *testing.T) {
	e := sandboxEnv(t)
	ds, err := Simulate(e, "newbox", []string{"x"})
	if err != nil {
		t.Fatal(err)
	}
	if len(ds) != len(e.Man.Items) {
		t.Fatalf("got %d decisions", len(ds))
	}
	if _, added := e.Man.Machines["newbox"]; added {
		t.Error("Simulate modified the manifest")
	}
}
