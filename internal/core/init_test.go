package core

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rohanthewiz/cfgsync/internal/manifest"
	"github.com/rohanthewiz/cfgsync/internal/state"
)

// Init makes a repo that every other command can open from anywhere, and
// refuses the three cases where carrying on would surprise.
func TestInit(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "home")
	t.Setenv("HOME", home)
	t.Setenv("CFGSYNC_REPO", "")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}

	repo := filepath.Join(root, "cfg")
	r, err := Init(repo, []string{"mac", " work ", ""})
	if err != nil {
		t.Fatal(err)
	}
	if !r.GitInit || r.Repo != repo {
		t.Errorf("result = %+v", r)
	}
	if _, err := os.Stat(filepath.Join(repo, ".git")); err != nil {
		t.Errorf("no git repository: %v", err)
	}
	m, err := manifest.Load(repo)
	if err != nil {
		t.Fatalf("starter manifest does not load: %v", err)
	}
	if got := strings.Join(m.Machines[r.Machine].Tags, ","); got != "mac,work" {
		t.Errorf("machine %q tags = %q, want mac,work (cleaned)", r.Machine, got)
	}
	if len(m.Items) != 0 {
		t.Errorf("starter has %d live items; its examples must stay commented out", len(m.Items))
	}

	// Recorded as last used, so commands work from outside it.
	st, err := state.Open(state.DefaultPath(home))
	if err != nil {
		t.Fatal(err)
	}
	if last, _ := st.Get(state.KeyRepo); last != repo {
		t.Errorf("last-used repo = %q, want %q", last, repo)
	}
	t.Chdir(root) // not inside the repo
	e, err := Open("")
	if err != nil || e.Repo != repo {
		t.Fatalf("Open from outside the repo: %v, %v", e, err)
	}
	e.Close()

	// Refusals.
	if _, err := Init(repo, nil); err == nil || !strings.Contains(err.Error(), "already a config repo") {
		t.Errorf("second init: %v", err)
	}
	if _, err := Init(filepath.Join(repo, "sub"), nil); err == nil || !strings.Contains(Describe(err), "inside another git repository") {
		t.Errorf("init inside the repo: %v", err)
	}

	// An existing repository's top level is fine, and is not re-initialised.
	existing := filepath.Join(root, "existing")
	if out, err := exec.Command("git", "init", "--quiet", existing).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	if r, err := Init(existing, nil); err != nil || r.GitInit {
		t.Errorf("init in an existing repository: %+v, %v", r, err)
	}
}

// The first-machine path the README gives, in order: init, adopt, sync
// (which makes the first commit, locally), then `git push -u` and a sync
// that reaches the remote. Init makes no commit, so the first sync runs on
// an unborn branch; that used to fail at "unknown revision HEAD", leaving a
// hand-made commit as the only way forward.
func TestFirstSyncAfterInit(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{
		"GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@t", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@t",
		"CFGSYNC_REPO": "",
	} {
		t.Setenv(k, v)
	}
	home, repo, remote := filepath.Join(root, "home"), filepath.Join(root, "cfg"), filepath.Join(root, "remote.git")
	t.Setenv("HOME", home)
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(home, ".zshrc"), "export A=1\n")
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}

	if _, err := Init(repo, []string{"mac"}); err != nil {
		t.Fatal(err)
	}
	t.Chdir(repo)
	open := func() *Env {
		t.Helper()
		e, err := Open("")
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		return e
	}

	e := open()
	plan, err := PlanAdopt(e, "~/.zshrc", "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := Adopt(e, plan); err != nil {
		t.Fatal(err)
	}
	e.Close()

	// First sync: the branch has no commit and no upstream.
	e = open()
	res, err := Sync(e, SyncOptions{GitOut: &bytes.Buffer{}}, SyncHooks{})
	e.Close()
	if err != nil {
		t.Fatalf("first sync on an unborn branch: %v", err)
	}
	if !res.Committed || !res.NoUpstream || res.Branch == "" || res.Branch == "HEAD" {
		t.Errorf("first sync = %+v; want a local commit on a named branch, no upstream", res)
	}
	if got := git("ls-files"); !strings.Contains(got, manifest.FileName) || !strings.Contains(got, "zshrc") {
		t.Errorf("first commit holds %q; want the manifest and the adopted file", got)
	}

	// Now there is a commit to push, so the README's `git push -u` works,
	// and from then on sync reaches the remote.
	git("init", "-q", "--bare", remote)
	git("remote", "add", "origin", remote)
	git("push", "-q", "-u", "origin", "HEAD")
	e = open()
	res, err = Sync(e, SyncOptions{GitOut: &bytes.Buffer{}}, SyncHooks{})
	e.Close()
	if err != nil {
		t.Fatalf("sync after push -u: %v", err)
	}
	if res.NoUpstream {
		t.Errorf("sync after push -u still reports no upstream: %+v", res)
	}
}
