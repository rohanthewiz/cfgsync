package linker

import (
	"os"
	"path/filepath"
	"testing"
)

// sandbox builds a throwaway repo and home, with one repo file to link.
func sandbox(t *testing.T) Linker {
	t.Helper()
	// EvalSymlinks because macOS temp dirs sit behind /var -> /private/var,
	// and the assertions below compare resolved paths.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	l := Linker{Repo: filepath.Join(root, "repo"), Home: filepath.Join(root, "home")}
	must(t, os.MkdirAll(filepath.Join(l.Repo, "git"), 0o755))
	must(t, os.MkdirAll(l.Home, 0o755))
	must(t, os.WriteFile(filepath.Join(l.Repo, "git", "cfg"), []byte("repo"), 0o644))
	return l
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestApplyLifecycle(t *testing.T) {
	l := sandbox(t)
	const src, dst = "git/cfg", "~/.config/x/cfg"

	if s := l.Inspect(src, dst).State; s != Missing {
		t.Fatalf("fresh state = %v, want missing", s)
	}

	// Dry run must report the change and make none.
	res, err := l.Apply(src, dst, "S", true)
	must(t, err)
	if !res.Changed || l.Inspect(src, dst).State != Missing {
		t.Fatal("dry run should report a change and leave dst absent")
	}

	// Real run creates parents and the link; a second run is a no-op.
	_, err = l.Apply(src, dst, "S", false)
	must(t, err)
	if s := l.Inspect(src, dst).State; s != OK {
		t.Fatalf("after apply = %v, want ok", s)
	}
	res, err = l.Apply(src, dst, "S", false)
	must(t, err)
	if res.Changed {
		t.Error("second apply should change nothing")
	}
}

func TestApplyBacksUpRealFile(t *testing.T) {
	l := sandbox(t)
	live := filepath.Join(l.Home, "cfg")
	must(t, os.WriteFile(live, []byte("precious"), 0o644))

	res, err := l.Apply("git/cfg", "~/cfg", "STAMP", false)
	must(t, err)
	if res.State != Blocked || res.Backup != live+".bak-STAMP" {
		t.Fatalf("unexpected result: %+v", res)
	}
	// The whole point: the user's bytes still exist, under the backup name.
	got, err := os.ReadFile(res.Backup)
	must(t, err)
	if string(got) != "precious" {
		t.Errorf("backup content = %q", got)
	}
	if l.Inspect("git/cfg", "~/cfg").State != OK {
		t.Error("dst should now be a correct link")
	}
}

func TestApplyRepointsWrongAndDanglingLinks(t *testing.T) {
	l := sandbox(t)
	live := filepath.Join(l.Home, "cfg")
	must(t, os.Symlink(filepath.Join(l.Home, "nowhere"), live)) // dangling

	if s := l.Inspect("git/cfg", "~/cfg").State; s != WrongLink {
		t.Fatalf("dangling link state = %v, want wrong link", s)
	}
	_, err := l.Apply("git/cfg", "~/cfg", "S", false)
	must(t, err)
	if l.Inspect("git/cfg", "~/cfg").State != OK {
		t.Error("link was not repointed")
	}
}

func TestRelativeLinkCountsAsOK(t *testing.T) {
	l := sandbox(t)
	must(t, os.Symlink("../repo/git/cfg", filepath.Join(l.Home, "cfg")))
	if s := l.Inspect("git/cfg", "~/cfg").State; s != OK {
		t.Errorf("equivalent relative link = %v, want ok", s)
	}
}

func TestSrcMissing(t *testing.T) {
	l := sandbox(t)
	if _, err := l.Apply("git/absent", "~/cfg", "S", false); err == nil {
		t.Error("missing src should be an error")
	}
}

func TestAdopt(t *testing.T) {
	l := sandbox(t)
	live := filepath.Join(l.Home, ".config", "foo", "bar.toml")
	must(t, os.MkdirAll(filepath.Dir(live), 0o755))
	must(t, os.WriteFile(live, []byte("mine"), 0o644))

	rel, err := l.DefaultRepoPath(live)
	must(t, err)
	if rel != filepath.Join("foo", "bar.toml") {
		t.Fatalf("default repo path = %q", rel)
	}
	must(t, l.Adopt(live, rel, false))

	if s := l.Inspect(rel, "~/.config/foo/bar.toml").State; s != OK {
		t.Errorf("after adopt = %v, want ok", s)
	}
	got, _ := os.ReadFile(live) // read through the new link
	if string(got) != "mine" {
		t.Errorf("content through link = %q", got)
	}

	// Refuse to clobber something already in the repo.
	other := filepath.Join(l.Home, "cfg")
	must(t, os.WriteFile(other, []byte("x"), 0o644))
	if err := l.Adopt(other, "git/cfg", false); err == nil {
		t.Error("adopt over an existing repo path should fail")
	}
	if fi, _ := os.Lstat(other); fi == nil || fi.Mode()&os.ModeSymlink != 0 {
		t.Error("a refused adopt must leave the live file untouched")
	}
}

func TestDefaultRepoPathDotfile(t *testing.T) {
	l := sandbox(t)
	if rel, _ := l.DefaultRepoPath(filepath.Join(l.Home, ".foorc")); rel != "foorc" {
		t.Errorf("got %q, want foorc", rel)
	}
}

func TestPruneOnlyRemovesOurOwnLink(t *testing.T) {
	l := sandbox(t)

	// A real file at dst is not a leftover and must survive Prune.
	real := filepath.Join(l.Home, "real")
	must(t, os.WriteFile(real, []byte("keep"), 0o644))
	must(t, l.Prune("git/cfg", "~/real"))
	if _, err := os.Stat(real); err != nil {
		t.Fatal("Prune removed a real file")
	}

	// Nor is a link that points somewhere other than the item's src.
	foreign := filepath.Join(l.Home, "foreign")
	must(t, os.Symlink(real, foreign))
	must(t, l.Prune("git/cfg", "~/foreign"))
	if _, err := os.Lstat(foreign); err != nil {
		t.Fatal("Prune removed a link it does not own")
	}

	// A link to the item's own src is, and goes.
	_, err := l.Apply("git/cfg", "~/cfg", "S", false)
	must(t, err)
	must(t, l.Prune("git/cfg", "~/cfg"))
	if _, err := os.Lstat(filepath.Join(l.Home, "cfg")); err == nil {
		t.Error("leftover link was not removed")
	}
	// ...without touching the repo file it pointed at.
	if _, err := os.Stat(l.SrcPath("git/cfg")); err != nil {
		t.Error("Prune must never touch the repo file")
	}
}

func TestRestoreReplacesLinkWithCopy(t *testing.T) {
	l := sandbox(t)
	// A directory item, with a nested file, exercises the recursive path.
	must(t, os.MkdirAll(filepath.Join(l.Repo, "cmds", "sub"), 0o755))
	must(t, os.WriteFile(filepath.Join(l.Repo, "cmds", "sub", "a.md"), []byte("A"), 0o644))

	for _, c := range []struct{ src, dst, probe, want string }{
		{"git/cfg", "~/cfg", "", "repo"},
		{"cmds", "~/cmds", "sub/a.md", "A"},
	} {
		_, err := l.Apply(c.src, c.dst, "S", false)
		must(t, err)
		must(t, l.Restore(c.src, c.dst))

		abs := l.ExpandDst(c.dst)
		fi, err := os.Lstat(abs)
		must(t, err)
		if fi.Mode()&os.ModeSymlink != 0 {
			t.Fatalf("%s is still a symlink after Restore", c.dst)
		}
		got, err := os.ReadFile(filepath.Join(abs, c.probe))
		must(t, err)
		if string(got) != c.want {
			t.Errorf("%s content = %q, want %q", c.dst, got, c.want)
		}
		// The repo copy stays: deleting an item is about linking only.
		if _, err := os.Stat(l.SrcPath(c.src)); err != nil {
			t.Errorf("Restore removed the repo copy of %s", c.src)
		}
	}
}

func TestRestoreLeavesForeignFilesAlone(t *testing.T) {
	l := sandbox(t)
	real := filepath.Join(l.Home, "cfg")
	must(t, os.WriteFile(real, []byte("mine"), 0o644))
	must(t, l.Restore("git/cfg", "~/cfg")) // not a managed link: must be a no-op
	if got, _ := os.ReadFile(real); string(got) != "mine" {
		t.Errorf("Restore overwrote a real file: %q", got)
	}
}

// Owns is the ownership test for a recorded link whose item is gone. Each
// case is a thing that may sit at a recorded dst; only the first two are
// cfgsync's to remove.
func TestOwns(t *testing.T) {
	l := sandbox(t)
	link := func(name, target string) string {
		p := filepath.Join(l.Home, name)
		must(t, os.MkdirAll(filepath.Dir(p), 0o755))
		must(t, os.Symlink(target, p))
		return "~/" + name
	}

	// A link resolving to src: ours.
	ok := link("ok", l.SrcPath("git/cfg"))
	// A dangling link whose target is exactly what Apply writes for src,
	// as after the repo file was `git rm`ed: ours.
	gone := link("gone", l.SrcPath("git/removed"))
	// A dangling link to some other path: not ours.
	elsewhere := link("elsewhere", filepath.Join(l.Repo, "git", "other"))
	// A link to a file outside the repo: not ours.
	must(t, os.WriteFile(filepath.Join(l.Home, "plain"), []byte("x"), 0o644))
	foreign := link("foreign", filepath.Join(l.Home, "plain"))

	for _, c := range []struct {
		src, dst string
		want     bool
	}{
		{"git/cfg", ok, true},
		{"git/removed", gone, true},
		{"git/other-name", elsewhere, false},
		{"git/cfg", foreign, false},
		{"git/cfg", "~/plain", false},   // a real file
		{"git/cfg", "~/missing", false}, // nothing there
	} {
		if got := l.Owns(c.src, c.dst); got != c.want {
			t.Errorf("Owns(%s, %s) = %v, want %v", c.src, c.dst, got, c.want)
		}
	}

	// A dst reached through another item's directory link lies inside the
	// repo. A symlink found there belongs to the repo's content and must
	// never be removed, even when it resolves to the recorded src.
	must(t, os.MkdirAll(filepath.Join(l.Repo, "dir"), 0o755))
	must(t, os.Symlink(l.SrcPath("git/cfg"), filepath.Join(l.Repo, "dir", "inner")))
	link("dirlink", filepath.Join(l.Repo, "dir"))
	if l.Owns("git/cfg", "~/dirlink/inner") {
		t.Error("a symlink inside the repo, reached through a directory link, was taken for cfgsync's")
	}
	if removed, err := l.PruneOwned("git/cfg", "~/dirlink/inner"); removed || err != nil {
		t.Errorf("PruneOwned inside the repo: removed=%v err=%v", removed, err)
	}
	if _, err := os.Lstat(filepath.Join(l.Repo, "dir", "inner")); err != nil {
		t.Fatal("PruneOwned removed a symlink inside the repo")
	}

	// PruneOwned removes what Owns accepts, and only the link.
	if removed, err := l.PruneOwned("git/cfg", ok); !removed || err != nil {
		t.Fatalf("PruneOwned(ok): removed=%v err=%v", removed, err)
	}
	if _, err := os.Lstat(filepath.Join(l.Home, "ok")); err == nil {
		t.Error("owned link still in place")
	}
	if _, err := os.Stat(l.SrcPath("git/cfg")); err != nil {
		t.Error("PruneOwned touched the repo file")
	}
}
