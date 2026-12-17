package core

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rohanthewiz/cfgsync/internal/linker"
	"github.com/rohanthewiz/cfgsync/internal/manifest"
	"github.com/rohanthewiz/cfgsync/internal/state"
)

// sandboxEnv builds an Env over a throwaway repo and home: one shell file
// item, one JSON item, one directory item, and a file no item covers.
func sandboxEnv(t *testing.T) *Env {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo, home := filepath.Join(root, "repo"), filepath.Join(root, "home")
	write := func(rel, content string) {
		p := filepath.Join(repo, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	write("shell/aliases", "alias ll='ls -l'\n")
	write("micro/settings.json", "{\"a\": 1}\n")
	write("cmds/one.md", "one\n")
	write("secret/archive.txt", "not linked anywhere\n")
	write(manifest.FileName, `[machines.box]
tags = ["x"]

[[item]]
src = "shell/aliases"
dst = "~/.config/shell/aliases"

[[item]]
src = "micro/settings.json"
dst = "~/.config/micro/settings.json"

[[item]]
src = "cmds"
dst = "~/cmds"
`)
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Load(repo)
	if err != nil {
		t.Fatal(err)
	}
	return &Env{Home: home, Repo: repo, Machine: "box", Man: m, Link: linker.Linker{Repo: repo, Home: home}}
}

func TestEditablePath(t *testing.T) {
	e := sandboxEnv(t)
	for _, ok := range []string{"shell/aliases", "cmds/one.md", "cfgsync.toml", "cmds/../shell/aliases"} {
		if _, err := e.EditablePath(ok); err != nil {
			t.Errorf("%q should be editable: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"secret/archive.txt", // in the repo, but no item covers it
		"../outside", "cmds/../../outside", "/etc/passwd", "", ".git/config",
		"shell/aliases-evil", // shares a prefix with an item; must not match on the string
	} {
		if got, err := e.EditablePath(bad); err == nil {
			t.Errorf("%q was accepted as %q", bad, got)
		}
	}
}

func TestSaveFileGates(t *testing.T) {
	e := sandboxEnv(t)
	f, err := LoadFile(e, "shell/aliases")
	if err != nil {
		t.Fatal(err)
	}
	abs := filepath.Join(e.Repo, "shell/aliases")

	// Gate 3: a syntax error is refused and the file is untouched.
	if _, lookErr := os.Stat("/bin/zsh"); lookErr == nil {
		err = SaveFile(e, "shell/aliases", "if then fi (((\n", f.Hash)
		if err == nil {
			t.Fatal("a shell syntax error was saved")
		}
		if got, _ := os.ReadFile(abs); string(got) != f.Content {
			t.Fatal("a refused save modified the file")
		}
	}

	// A good save lands, keeps permissions, and leaves a backup of the old bytes.
	next := f.Content + "alias gs='git status'\n"
	if err := SaveFile(e, "shell/aliases", next, f.Hash); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(abs); string(got) != next {
		t.Errorf("content after save = %q", got)
	}
	if fi, _ := os.Stat(abs); fi.Mode().Perm() != 0o640 {
		t.Errorf("permissions changed to %v", fi.Mode().Perm())
	}
	backups, _ := filepath.Glob(filepath.Join(state.BackupsDir(e.Home), "*", "shell", "aliases"))
	if len(backups) != 1 {
		t.Fatalf("want 1 backup, found %v", backups)
	}
	if got, _ := os.ReadFile(backups[0]); string(got) != f.Content {
		t.Errorf("backup holds %q, want the previous content", got)
	}
	if left, _ := filepath.Glob(filepath.Join(e.Repo, "shell", ".cfgsync-save-*")); len(left) > 0 {
		t.Errorf("temp files left in the repo: %v", left)
	}

	// Gate 2: the editor's hash is now stale, so a second save from the same
	// page must not overwrite what was just written.
	err = SaveFile(e, "shell/aliases", "alias clobber=1\n", f.Hash)
	if !errors.Is(err, ErrStale) {
		t.Errorf("stale save: got %v, want ErrStale", err)
	}
	if got, _ := os.ReadFile(abs); string(got) != next {
		t.Error("a stale save overwrote the file")
	}
}

func TestSaveFileValidatesByType(t *testing.T) {
	e := sandboxEnv(t)
	f, _ := LoadFile(e, "micro/settings.json")
	if err := SaveFile(e, "micro/settings.json", "{\"a\": 1,}\n", f.Hash); err == nil {
		t.Error("invalid JSON was saved")
	}
	if err := SaveFile(e, "micro/settings.json", "{\"a\": 2}\n", f.Hash); err != nil {
		t.Errorf("valid JSON refused: %v", err)
	}

	// The raw manifest editor gets the same checks as the structured one:
	// a tie on a dst parses fine as TOML but must not be written.
	mf, _ := LoadFile(e, manifest.FileName)
	tie := mf.Content + "\n[[item]]\nsrc = \"cmds/one.md\"\ndst = \"~/cmds\"\n"
	if err := SaveFile(e, manifest.FileName, tie, mf.Hash); err == nil || !strings.Contains(Describe(err), "inconsistent") {
		t.Errorf("manifest with a dst tie: got %v", err)
	}
	// A valid manifest edit is written and e.Man follows it.
	good := strings.Replace(mf.Content, `tags = ["x"]`, `tags = ["x", "y"]`, 1)
	if err := SaveFile(e, manifest.FileName, good, mf.Hash); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(e.Man.Machines["box"].Tags, ","); got != "x,y" {
		t.Errorf("Env manifest not reloaded: tags = %q", got)
	}
}

func TestDeleteItemKeepLive(t *testing.T) {
	for _, keep := range []bool{true, false} {
		e := sandboxEnv(t)
		if _, err := Apply(e, false); err != nil {
			t.Fatal(err)
		}
		live := filepath.Join(e.Home, ".config/shell/aliases")
		if err := DeleteItem(e, 0, keep); err != nil {
			t.Fatal(err)
		}
		if len(e.Man.Items) != 2 || e.Man.Items[0].Src == "shell/aliases" {
			t.Fatalf("item not removed from manifest: %+v", e.Man.Items)
		}
		fi, err := os.Lstat(live)
		switch {
		case keep && (err != nil || fi.Mode()&os.ModeSymlink != 0):
			t.Error("keepLive: expected a real file left at the destination")
		case !keep && err == nil:
			t.Error("without keepLive: the link should be gone, not left dangling-in-waiting")
		}
		// Either way the repo copy survives.
		if !pathExists(filepath.Join(e.Repo, "shell/aliases")) {
			t.Error("DeleteItem removed the repo file")
		}
	}
}

func TestPlanAdoptRefusals(t *testing.T) {
	e := sandboxEnv(t)
	live := filepath.Join(e.Home, ".foorc")
	if err := os.WriteFile(live, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := PlanAdopt(e, live, "", []string{"not-my-tag"}, nil); err == nil {
		t.Error("adopt with a tag this machine lacks should be refused")
	}
	if _, err := PlanAdopt(e, filepath.Join(e.Repo, "secret/archive.txt"), "", nil, nil); err == nil {
		t.Error("adopting a path inside the repo should be refused")
	}
	p, err := PlanAdopt(e, live, "", []string{"x"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if p.Item.Src != "foorc" || p.Item.Dst != "~/.foorc" {
		t.Errorf("plan = %+v", p.Item)
	}
	if !pathExists(live) || pathExists(filepath.Join(e.Repo, "foorc")) {
		t.Error("PlanAdopt must not move anything")
	}
	if err := Adopt(e, p); err != nil {
		t.Fatal(err)
	}
	if got := e.Man.Items[len(e.Man.Items)-1].Src; got != "foorc" {
		t.Errorf("manifest not updated: last item is %q", got)
	}
}

func TestFromForm(t *testing.T) {
	cases := []struct{ name, submitted, onDisk, want string }{
		{"browser CRLF into an LF file", "a\r\nb\r\n", "a\nb\n", "a\nb\n"},
		{"a CRLF file round-trips untouched", "a\r\nb\r\n", "a\r\nb\r\n", "a\r\nb\r\n"},
		{"stray lone CR in an LF file", "a\r\nb\r", "a\nb\n", "a\nb\n"},
		{"already LF", "a\nb\n", "a\nb\n", "a\nb\n"},
		{"new file content, nothing on disk", "a\r\n", "", "a\n"},
	}
	for _, c := range cases {
		if got := FromForm(c.submitted, c.onDisk); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

// Extensionless shell fragments are recognised by name or by where they are
// linked, and checked in the dialect the destination names — or, when it
// names none, the login shell's.
func TestSyntaxKindFindsShellFragments(t *testing.T) {
	t.Setenv("SHELL", "/bin/bash")
	e := &Env{Man: &manifest.Manifest{Items: []manifest.Item{
		{Src: "shell", Dst: "~/.config/shell"},           // a directory of fragments
		{Src: "zfuncs", Dst: "~/.zsh/functions"},         // names its shell
		{Src: "dotfiles/rc", Dst: "~/.bashrc"},           // a startup file
		{Src: "notes/todo", Dst: "~/.config/notes/todo"}, // not shell
	}}}
	for repoRel, want := range map[string]string{
		"shell/aliases":    "bash", // login shell, since the destination names none
		"zfuncs/mkcd":      "zsh",
		"dotfiles/rc":      "bash",
		"zsh/.zshrc":       "zsh", // the file's own name says so
		"notes/todo":       "",
		"tool/config.toml": "toml",
	} {
		if got := SyntaxKind(e, repoRel, "echo hi\n"); got != want {
			t.Errorf("SyntaxKind(%s) = %q, want %q", repoRel, got, want)
		}
	}
}

// The repo's own files are left out of "recorded but unlinked"; config that
// merely resembles them is not.
func TestIsOwnFile(t *testing.T) {
	for f, want := range map[string]bool{
		manifest.FileName:          true,
		HeartbeatDir + "/box.json": true,
		".gitignore":               true,
		"README.md":                true,
		"LICENSE":                  true,
		".gitignore_global":        false, // a config file, not git's own
		"git/.gitignore":           false, // inside a config directory
		"tool/README.md":           false,
		"machines.txt":             false,
	} {
		if got := isOwnFile(f); got != want {
			t.Errorf("isOwnFile(%q) = %v, want %v", f, got, want)
		}
	}
}

// N-042: a directory holding a git repository — a clone, or a submodule or
// worktree with a .git file — is refused, since sync would commit it as an
// empty gitlink. One without is adopted as before.
func TestPlanAdoptRefusesANestedRepo(t *testing.T) {
	e := sandboxEnv(t)
	mk := func(rel string, dir bool) {
		t.Helper()
		p := filepath.Join(e.Home, rel)
		if dir {
			if err := os.MkdirAll(p, 0o755); err != nil {
				t.Fatal(err)
			}
			return
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mk("plugins/settings.json", false)
	mk("plugins/marketplaces/official/.git", true) // a clone
	mk("tool/a.toml", false)
	mk("tool/sub/.git", false) // a submodule's .git file
	mk("itself/.git", true)    // the directory is a repository
	mk("plain/a.toml", false)
	mk("plain/sub/b.toml", false)

	for dir, nested := range map[string]string{
		"plugins": "marketplaces/official", "tool": "sub", "itself": ".",
	} {
		_, err := PlanAdopt(e, filepath.Join(e.Home, dir), "", []string{"x"}, nil)
		if err == nil {
			t.Errorf("%s: adopt of a directory holding a repository was planned", dir)
			continue
		}
		if !strings.Contains(Describe(err), "repository="+nested) {
			t.Errorf("%s: error does not name %q: %s", dir, nested, Describe(err))
		}
	}
	if _, err := PlanAdopt(e, filepath.Join(e.Home, "plain"), "", []string{"x"}, nil); err != nil {
		t.Errorf("a directory without a repository was refused: %v", err)
	}
}
