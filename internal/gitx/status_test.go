package gitx

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
)

// One `git status --porcelain=v2` now does the work of three commands. Its
// entries are rewritten as the v1 lines Info.Dirty always held, so this
// pins the rewrite against what v1 says for the same tree.
func TestV1Line(t *testing.T) {
	for _, c := range []struct{ v2, v1 string }{
		{"1 .M N... 100644 100644 100644 aaa aaa f", " M f"},
		{"1 A. N... 000000 100644 100644 000 bbb new file", "A  new file"},
		{"1 MM N... 100644 100644 100644 aaa bbb dir/both", "MM dir/both"},
		{"2 RM N... 100644 100644 100644 aaa aaa R100 b\ta", "RM a -> b"},
		{"u UU N... 100644 100644 100644 100644 h1 h2 h3 conflicted", "UU conflicted"},
		{"? newtool/sub/with space.txt", "?? newtool/sub/with space.txt"},
		{"! ignored", ""},
	} {
		if got := v1Line(c.v2); got != c.v1 {
			t.Errorf("v1Line(%q) = %q, want %q", c.v2, got, c.v1)
		}
	}
}

// N-028: an untracked directory used to come back as the one line
// "?? newtool/", so sync's "commit all of the above?" did not name what was
// in it and its "N changed file(s)" count was short.
func TestStatusListsFilesInANewDirectory(t *testing.T) {
	repo, _ := testRepo(t)
	for _, rel := range []string{"newtool/a.toml", "newtool/sub/b.toml"} {
		p := filepath.Join(repo.Dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	info, err := repo.Status(false, 0)
	if err != nil {
		t.Fatal(err)
	}
	got := append([]string(nil), info.Dirty...)
	sort.Strings(got)
	if want := []string{"?? newtool/a.toml", "?? newtool/sub/b.toml"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Dirty = %q, want %q", got, want)
	}
}

// The branch headers carry what rev-parse and rev-list used to: the branch
// name, and ahead/behind only when an upstream exists.
func TestStatusAheadBehind(t *testing.T) {
	repo, git := testRepo(t)
	remote := filepath.Join(t.TempDir(), "remote.git")
	git("clone", "-q", "--bare", repo.Dir, remote)
	git("remote", "add", "origin", remote)
	git("fetch", "-q", "origin")

	info, err := repo.Status(false, 0)
	if err != nil {
		t.Fatal(err)
	}
	if info.Branch != "main" || info.HasUpstream {
		t.Fatalf("before tracking: branch %q, upstream %v; want main and none", info.Branch, info.HasUpstream)
	}

	git("branch", "-q", "-u", "origin/main")
	// One commit here (ahead), and one pushed from a second clone (behind).
	if err := os.WriteFile(filepath.Join(repo.Dir, "f"), []byte("local\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("commit", "-q", "-am", "local")
	other := filepath.Join(t.TempDir(), "other")
	git("clone", "-q", remote, other)
	if err := os.WriteFile(filepath.Join(other, "g"), []byte("remote\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("-C", other, "add", "g")
	git("-C", other, "commit", "-q", "-m", "remote")
	git("-C", other, "push", "-q")
	git("fetch", "-q", "origin")

	if info, err = repo.Status(false, 0); err != nil {
		t.Fatal(err)
	}
	if !info.HasUpstream || info.Ahead != 1 || info.Behind != 1 || len(info.Dirty) != 0 {
		t.Errorf("tracking: upstream %v, ahead %d, behind %d, dirty %q; want true, 1, 1, none",
			info.HasUpstream, info.Ahead, info.Behind, info.Dirty)
	}
}
