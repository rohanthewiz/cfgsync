package web

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rohanthewiz/cfgsync/internal/core"
	"github.com/rohanthewiz/cfgsync/internal/gitx"
	"github.com/rohanthewiz/cfgsync/internal/linker"
	"github.com/rohanthewiz/cfgsync/internal/manifest"
	"github.com/rohanthewiz/logger"
	"github.com/rohanthewiz/rweb"
)

// Live updates. The pages are server-rendered and complete without script;
// this file is what makes them a control panel rather than a set of
// snapshots. One SSE stream per tab (/events) carries:
//
//	pulse    the top bar's numbers — branch, dirty, ahead/behind, pending
//	changed  "something on disk moved" — pages reload themselves when idle
//	job      a sync started or finished
//	log      a server log line, for the Settings page's live tail
//
// Who produces them:
//
//	watcher goroutine ── every 3 s, while a tab is connected: fingerprint
//	      │                 the repo + links
//	      │                 changed? ──▶ refreshPulse ──▶ hub: pulse, changed
//	      └── every N min (if auto-fetch is on): git fetch ──▶ (same)
//	jobs ──────────────── start/finish ──▶ hub: job, then refreshPulse
//	logger LogChan hook ─ each line ──▶ ring buffer + hub: log
//
// The watcher never holds the server lock to *decide* whether anything
// changed (the fingerprint needs no Env); it takes it, with TryLock, only to
// recompute the pulse, and skips the round if a request or a sync holds it.

// pulse is the live summary behind the top bar.
type pulse struct {
	At          time.Time
	Machine     string
	Branch      string
	HasUpstream bool
	Dirty       int
	Ahead       int
	Behind      int
	Pending     int
	// NameUnknown is set when this machine's name could not be read from
	// state (core.Env.IdentityErr). Pending is then counted under the
	// hostname, a guess, and apply refuses to make a plan — so the count is
	// shown as "?" rather than as a number nobody can act on.
	NameUnknown bool
	LastFetch   time.Time
	Rebase      bool
	Err         string // why the last refresh failed, if it did
}

// pendingText is the pending count as shown: the number, or "?" while the
// machine's name is unknown (see NameUnknown).
func (p pulse) pendingText() string {
	if p.NameUnknown {
		return "?"
	}
	return strconv.Itoa(p.Pending)
}

// pulseJSON is what the browser gets: pre-worded, so the script stays dumb.
// "pending" is "?" rather than a number while the name is unknown; ui.js
// writes it as text, and "?" > 0 is false, so the pill loses its warning
// tone along with the guessed count.
func (p pulse) json(job *job) map[string]any {
	var pending any = p.Pending
	if p.NameUnknown {
		pending = "?"
	}
	m := map[string]any{
		"machine": p.Machine, "branch": p.Branch, "upstream": p.HasUpstream,
		"dirty": p.Dirty, "ahead": p.Ahead, "behind": p.Behind, "pending": pending,
		"fetched": core.Ago(p.LastFetch), "rebase": p.Rebase, "err": p.Err,
	}
	if job != nil {
		m["job"], m["jobTitle"] = job.key, job.title
	}
	return m
}

func (srv *server) getPulse() pulse {
	srv.pulseMu.RLock()
	defer srv.pulseMu.RUnlock()
	return srv.pulse
}

// refreshPulse recomputes the pulse from disk. It needs an Env (the machine
// name may come from the state database), so it takes the server lock — but
// only if it is free: a request in progress will be followed by another
// watcher round, and a running sync refreshes the pulse when it ends.
func (srv *server) refreshPulse() {
	if !srv.mu.TryLock() {
		return
	}
	p := srv.computePulse()
	srv.mu.Unlock()

	srv.pulseMu.Lock()
	srv.pulse = p
	srv.pulseMu.Unlock()
	srv.hub.BroadcastAny("pulse", p.json(srv.runningJob()))
}

// computePulse does the work; the caller holds srv.mu.
func (srv *server) computePulse() pulse {
	p := pulse{At: time.Now()}
	e, err := core.Open(srv.opts.RepoFlag)
	if err != nil {
		p.Err = core.Describe(err)
		return p
	}
	defer e.Close()
	p.Machine = e.Machine
	p.NameUnknown = e.IdentityErr != nil
	git := gitx.Repo{Dir: e.Repo}
	if info, err := git.Status(false, 0); err == nil {
		p.Branch, p.HasUpstream = info.Branch, info.HasUpstream
		p.Dirty, p.Ahead, p.Behind = len(info.Dirty), info.Ahead, info.Behind
	}
	p.LastFetch = git.LastFetch()
	p.Rebase = git.RebaseInProgress()
	if items, err := core.ItemStatuses(e, e.Machine); err == nil {
		p.Pending = core.PendingCount(e, items)
	} else {
		p.Err = core.Describe(err)
	}
	return p
}

// fingerprint hashes everything whose change should update the pulse: the
// manifest, git's view of the tree (porcelain status with the branch line,
// which carries ahead/behind), the last fetch, and what sits at every item's
// destination. It needs no lock and no state database, so it can run every
// few seconds without getting in anyone's way.
//
// `--no-optional-locks` keeps the status from refreshing the index — which
// would take index.lock and could collide with a sync's own git commands.
func (srv *server) fingerprint() string {
	h := sha256.New()
	repo := srv.repo
	stat := func(p string) {
		if fi, err := os.Stat(p); err == nil {
			fmt.Fprintf(h, "%s %d %d\n", p, fi.Size(), fi.ModTime().UnixNano())
		}
	}
	stat(filepath.Join(repo, manifest.FileName))
	stat(filepath.Join(repo, ".git", "FETCH_HEAD"))
	stat(filepath.Join(repo, ".git", "HEAD"))

	if out, err := gitx.StatusFingerprint(repo); err == nil {
		h.Write([]byte(out))
	}
	if m, err := manifest.Load(repo); err == nil {
		l := linker.Linker{Repo: repo, Home: srv.home}
		for _, it := range m.Items {
			dst := l.ExpandDst(it.Dst)
			if fi, err := os.Lstat(dst); err == nil {
				target, _ := os.Readlink(dst)
				fmt.Fprintf(h, "%s %v %s\n", dst, fi.Mode(), target)
			} else {
				fmt.Fprintf(h, "%s absent\n", dst)
			}
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// watch is the background loop described at the top of this file.
//
// It idles while no tab is connected. Everything it produces goes out over
// the hub, so with nobody listening a round would be a `git status`, a
// state read (the settings) and a stat of every link every 3 s for no one;
// a server left running in the background did that all day. The optional
// auto-fetch idles too: it exists so a page's "behind" is current, and
// with no page open there is nothing to keep current — the next page
// rendered says how old its fetch is.
//
// Waking up needs care. A tab connects just after its page was rendered
// from disk, so the page itself is current, but its top bar came from the
// cached pulse, which went stale while the watcher idled. The first round
// after idling therefore refreshes the pulse if anything changed, and does
// not send "changed": that would make the page that just loaded reload.
func (srv *server) watch() {
	last := srv.fingerprint()
	var lastFetch time.Time
	idle := false
	tick := time.NewTicker(3 * time.Second)
	defer tick.Stop()
	for range tick.C {
		if srv.hub.ClientCount() == 0 {
			idle = true
			continue
		}
		waking := idle
		idle = false

		// Optional periodic fetch, so "behind" is current without anyone
		// pressing a button. It contacts the network, so it is off by default
		// and only ever runs when nothing else holds the lock.
		if mins := srv.settings().AutoFetch; mins > 0 && time.Since(lastFetch) >= time.Duration(mins)*time.Minute {
			if srv.mu.TryLock() {
				err := (gitx.Repo{Dir: srv.repo}).Fetch(core.FetchTimeout)
				srv.mu.Unlock()
				lastFetch = time.Now()
				if err != nil {
					logger.Warn("auto-fetch failed", "error", core.Describe(err))
				} else {
					logger.Debug("auto-fetch ok")
				}
			}
		}
		fp := srv.fingerprint()
		if fp == last {
			continue
		}
		last = fp
		srv.refreshPulse()
		if waking {
			continue // see above: the pulse was the only stale part
		}
		srv.hub.BroadcastAny("changed", map[string]any{"at": time.Now().Format(time.TimeOnly)})
	}
}

// ── server log ───────────────────────────────────────────────────────────

// logRing keeps the last lines the logger produced, for the Settings page.
// It is fed by the logger's LogChan hook, whose sends never block (a full
// channel drops the line), so logging can never stall a request.
type logRing struct {
	mu    sync.Mutex
	lines []string
	max   int
}

func (r *logRing) add(line string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lines = append(r.lines, line)
	if len(r.lines) > r.max {
		r.lines = r.lines[len(r.lines)-r.max:]
	}
}

func (r *logRing) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.lines...)
}

// initLogging starts the logger with a channel hook and a goroutine that
// moves each line into the ring and out to every open Settings page.
func (srv *server) initLogging() {
	ch := make(chan string, 256)
	logger.InitLog(logger.LogConfig{
		Formatter:  "text",
		LogLevel:   "info",
		LogChanCfg: logger.LogChanCfg{Enabled: true, Ch: ch, LogLevel: "debug"},
	})
	go func() {
		for line := range ch {
			line = strings.TrimRight(line, "\n")
			srv.logs.add(line)
			srv.hub.BroadcastAny("log", line)
		}
	}()
}

// requestLog is middleware recording what changed things, and failures.
// GETs that succeed are the bulk of traffic and say nothing worth keeping.
func (srv *server) requestLog(ctx rweb.Context) error {
	start := time.Now()
	err := ctx.Next()
	req := ctx.Request()
	status := ctx.Response().Status()
	if req.Method() != "GET" || status >= 400 || err != nil {
		args := []any{"method", req.Method(), "path", req.Path(), "status", fmt.Sprint(status),
			"ms", fmt.Sprint(time.Since(start).Milliseconds())}
		switch {
		case err != nil:
			logger.LogErr(err, args...)
		case status >= 500:
			logger.Error("request failed", args...)
		case status >= 400:
			logger.Warn("request refused", args...)
		default:
			logger.Info("action", args...)
		}
	}
	return err
}

// ── palette ──────────────────────────────────────────────────────────────

// paletteEntry is one destination in the command palette.
type paletteEntry struct {
	Label string `json:"label"`
	Hint  string `json:"hint"`
	Href  string `json:"href"`
	Kind  string `json:"kind"` // page, item, machine, action
}

// palette lists every page, item and machine, so ⌘K can jump anywhere. It
// is fetched once per palette opening; the list is small (tens of entries).
func palette(ctx rweb.Context, e *core.Env) error {
	var out []paletteEntry
	for _, g := range navGroups {
		for _, n := range g.items {
			out = append(out, paletteEntry{Label: n.label, Hint: g.title, Href: n.href, Kind: "page"})
		}
	}
	out = append(out,
		paletteEntry{Label: "Check remote (fetch)", Hint: "action", Href: "/git?fetch=1", Kind: "action"},
		paletteEntry{Label: "Apply — preview", Hint: "action", Href: "/#plan", Kind: "action"},
		paletteEntry{Label: "Sync now — review first", Hint: "action", Href: "/sync", Kind: "action"},
		paletteEntry{Label: "Add an item", Hint: "action", Href: "/items/new", Kind: "action"},
		paletteEntry{Label: "What-if: simulate a machine", Hint: "action", Href: "/matrix#whatif", Kind: "action"},
	)
	for i, it := range e.Man.Items {
		out = append(out, paletteEntry{Label: it.Src, Hint: e.ShortDst(it.Dst), Href: fmt.Sprintf("/items/%d", i), Kind: "item"})
	}
	names := make([]string, 0, len(e.Man.Machines))
	for n := range e.Man.Machines {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		out = append(out, paletteEntry{Label: n, Hint: "machine · " + strings.Join(e.Man.Machines[n].Tags, ", "),
			Href: "/machines#m-" + n, Kind: "machine"})
	}
	return ctx.WriteJSON(out)
}
