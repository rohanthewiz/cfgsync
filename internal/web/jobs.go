package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rohanthewiz/cfgsync/internal/core"
	"github.com/rohanthewiz/cfgsync/internal/state"
	"github.com/rohanthewiz/logger"
	"github.com/rohanthewiz/rweb"
)

// Jobs are operations too long for a request: today, a sync, which pulls and
// pushes over the network. A job runs in its own goroutine and the browser
// watches it over SSE.
//
//	POST /sync/run ──▶ startJob ──▶ goroutine: lock srv.mu, open Env, core.Sync
//	      │ 303                                   │ every line, phase, hit
//	      ▼                                       ▼
//	GET /jobs/<key>  (renders the events so far)  job.emit ──▶ each subscriber
//	      │ script                                │
//	      ▼                                       ▼ at the end
//	GET /jobs/<key>/stream?after=<seq>     state.SaveJob (transcript in bytdb)
//
// Every event gets a sequence number and is kept for the job's life. A page
// renders the events it has, then asks the stream for those after its last,
// so a tab opened late — or reconnecting after a blip — misses nothing and
// shows nothing twice.
//
// One job at a time. It holds the server lock for its whole run, as any
// request would; ordinary pages wait briefly for it and then show a "busy"
// page linking here (see page() in server.go) rather than hanging.

// jobEvent is one entry of a job's log.
type jobEvent struct {
	Seq   int       `json:"seq"`
	Kind  string    `json:"kind"`            // line, phase, hits, apply, done
	Text  string    `json:"text,omitempty"`  // line: output; done: summary
	Phase string    `json:"phase,omitempty"` // phase
	State string    `json:"state,omitempty"` // phase: running/done/…; done: ok/failed/stopped
	Note  string    `json:"note,omitempty"`
	Hits  []hitView `json:"hits,omitempty"`
	At    time.Time `json:"-"`
}

// hitView is a secrets-check hit as the browser shows it. The excerpt is
// already redacted by core; nothing here ever holds the matched secret.
type hitView struct {
	Source  string `json:"source"`
	Where   string `json:"where"`
	Rule    string `json:"rule"`
	Excerpt string `json:"excerpt"`
}

func hitViews(hits []core.SecretHit) []hitView {
	out := make([]hitView, len(hits))
	for i, h := range hits {
		where := h.File
		if h.Line > 0 {
			where += ":" + strconv.Itoa(h.Line)
		}
		out[i] = hitView{Source: h.Source, Where: where, Rule: h.Rule, Excerpt: h.Excerpt}
	}
	return out
}

type job struct {
	key, kind, title string
	started          time.Time

	mu       sync.Mutex
	events   []jobEvent
	subs     []chan any
	done     bool
	status   string // ok, failed, stopped
	summary  string
	finished time.Time
	phases   map[string]jobEvent // latest phase event per phase, for rendering
	partial  bytes.Buffer        // output not yet ended by a newline
}

func newJob(kind, title string) *job {
	now := time.Now()
	return &job{
		// The key is a timestamp: unique enough for one person's jobs, sorts
		// by time, and reads as a date in a URL.
		key:     now.Format("20060102-150405.000"),
		kind:    kind,
		title:   title,
		started: now,
		phases:  map[string]jobEvent{},
	}
}

// emit appends an event and fans it out. Sends never block: a subscriber
// whose buffer is full misses live events, but the page it belongs to can
// always recover them by reconnecting with ?after=, since nothing is ever
// dropped from j.events.
func (j *job) emit(ev jobEvent) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.emitLocked(ev)
}

func (j *job) emitLocked(ev jobEvent) {
	ev.Seq, ev.At = len(j.events)+1, time.Now()
	j.events = append(j.events, ev)
	if ev.Kind == "phase" {
		j.phases[ev.Phase] = ev
	}
	payload, _ := json.Marshal(ev)
	for _, ch := range j.subs {
		select {
		case ch <- string(payload):
		default:
		}
	}
}

// Write makes the job an io.Writer for git's output (gitx.Repo.Out). Output
// arrives in arbitrary chunks; it is cut into lines here so each event is
// one line. A carriage return — git's way of redrawing a progress counter —
// also ends a line, so progress shows as successive lines, not as one run.
func (j *job) Write(p []byte) (int, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, c := range p {
		if c == '\n' || c == '\r' {
			if j.partial.Len() > 0 {
				j.emitLocked(jobEvent{Kind: "line", Text: j.partial.String()})
				j.partial.Reset()
			}
			continue
		}
		j.partial.WriteByte(c)
	}
	return len(p), nil
}

// note writes a line of cfgsync's own narration into the transcript, marked
// so the page can style it apart from git's output.
func (j *job) note(format string, args ...any) {
	j.emit(jobEvent{Kind: "line", Text: "› " + fmt.Sprintf(format, args...)})
}

// finish ends the job: flush any partial line, record the outcome, close
// every stream. Closing the channel is how rweb's SSE loop knows to stop.
func (j *job) finish(status, summary string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.partial.Len() > 0 {
		j.emitLocked(jobEvent{Kind: "line", Text: j.partial.String()})
		j.partial.Reset()
	}
	j.done, j.status, j.summary, j.finished = true, status, summary, time.Now()
	j.emitLocked(jobEvent{Kind: "done", State: status, Text: summary})
	for _, ch := range j.subs {
		close(ch)
	}
	j.subs = nil
}

// snapshot copies what a page needs to render the job as it stands.
func (j *job) snapshot() (events []jobEvent, done bool, status, summary string, finished time.Time) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return append([]jobEvent(nil), j.events...), j.done, j.status, j.summary, j.finished
}

// transcript is the job's output as plain text, for storage.
func (j *job) transcript() string {
	var b strings.Builder
	for _, ev := range j.events {
		switch ev.Kind {
		case "line":
			b.WriteString(ev.Text + "\n")
		case "phase":
			fmt.Fprintf(&b, "== %s: %s %s\n", ev.Phase, ev.State, ev.Note)
		case "hits":
			for _, h := range ev.Hits {
				fmt.Fprintf(&b, "!! %s %s [%s] %s\n", h.Source, h.Where, h.Rule, h.Excerpt)
			}
		case "done":
			fmt.Fprintf(&b, "== %s: %s\n", ev.State, ev.Text)
		}
	}
	return b.String()
}

// ── server side ──────────────────────────────────────────────────────────

func (srv *server) runningJob() *job {
	srv.jobsMu.Lock()
	defer srv.jobsMu.Unlock()
	return srv.running
}

func (srv *server) findJob(key string) *job {
	srv.jobsMu.Lock()
	defer srv.jobsMu.Unlock()
	return srv.jobs[key]
}

// startJob registers a job and runs fn for it in the background. It
// returns the running job instead if there is one: two syncs at once would
// only queue on the lock, and the second would find nothing to do.
func (srv *server) startJob(kind, title string, fn func(j *job, e *core.Env) (status, summary string)) (*job, bool) {
	srv.jobsMu.Lock()
	if srv.running != nil {
		r := srv.running
		srv.jobsMu.Unlock()
		return r, false
	}
	j := newJob(kind, title)
	srv.jobs[j.key] = j
	srv.running = j
	srv.jobsMu.Unlock()

	srv.hub.BroadcastAny("job", map[string]any{"key": j.key, "title": title, "state": "running"})
	logger.Info("job started", "kind", kind, "key", j.key)

	go func() {
		status, summary := "failed", ""
		// A panic in a job must not take the server down with it, and must
		// still release the lock and the "running" slot.
		defer func() {
			if r := recover(); r != nil {
				status, summary = "failed", fmt.Sprint("internal error: ", r)
				logger.Error("job panicked", "key", j.key, "panic", fmt.Sprint(r))
			}
			j.finish(status, summary)
			srv.jobsMu.Lock()
			srv.running = nil
			srv.pruneJobsLocked()
			srv.jobsMu.Unlock()
			srv.hub.BroadcastAny("job", map[string]any{"key": j.key, "title": title, "state": status, "summary": summary})
			logger.Info("job finished", "kind", kind, "key", j.key, "status", status, "summary", summary)
			srv.refreshPulse()
		}()

		srv.mu.Lock()
		defer srv.mu.Unlock()
		e, err := core.Open(srv.opts.RepoFlag)
		if err != nil {
			summary = core.Describe(err)
			j.note("could not open the repo: %s", summary)
			return
		}
		defer e.Close()
		status, summary = fn(j, e)

		// Persist before e closes. The job is not done yet (finish runs in
		// the deferred block above), so the stored transcript is completed
		// by hand with the outcome line finish is about to add.
		if e.St != nil {
			rec := state.JobRecord{Key: j.key, Kind: kind, Started: j.started, Finished: time.Now(),
				Status: status, Summary: summary}
			j.mu.Lock()
			rec.Output = j.transcript() + fmt.Sprintf("== %s: %s\n", status, summary)
			j.mu.Unlock()
			if err := e.St.SaveJob(rec); err != nil {
				logger.LogErr(err, "could not store job transcript", "key", j.key)
			}
		}
	}()
	return j, true
}

// pruneJobsLocked keeps the in-memory map from growing forever; finished
// jobs older than the newest dozen are served from the database instead.
func (srv *server) pruneJobsLocked() {
	if len(srv.jobs) <= 12 {
		return
	}
	var oldest *job
	for _, j := range srv.jobs {
		if j != srv.running && (oldest == nil || j.started.Before(oldest.started)) {
			oldest = j
		}
	}
	if oldest != nil {
		delete(srv.jobs, oldest.key)
	}
}

// jobStream is the SSE endpoint for one job. It replays the events after
// ?after= into a fresh channel and, if the job is still running, subscribes
// that channel for the rest. For a finished job the channel is closed at
// once, so the replay is delivered and the stream ends — the browser's
// EventSource then sees "done" and closes rather than reconnecting.
func (srv *server) jobStream(ctx rweb.Context) error {
	j := srv.findJob(ctx.Request().PathParam("key"))
	if j == nil {
		return ctx.SetStatus(404).WriteString("no such running job")
	}
	after, _ := strconv.Atoi(ctx.Request().QueryParam("after"))

	j.mu.Lock()
	backlog := j.events
	if after > 0 && after <= len(backlog) {
		backlog = backlog[after:]
	}
	// Sized for the whole backlog plus headroom, so the replay never blocks
	// while j.mu is held.
	ch := make(chan any, len(backlog)+512)
	for _, ev := range backlog {
		payload, _ := json.Marshal(ev)
		ch <- string(payload)
	}
	if j.done {
		close(ch)
	} else {
		j.subs = append(j.subs, ch)
	}
	j.mu.Unlock()
	return srv.web.SetupSSE(ctx, ch, "message")
}

// runSync is the sync job body: core.Sync with its hooks turned into events.
func runSync(message string, allowSecrets bool) func(j *job, e *core.Env) (string, string) {
	return func(j *job, e *core.Env) (string, string) {
		// A network operation that hangs (a VPN half up) must not hold the
		// lock — and so the whole UI — forever.
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()

		j.note("sync from %s, repo %s", e.Machine, e.Link.ShortDst(e.Repo))
		if allowSecrets {
			j.note("secrets check: hits will be reported but will not stop this run (override chosen)")
		}
		hooks := core.SyncHooks{
			Phase: func(p core.SyncPhase, s core.PhaseState, note string) {
				j.emit(jobEvent{Kind: "phase", Phase: string(p), State: string(s), Note: note})
			},
			Secrets: func(unpushed bool, hits []core.SecretHit, allowed bool) {
				where := "the staged changes"
				if unpushed {
					where = "commits not yet pushed"
				}
				j.note("possible secrets in %s: %d", where, len(hits))
				j.emit(jobEvent{Kind: "hits", Hits: hitViews(hits), Note: where, State: map[bool]string{true: "allowed", false: "blocked"}[allowed]})
			},
			Applied: func(r *core.ApplyReport) {
				for _, s := range r.Steps {
					if what := describeStep(s); what != "" {
						j.note("apply  %s  %s", s.Dst, what)
					}
				}
				j.emit(jobEvent{Kind: "apply", Text: r.Summary()})
			},
		}
		res, err := core.Sync(e, core.SyncOptions{Message: message, AllowSecrets: allowSecrets, GitOut: j, Ctx: ctx}, hooks)
		switch {
		case err == nil:
			sum := fmt.Sprintf("synced: %d commit(s) pushed", res.Pushed)
			if res.NoUpstream {
				// The run succeeded, but it reached no remote; "synced" would
				// claim a pull and a push that did not happen.
				sum = fmt.Sprintf("done locally — branch %s has no upstream, so nothing was pulled or pushed", res.Branch)
			}
			if res.Apply != nil {
				sum += "; apply " + res.Apply.Summary()
			}
			return "ok", sum
		case errors.Is(err, core.ErrSecretsFound):
			return "stopped", "stopped by the secrets check — nothing was pushed"
		default:
			if res != nil && len(res.Conflicts) > 0 {
				j.note("conflicted files: %s", strings.Join(res.Conflicts, ", "))
			}
			return "failed", core.Describe(err)
		}
	}
}
