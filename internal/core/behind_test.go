package core

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/rohanthewiz/cfgsync/internal/state"
)

// The rate limit: the later of a successful fetch and a started one counts,
// and with no upstream there is nothing to fetch for.
func TestFetchDue(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	for _, c := range []struct {
		name             string
		upstream         string
		fetched, started time.Time
		every            time.Duration
		want             bool
	}{
		{"never fetched", "origin/main", time.Time{}, time.Time{}, time.Hour, true},
		{"fetched recently", "origin/main", ago(10 * time.Minute), time.Time{}, time.Hour, false},
		{"fetched long ago", "origin/main", ago(2 * time.Hour), time.Time{}, time.Hour, true},
		// An attempt that failed (FETCH_HEAD not rewritten) still counts, or
		// an offline machine would start one with every shell.
		{"attempt recently, fetch long ago", "origin/main", ago(2 * time.Hour), ago(5 * time.Minute), time.Hour, false},
		{"both long ago", "origin/main", ago(3 * time.Hour), ago(2 * time.Hour), time.Hour, true},
		{"exactly the interval", "origin/main", ago(time.Hour), time.Time{}, time.Hour, true},
		{"every 0: always", "origin/main", now, now, 0, true},
		{"no upstream", "", time.Time{}, time.Time{}, time.Hour, false},
	} {
		r := &BehindReport{Upstream: c.upstream, LastFetch: c.fetched, LastFetchStarted: c.started}
		if got := r.FetchDue(c.every, now); got != c.want {
			t.Errorf("%s: FetchDue = %v, want %v", c.name, got, c.want)
		}
	}
}

// LocateRepo answers by Open's rules but runs at every shell startup, so it
// must not create local state, must not write to it, and must not need it
// when the repo is named or found from the working directory.
func TestLocateRepo(t *testing.T) {
	home, repo := openSandbox(t) // sets HOME and CFGSYNC_REPO
	db := state.DefaultPath(home)
	t.Chdir(home) // where a shell starts: no repo above it

	// Named by the environment: found, and no database appears.
	if got, err := LocateRepo(""); err != nil || got != repo {
		t.Fatalf("CFGSYNC_REPO: %q, %v; want %q", got, err, repo)
	}
	// Named but wrong: an error, not a fall-through to some other repo.
	if _, err := LocateRepo(filepath.Join(home, "nope")); err == nil {
		t.Error("a wrong --repo was not an error")
	}

	// Not named, nothing above cwd, no database yet: not found, and still
	// no database — a read must not create one.
	t.Setenv("CFGSYNC_REPO", "")
	if _, err := LocateRepo(""); err == nil {
		t.Error("found a repo with nothing to find it by")
	}
	if _, err := os.Stat(db); !os.IsNotExist(err) {
		t.Fatalf("LocateRepo created local state (stat: %v)", err)
	}

	// Found from the working directory, below the repo's top.
	t.Chdir(filepath.Join(repo, "shell"))
	if got, err := LocateRepo(""); err != nil || got != repo {
		t.Errorf("from inside: %q, %v; want %q", got, err, repo)
	}

	// The last-used repo, from state, as the last resort.
	t.Chdir(home)
	st, err := state.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Set(state.KeyRepo, repo); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(db)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := LocateRepo(""); err != nil || got != repo {
		t.Errorf("last used: %q, %v; want %q", got, err, repo)
	}
	if after, _ := os.ReadFile(db); string(after) != string(before) {
		t.Error("LocateRepo wrote to local state")
	}
}

// Behind end to end against a real remote: the count is the tracking ref's
// (so a push elsewhere shows only after a fetch), and the fetch times come
// back for the rate limit.
func TestBehind(t *testing.T) {
	e, other, git := syncSandbox(t)
	mustWrite(t, filepath.Join(other, "new"), "x\n")
	git(other, "add", "new")
	git(other, "commit", "-q", "-m", "elsewhere")
	git(other, "push", "-q")

	r, err := Behind(e.Repo)
	if err != nil {
		t.Fatal(err)
	}
	if r.Upstream != "origin/main" || r.Commits != 0 || !r.LastFetch.IsZero() {
		t.Fatalf("before a fetch: %+v; want origin/main, 0 behind, never fetched", r)
	}
	if !r.FetchDue(time.Hour, time.Now()) {
		t.Error("never fetched, yet no fetch due")
	}

	if err := BackgroundFetch(e.Repo); err != nil {
		t.Fatal(err)
	}
	if r, err = Behind(e.Repo); err != nil {
		t.Fatal(err)
	}
	if r.Commits != 1 || r.LastFetch.IsZero() || r.FetchDue(time.Hour, time.Now()) {
		t.Errorf("after a fetch: %+v; want 1 behind, a fetch time, and no fetch due", r)
	}
}
