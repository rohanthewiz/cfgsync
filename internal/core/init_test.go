package core

import (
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
