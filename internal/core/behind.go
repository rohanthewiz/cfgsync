package core

import (
	"os"
	"time"

	"github.com/rohanthewiz/cfgsync/internal/gitx"
	"github.com/rohanthewiz/cfgsync/internal/state"
)

// `cfgsync behind` is the terminal's version of the web app's "behind"
// counter: a line a shell startup file prints when the repo trails its
// remote, since forgetting to pull is the usual way machines drift apart.
//
// It runs at the start of every interactive shell, which decides its shape:
//
//	shell starts ─▶ LocateRepo ─▶ Behind ──▶ notice, if commits > 0  (printed now)
//	                                     └─▶ FetchDue? ─▶ detached fetch
//	                                                      (updates the tracking
//	                                                       ref the *next* shell
//	                                                       reads)
//
// The fetch is never waited for. The notice is therefore one shell late —
// it reports what the previous fetch found — and that is the trade made for
// a startup that never waits on the network. The fetch is rate-limited to
// one per interval (FetchDue), so shells opened in a burst start one fetch
// between them, not one each.

// TrackingTimeout bounds the one local git command Behind runs. It is a
// backstop for a working tree on a hung network filesystem, not something
// an ordinary repo comes near; the first, cold run on a machine is the
// slowest seen, at about a second.
const TrackingTimeout = 3 * time.Second

// BehindReport is what `cfgsync behind` needs to decide what to print and
// whether to start a fetch.
type BehindReport struct {
	Repo     string
	Upstream string // "origin/main"; "" when there is nothing to compare against
	Commits  int    // upstream commits not in HEAD, as of the last fetch

	LastFetch        time.Time // last successful fetch or pull (FETCH_HEAD); zero if never
	LastFetchStarted time.Time // last background fetch cfgsync started; zero if never
}

// Behind reads the repo's position against its upstream from the local
// tracking ref, and when the remote was last contacted or tried. It never
// contacts the remote itself.
func Behind(repo string) (*BehindReport, error) {
	git := gitx.Repo{Dir: repo}
	t, err := git.Tracking(TrackingTimeout)
	if err != nil {
		return nil, err
	}
	r := &BehindReport{Repo: repo, Upstream: t.Upstream, Commits: t.Behind}
	r.LastFetch, r.LastFetchStarted = git.FetchTimes()
	return r, nil
}

// FetchDue reports whether a background fetch should start now: there is an
// upstream to fetch from, and neither a fetch nor a started attempt is more
// recent than every.
//
// Both times count. A successful fetch by anything — the web app's
// background fetch, a sync, a `git pull` typed by hand — makes another one
// pointless. And an attempt that failed still counts, or an offline machine
// would start a doomed fetch with every shell (see gitx.fetchMarker).
//
// every <= 0 means a fetch on every call, the caller having asked for it.
func (r *BehindReport) FetchDue(every time.Duration, now time.Time) bool {
	if r.Upstream == "" {
		return false
	}
	last := r.LastFetch
	if r.LastFetchStarted.After(last) {
		last = r.LastFetchStarted
	}
	return now.Sub(last) >= every
}

// MarkFetchStarted records that a background fetch for repo starts now. A
// caller that gets an error must not start the fetch: see
// gitx.Repo.MarkFetchStarted.
func MarkFetchStarted(repo string) error {
	return gitx.Repo{Dir: repo}.MarkFetchStarted()
}

// BackgroundFetch is the fetch `cfgsync behind` starts, run in a detached
// process of its own. It is the web app's fetch: it cannot prompt, and it
// is killed along with everything it started at FetchTimeout, so a remote
// that accepts the connection and then says nothing cannot leave it running.
func BackgroundFetch(repo string) error {
	return gitx.Repo{Dir: repo}.Fetch(FetchTimeout)
}

// LocateRepo finds the config repo by the same rules as Open —
//
//	repoFlag  >  $CFGSYNC_REPO  >  walk up from cwd  >  last used
//
// but for a caller that needs nothing else, and it differs from Open in what
// it leaves alone:
//
//   - Local state is opened only for the last step, when the others have
//     not answered. A shell starts in $HOME, where the cwd walk finds no
//     repo, so in practice that step is reached; but a startup file that
//     sets CFGSYNC_REPO skips the database, its lock and its replay
//     entirely.
//   - Nothing is written. Open records the repo it found as "last used";
//     doing that from every shell would be a write, under the state lock,
//     at every startup, for a value that only changes when a command runs
//     inside some other repo.
//   - Nothing else is loaded. The manifest and the machine's name are what
//     Open spends most of its effort on, and neither has any bearing on
//     whether the repo is behind its remote. A manifest with a typo, in
//     particular, must not turn into an error at every shell startup.
//
// An explicit choice (the flag or the variable) that is wrong is an error,
// as with Open: falling through to the last-used repo would answer for a
// repo that was not asked about.
func LocateRepo(repoFlag string) (string, error) {
	if repoFlag != "" || os.Getenv("CFGSYNC_REPO") != "" {
		return findRepo(repoFlag, nil)
	}
	// With no store, findRepo stops after the cwd walk; its error is then
	// the "could not find a config repo" every later dead end returns too.
	dir, notFound := findRepo("", nil)
	if notFound == nil {
		return dir, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", notFound // no home, so no state to ask
	}
	// state.Open creates the database when there is none. Checking first
	// keeps a machine that has never run any other cfgsync command — the
	// startup line arrives with a synced .zshrc before cfgsync is set up —
	// from getting a state directory out of a read.
	path := state.DefaultPath(home)
	if _, err := os.Stat(path); err != nil {
		return "", notFound
	}
	st, err := state.Open(path)
	if err != nil {
		return "", err
	}
	defer st.Close()
	return findRepo("", st)
}
