package core

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Every credential-shaped fixture below is assembled at run time from pieces.
// Written out whole, this file would be stopped by the check it tests the
// first time it was synced — and the marker that excuses a line would then be
// sitting on exactly the lines meant to prove the rules fire.
var (
	fakeGitHub = "ghp_" + strings.Repeat("a1B2", 9)
	fakeAWS    = "AKIA" + strings.Repeat("Q7", 8)
	fakePEM    = "-----BEGIN " + "OPENSSH PRIVATE KEY-----"
	fakeURL    = "https://x-token-auth:" + strings.Repeat("Zk9", 8) + "@bitbucket.org/ro/cfg.git"
)

// patchOf wraps added lines in the smallest patch ScanPatch understands,
// starting at line 10 of the named file.
func patchOf(file string, added ...string) string {
	var b strings.Builder
	b.WriteString("diff --git a/" + file + " b/" + file + "\n--- a/" + file + "\n+++ b/" + file + "\n")
	b.WriteString("@@ -9,0 +10," + itoa(len(added)) + " @@\n")
	for _, l := range added {
		b.WriteString("+" + l + "\n")
	}
	return b.String()
}

func TestScanPatchRules(t *testing.T) {
	cases := []struct {
		name string
		line string
		rule string // "" = must not hit
	}{
		{"github token", "export GH=" + fakeGitHub, "GitHub token"},
		{"aws key id", "aws_access_key_id = " + fakeAWS, "AWS access key id"},
		{"private key", fakePEM, "private key"},
		{"url credentials", "\turl = " + fakeURL, "credentials in a URL"},
		{"generic assignment", `api_key: "9f8e7d6c5b4a3f2e1d0c"`, "secret assigned to a key"},

		// The shapes the vetting exists for. Each of these is a line that
		// occurs in real config files and their docs.
		{"url placeholder", "scan for `https://user:pass@host/x`", ""},
		{"url with variable", `git clone https://$USER:$TOKEN@github.com/x/y`, ""},
		{"url with port, no userinfo", "proxy = http://127.0.0.1:7420/ or a@b", ""},
		{"assignment from a call", "token = strings.TrimSpace(tokenFromKeychain1(x))", ""},
		{"assignment from a variable", "export GITHUB_TOKEN=$(security find-generic-password -w)", ""},
		{"word-only value", "password = correcthorsebattery", ""},
		{"public cert", "-----BEGIN CERTIFICATE-----", ""},
		{"allow marker", "export GH=" + fakeGitHub + " # " + AllowMarker, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			hits := ScanPatch("staged", patchOf("shell/layers/work", c.line))
			switch {
			case c.rule == "" && len(hits) > 0:
				t.Fatalf("unexpected hit: %+v", hits[0])
			case c.rule != "" && (len(hits) != 1 || hits[0].Rule != c.rule):
				t.Fatalf("want one %q hit, got %+v", c.rule, hits)
			}
		})
	}
}

// The excerpt is what gets printed, and printed output ends up in transcripts.
func TestScanPatchRedacts(t *testing.T) {
	hits := ScanPatch("staged", patchOf("f", "export GH="+fakeGitHub, "url = "+fakeURL))
	if len(hits) != 2 {
		t.Fatalf("want 2 hits, got %+v", hits)
	}
	for _, h := range hits {
		if strings.Contains(h.Excerpt, fakeGitHub) || strings.Contains(h.Excerpt, strings.Repeat("Zk9", 8)) {
			t.Errorf("excerpt leaks the secret: %q", h.Excerpt)
		}
		if !strings.Contains(h.Excerpt, "chars]") {
			t.Errorf("excerpt does not show the redaction: %q", h.Excerpt)
		}
	}
	// For a URL only the password is the secret; the host is what tells the
	// reader which credential to go and revoke.
	if !strings.Contains(hits[1].Excerpt, "@bitbucket.org") {
		t.Errorf("URL excerpt lost its host: %q", hits[1].Excerpt)
	}
}

func TestScanPatchStructure(t *testing.T) {
	patch := strings.Join([]string{
		"commit 1a2b3c4",
		"diff --git a/notes b/notes",
		"--- a/notes",
		"+++ b/notes",
		"@@ -4 +4,0 @@",
		"-export OLD=" + fakeGitHub,                 // removed lines are not outgoing content
		"@@ -20,0 +20,3 @@ some context " + fakeAWS, // nor is a hunk header's context
		"+first",
		"+commit to memory: " + fakeAWS, // content that looks like a header
		"+third",
		"\\ No newline at end of file",
		"commit 5d6e7f8",
		"diff --git a/certs/work.p12 b/certs/work.p12",
		"Binary files /dev/null and b/certs/work.p12 differ",
		"diff --git a/old.p12 b/old.p12",
		"Binary files a/old.p12 and /dev/null differ", // deleting one is fine
		"diff --git a/gone b/gone",
		"--- a/gone",
		"+++ /dev/null",
		"@@ -1 +0,0 @@",
		"-" + fakePEM,
	}, "\n")

	hits := ScanPatch("unpushed", patch)
	if len(hits) != 2 {
		t.Fatalf("want 2 hits, got %d: %+v", len(hits), hits)
	}
	if h := hits[0]; h.Source != "commit 1a2b3c4" || h.File != "notes" || h.Line != 21 {
		t.Errorf("line hit misplaced: %+v", h)
	}
	if h := hits[1]; h.Source != "commit 5d6e7f8" || h.File != "certs/work.p12" || h.Line != 0 ||
		!strings.Contains(h.Rule, "key store") {
		t.Errorf("file hit wrong: %+v", h)
	}
}

// End to end against a real repo: the two things ScanPatch alone cannot show
// are that a brand-new file is seen once staged, and that a secret added in
// one unpushed commit and deleted in the next is still reported.
func TestStagedAndUnpushedSecrets(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo, remote := filepath.Join(root, "repo"), filepath.Join(root, "remote.git")
	git := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		// Isolated from the developer's own config: no global aliases,
		// hooks, signing, or diff drivers, and a fixed identity.
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write := func(rel, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, rel), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	git(root, "init", "-q", "--bare", "-b", "main", remote)
	git(root, "init", "-q", "-b", "main", repo)
	git(repo, "remote", "add", "origin", remote)
	write("aliases", "alias ll='ls -l'\n")
	git(repo, "add", "--all")
	git(repo, "commit", "-q", "-m", "base")
	git(repo, "push", "-q", "-u", "origin", "main")
	e := &Env{Repo: repo}

	// Clean tree, nothing unpushed.
	if hits, err := StagedSecrets(e); err != nil || len(hits) != 0 {
		t.Fatalf("clean repo: hits=%+v err=%v", hits, err)
	}
	if hits, err := UnpushedSecrets(e); err != nil || len(hits) != 0 {
		t.Fatalf("clean repo, unpushed: hits=%+v err=%v", hits, err)
	}

	// A new, untracked file: invisible to `git diff`, visible once staged.
	write("work-layer", "# work\nexport GH="+fakeGitHub+"\n")
	git(repo, "add", "--all")
	hits, err := StagedSecrets(e)
	if err != nil || len(hits) != 1 || hits[0].File != "work-layer" || hits[0].Line != 2 {
		t.Fatalf("staged new file: hits=%+v err=%v", hits, err)
	}

	// Commit it, then "fix" it in a second commit. The net diff against the
	// remote is now clean; the history that would be pushed is not.
	git(repo, "commit", "-q", "-m", "add layer")
	write("work-layer", "# work\n")
	git(repo, "commit", "-q", "-am", "remove token")
	hits, err = UnpushedSecrets(e)
	if err != nil || len(hits) != 1 || !strings.HasPrefix(hits[0].Source, "commit ") {
		t.Fatalf("unpushed add-then-remove: hits=%+v err=%v", hits, err)
	}
	git(repo, "push", "-q")

	// A merge whose conflict was resolved by hand, with a token typed into
	// the resolution. Neither parent has the token, so only the merge's own
	// patch can show it — and plain `git log -p` prints none for a merge.
	git(repo, "checkout", "-q", "-b", "side")
	write("aliases", "alias ll='ls -la'\n")
	git(repo, "commit", "-q", "-am", "side")
	git(repo, "checkout", "-q", "main")
	write("aliases", "alias ll='ls -lh'\n")
	git(repo, "commit", "-q", "-am", "main")
	cmd := exec.Command("git", "merge", "-q", "side")
	cmd.Dir = repo
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	if err := cmd.Run(); err == nil {
		t.Fatal("merge was expected to conflict")
	}
	write("aliases", "alias ll='ls -lah'\nexport GH="+fakeGitHub+"\n")
	git(repo, "commit", "-q", "-am", "merge side")
	hits, err = UnpushedSecrets(e)
	if err != nil || len(hits) != 1 || hits[0].File != "aliases" || hits[0].Line != 2 {
		t.Fatalf("unpushed merge resolution: hits=%+v err=%v", hits, err)
	}
}
