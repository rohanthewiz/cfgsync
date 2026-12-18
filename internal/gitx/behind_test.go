package gitx

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// trackedRepo is testRepo plus a bare remote it tracks as origin/main, and a
// second clone that can push commits this one has not fetched.
func trackedRepo(t *testing.T) (repo Repo, git func(args ...string) string, pushFromOther func(name string)) {
	t.Helper()
	repo, git = testRepo(t)
	remote := filepath.Join(t.TempDir(), "remote.git")
	git("clone", "-q", "--bare", repo.Dir, remote)
	git("remote", "add", "origin", remote)
	git("fetch", "-q", "origin")
	git("branch", "-q", "-u", "origin/main")
	other := filepath.Join(t.TempDir(), "other")
	git("clone", "-q", remote, other)
	pushFromOther = func(name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(other, name), []byte(name+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		git("-C", other, "add", name)
		git("-C", other, "commit", "-q", "-m", name)
		git("-C", other, "push", "-q")
	}
	return repo, git, pushFromOther
}

// Tracking counts from the local tracking ref only: a push elsewhere is
// invisible until a fetch, and every "nothing to compare against" state
// comes back as no upstream rather than as an error.
func TestTracking(t *testing.T) {
	repo, git, pushFromOther := trackedRepo(t)

	tr, err := repo.Tracking(5 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if tr != (Tracking{Upstream: "origin/main"}) {
		t.Fatalf("current: %+v, want origin/main and no counts", tr)
	}

	pushFromOther("a")
	pushFromOther("b")
	if tr, _ = repo.Tracking(5 * time.Second); tr.Behind != 0 {
		t.Errorf("before a fetch: behind %d, want 0 — Tracking must not contact the remote", tr.Behind)
	}
	git("fetch", "-q")
	if tr, _ = repo.Tracking(5 * time.Second); tr != (Tracking{Upstream: "origin/main", Behind: 2}) {
		t.Errorf("after a fetch: %+v, want origin/main, behind 2", tr)
	}

	// A detached HEAD — also what a stopped rebase looks like.
	git("checkout", "-q", "--detach")
	if tr, err = repo.Tracking(5 * time.Second); err != nil || tr != (Tracking{}) {
		t.Errorf("detached: %+v, %v; want no upstream and no error", tr, err)
	}
	git("checkout", "-q", "main")

	// An upstream still configured, but whose ref is gone: git names it in
	// branch.upstream, and there is still nothing to count against.
	git("update-ref", "-d", "refs/remotes/origin/main")
	if tr, err = repo.Tracking(5 * time.Second); err != nil || tr != (Tracking{}) {
		t.Errorf("upstream ref gone: %+v, %v; want no upstream and no error", tr, err)
	}
}

// Tracking runs from every shell's startup, possibly while a sync is
// committing. Plain `git status` refreshes a stale index by rewriting it
// under index.lock; Tracking must not, or that sync's `git add` could meet
// the lock. A tracked file with new stat data and the same content is what
// makes status want to refresh.
func TestTrackingLeavesTheIndexAlone(t *testing.T) {
	repo, git := testRepo(t)
	index := filepath.Join(repo.Dir, ".git", "index")
	touch := func() {
		later := time.Now().Add(10 * time.Second) // unlike what the index recorded
		if err := os.Chtimes(filepath.Join(repo.Dir, "f"), later, later); err != nil {
			t.Fatal(err)
		}
	}
	read := func() []byte {
		b, err := os.ReadFile(index)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	touch()
	before := read()
	if _, err := repo.Tracking(5 * time.Second); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, read()) {
		t.Error("Tracking rewrote the index")
	}

	// The control: without the guard, git does rewrite it here. If this
	// git does not, the assertion above proved nothing.
	git("status", "--porcelain")
	if bytes.Equal(before, read()) {
		t.Skip("this git did not refresh the index on a plain status either; nothing to compare")
	}
}

// The shortcut that skips `git rev-parse --git-path` must name the files git
// itself would, or the rate limit would read a FETCH_HEAD git never writes.
func TestGitPathsQuickMatchesGit(t *testing.T) {
	repo, _ := testRepo(t)
	names := []string{"FETCH_HEAD", fetchMarker}
	quick, slow := repo.gitPathsQuick(names...), repo.gitPaths(names...)
	for i := range names {
		if filepath.Clean(quick[i]) != filepath.Clean(slow[i]) || quick[i] == "" {
			t.Errorf("%s: quick %q, git %q", names[i], quick[i], slow[i])
		}
	}
}

// FetchTimes reports a successful fetch and a started one separately, so the
// rate limit can count a failed attempt; MarkFetchStarted sets only the
// second.
func TestFetchTimes(t *testing.T) {
	repo, git, _ := trackedRepo(t)
	if err := os.Remove(filepath.Join(repo.Dir, ".git", "FETCH_HEAD")); err != nil {
		t.Fatal(err) // trackedRepo fetched; start from "never"
	}
	if f, s := repo.FetchTimes(); !f.IsZero() || !s.IsZero() {
		t.Fatalf("never fetched: %v, %v; want both zero", f, s)
	}

	start := time.Now().Add(-time.Second) // filesystem mtimes may be coarse
	if err := repo.MarkFetchStarted(); err != nil {
		t.Fatal(err)
	}
	if f, s := repo.FetchTimes(); !f.IsZero() || s.Before(start) {
		t.Errorf("after marking: fetched %v, started %v; want zero and now", f, s)
	}

	git("fetch", "-q")
	if f, _ := repo.FetchTimes(); f.Before(start) {
		t.Errorf("after a fetch: fetched %v, want now", f)
	}
	// Git ignores what it does not know in its directory, so the marker
	// must not show up as a change to the working tree.
	if info, err := repo.Status(false, 0); err != nil || len(info.Dirty) != 0 {
		t.Errorf("status after marking: dirty %q, %v; want clean", info.Dirty, err)
	}
}
