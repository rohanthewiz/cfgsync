package web

import (
	"strconv"
	"strings"

	"github.com/rohanthewiz/cfgsync/internal/core"
	"github.com/rohanthewiz/cfgsync/internal/gitx"
	"github.com/rohanthewiz/cfgsync/internal/state"
	"github.com/rohanthewiz/element"
	"github.com/rohanthewiz/rweb"
	"github.com/rohanthewiz/serr"
)

// The Sync page is the browser's `cfgsync sync`. It is in two halves:
//
//	GET  /sync        the plan: every step, what it would do, and the
//	                  secrets check already run on what would be published
//	POST /sync/run    starts the job (jobs.go) and redirects to its page
//
// Showing the plan first is the browser's version of the CLI's y/N: the list
// of files that will be committed is on screen next to the button. The
// secrets check is not a question, here or in the CLI — a hit blocks the
// button unless a separate, deliberately ticked box says to publish anyway.

func syncPage(ctx rweb.Context, e *core.Env) error {
	fetch := ctx.Request().QueryParam("fetch") == "1"
	p, err := core.PlanSync(e, fetch)
	if err != nil {
		return err
	}
	srv := serverOf(ctx)
	var running *job
	if srv != nil {
		running = srv.runningJob()
	}
	var recent []state.JobRecord
	if e.St != nil {
		recent, _ = e.St.Jobs(8)
	}
	ui := settingsFor(ctx)
	msgDefault := ui.syncMessage(e.Machine)
	if msgDefault == "" {
		msgDefault = p.DefaultMessage
	}
	hits := len(p.StagedHits) + len(p.UnpushedHits)
	blockers := p.Blockers()
	noAutoReload(ctx) // the message field and the override box are user input

	return ctx.WriteHTML(layout(ctx, e, "/sync", "Sync", func(b *element.Builder) {
		pageHead(b, "Sync", "Commit local edits → check for secrets → pull --rebase → apply → push. "+
			"The same steps as `cfgsync sync`, run by the same code.",
			func() {
				b.AClass("btn", "href", "/sync?fetch=1").R(b.Wrap(func() { icon(b, "fetch") }), b.T(" Fetch & re-plan"))
			})

		if running != nil {
			b.DivClass("banner info").R(b.SpanClass("spinner").R(), b.TE(" ", running.title, " is running — "),
				b.A("href", "/jobs/"+running.key).T("watch it"))
		}
		for _, bl := range blockers {
			b.DivClass("banner bad").TE(bl)
		}

		b.DivClass("kpis").R(
			b.Wrap(func() {
				kpi(b, "To commit", strconv.Itoa(len(p.Changes)), toneIf(len(p.Changes) > 0, "warn"), "changed files")
			}),
			b.Wrap(func() {
				kpi(b, "To push", strconv.Itoa(len(p.Unpushed)+boolInt(len(p.Changes) > 0)), "info", "commits, counting the one sync will make")
			}),
			b.Wrap(func() {
				kpi(b, "To pull", strconv.Itoa(len(p.Incoming)), toneIf(len(p.Incoming) > 0, "warn"), "fetched "+core.Ago(p.LastFetch))
			}),
			b.Wrap(func() {
				tone, val := "ok", "clean"
				if hits > 0 {
					tone, val = "bad", strconv.Itoa(hits)+" hit(s)"
				}
				kpi(b, "Secrets check", val, tone, "on everything that would be published")
			}),
		)

		b.DivClass("grid g-main").R(
			b.Div().R(
				panel(b, "The plan", "", func() {
					// 1 commit
					planStep(b, 1, len(p.Changes) > 0, "Commit local edits", func() {
						if len(p.Changes) == 0 {
							b.SpanClass("muted").T("Nothing to commit — the working tree is clean.")
							return
						}
						b.PClass("muted").F("git add --all, then one commit of these %d file(s):", len(p.Changes))
						b.UlClass("files", "style", "columns:1;margin-bottom:8px").R(b.Wrap(func() {
							for _, c := range p.Changes {
								b.Li().R(b.SpanClass("chip "+changeTone(c), "style", "min-width:70px;justify-content:center").TE(c.Label()),
									b.TE(" ", c.Path))
							}
						}))
						secretsResult(b, p.StagedHits, "the staged changes")
					})
					// 2 check unpushed
					planStep(b, 2, len(p.Unpushed) > 0, "Check commits not yet pushed", func() {
						if !p.Info.HasUpstream {
							b.SpanClass("muted").T("No upstream: nothing will be pushed.")
							return
						}
						if len(p.Unpushed) == 0 {
							b.SpanClass("muted").T("No commits made by hand are waiting.")
							return
						}
						commitList(b, p.Unpushed, nil)
						secretsResult(b, p.UnpushedHits, "these commits")
					})
					// 3 pull
					planStep(b, 3, len(p.Incoming) > 0, "Pull --rebase", func() {
						if !p.Info.HasUpstream {
							b.SpanClass("muted").TE("Branch " + p.Info.Branch + " has no upstream; pull and push are skipped.")
							return
						}
						if len(p.Incoming) == 0 {
							b.SpanClass("muted").R(b.T("Nothing new on the remote as of the last fetch ("), b.TE(core.Ago(p.LastFetch)),
								b.T("). "), b.A("href", "/sync?fetch=1").T("Fetch now"))
							return
						}
						b.PClass("muted").TE(strconv.Itoa(len(p.Incoming)), " commit(s) from other machines, as of ", core.Ago(p.LastFetch), ":")
						commitList(b, p.Incoming, nil)
					})
					// 4 apply
					planStep(b, 4, true, "Apply", func() {
						switch {
						case e.IdentityErr != nil:
							// The count would be under the guessed name; the
							// blocker above already says why sync will not run.
							b.SpanClass("muted").T("Not known: which links apply depends on this machine's name, which could not be read.")
						case p.Pending == 0:
							b.SpanClass("muted").T("Links are in place now; the pull may bring new items, which are linked in this step.")
						default:
							b.SpanClass("muted").TE(strconv.Itoa(p.Pending), " link(s) need attention now — see the dashboard plan. The pull may change this.")
						}
					})
					// 5 push
					planStep(b, 5, p.Info.HasUpstream, "Push", func() {
						if !p.Info.HasUpstream {
							b.SpanClass("muted").T("Skipped: no upstream.")
							return
						}
						n := len(p.Unpushed) + boolInt(len(p.Changes) > 0)
						if n == 0 {
							b.SpanClass("muted").T("Nothing to push unless the steps above make a commit.")
						} else {
							b.SpanClass("muted").F("%d commit(s) to %s.", n, orDash(gitx.Repo{Dir: e.Repo}.UpstreamRemote()))
						}
					})
				}),
			),
			b.Div().R(
				panel(b, "Run it", "", func() {
					b.Form("method", "post", "action", "/sync/run").R(
						field(b, "Commit message", "Used only if there are local edits. Template set in Settings.", func() {
							b.Input("type", "text", "class", "input", "name", "message", "value", msgDefault, "autocomplete", "off").R()
						}),
						b.Wrap(func() {
							if hits == 0 {
								return
							}
							b.DivClass("banner bad").T("The secrets check found possible credentials in what would be published. ",
								"Remove them, or mark a false positive with cfgsync:allow-secret on that line.")
							b.Label("class", "check").R(
								b.Input("type", "checkbox", "id", "allow-secrets", "name", "allow_secrets", "value", "1").R(),
								b.TE(" I have looked at the ", strconv.Itoa(hits), " hit(s) above; publish anyway"),
							)
						}),
						b.DivClass("actions").R(b.Wrap(func() {
							attrs := []string{"type", "submit"}
							if len(blockers) > 0 || running != nil {
								attrs = append(attrs, "disabled", "disabled")
							}
							if hits > 0 {
								attrs = append(attrs, "data-requires", "allow-secrets")
							}
							b.ButtonClass("btn primary", attrs...).R(b.Wrap(func() { icon(b, "sync") }), b.T(" Sync now"))
						})),
						// What a conflict does is said here, before the button, because
						// the answer changed: the rebase used to be left stopped, with
						// its markers in the linked config files. core.Sync now aborts it.
						b.PClass("help").T("Runs in the background; you can leave the page. If the pull meets a conflict, its rebase is aborted: ",
							"your files and your commit stay as they were, nothing is pushed, and the run says which files to resolve."),
					)
				}),
				panel(b, "Recent runs", "", func() { jobList(b, recent, running) },
					func() { b.AClass("btn small ghost", "href", "/jobs").T("All →") }),
			),
		)
	}))
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

// planStep is one numbered step of the plan. Inactive steps (nothing to do)
// are dimmed rather than hidden, so the shape of a sync is always visible.
func planStep(b *element.Builder, n int, active bool, title string, body func()) {
	cls := "plan-step"
	if !active {
		cls += " skip"
	}
	b.DivClass(cls).R(
		b.DivClass("plan-num").TE(strconv.Itoa(n)),
		b.Div().R(b.DivClass("plan-title").TE(title), b.Wrap(body)),
	)
}

// secretsResult shows a scan's verdict: a line when clean, the hits when not.
func secretsResult(b *element.Builder, hits []core.SecretHit, what string) {
	if len(hits) == 0 {
		b.DivClass("reason").R(b.SpanClass("chip ok").T("✓ secrets check"), b.TE(" nothing suspicious in ", what))
		return
	}
	b.DivClass("tablewrap", "style", "margin-top:6px").R(b.Table().R(
		b.THead().R(b.Tr().R(b.Th().T("Where"), b.Th().T("Rule"), b.Th().T("Line (redacted)"))),
		b.TBody().R(element.ForEach(hitViews(hits), func(h hitView) {
			b.Tr().R(b.TdClass("path").TE(h.Where), b.Td().R(b.SpanClass("chip bad").TE(h.Rule)), b.TdClass("path").TE(h.Excerpt))
		})),
	))
}

// doSync starts the job. It takes no lock itself (the job does), so it is
// mounted with bare(); everything it needs is in the form.
func (srv *server) doSync(ctx rweb.Context) error {
	req := ctx.Request()
	msg := strings.TrimSpace(req.FormValue("message"))
	allow := req.FormValue("allow_secrets") == "1"
	j, started := srv.startJob("sync", "Sync", runSync(msg, allow))
	if !started {
		return done(ctx, "/jobs/"+j.key, "warn", "A sync is already running; this is it.")
	}
	return ctx.Redirect(303, "/jobs/"+j.key)
}

// jobPage shows one job: live while it runs (ui.js follows the stream),
// complete once it has finished. Recent jobs are in memory; older ones are
// read back from the state database, transcript only.
func (srv *server) jobPage(ctx rweb.Context) error {
	key := ctx.Request().PathParam("key")
	if j := srv.findJob(key); j != nil {
		return ctx.WriteHTML(liveJobPage(ctx, j))
	}
	// Not in memory: an older job. Reading it needs the state database, and
	// so the lock, like any other page.
	return srv.page(func(ctx rweb.Context, e *core.Env) error {
		if e.St == nil {
			return httpError{404, serr.New("local state is unavailable, so past jobs cannot be read")}
		}
		rec, err := e.St.Job(key)
		if err != nil {
			return err
		}
		if rec == nil {
			return httpError{404, serr.New("no such job", "key", key)}
		}
		return ctx.WriteHTML(storedJobPage(ctx, e, rec))
	})(ctx)
}

func liveJobPage(ctx rweb.Context, j *job) string {
	events, isDone, status, summary, finished := j.snapshot()
	var hits []hitView
	for _, ev := range events {
		if ev.Kind == "hits" {
			hits = append(hits, ev.Hits...)
		}
	}
	lastSeq := 0
	if len(events) > 0 {
		lastSeq = events[len(events)-1].Seq
	}
	j.mu.Lock()
	phases := make(map[string]jobEvent, len(j.phases))
	for k, v := range j.phases {
		phases[k] = v
	}
	j.mu.Unlock()

	return layout(ctx, nil, "/sync", j.title, func(b *element.Builder) {
		sub := "started " + j.started.Format("15:04:05")
		if isDone {
			sub += " · took " + finished.Sub(j.started).Round(100e6).String()
		}
		pageHead(b, j.title, sub, func() {
			b.AClass("btn", "href", "/sync").T("Back to Sync")
		})

		b.Div("data-job-key", j.key, "data-job-seq", strconv.Itoa(lastSeq), "data-job-done", boolAttr(isDone)).R(
			b.Wrap(func() {
				if !isDone {
					b.DivClass("banner info").R(b.SpanClass("spinner").R(), b.T(" Running. Output appears below as it happens."))
					return
				}
				outcomeBanner(b, status, summary)
			}),
			panel(b, "Steps", "", func() {
				b.UlClass("steps").R(b.Wrap(func() {
					for _, ph := range core.SyncPhases {
						ev, seen := phases[string(ph)]
						st, note := "pending", "waiting"
						if seen {
							st, note = ev.State, ev.Note
							if note == "" {
								note = ev.State
							}
						}
						b.LiClass("step "+st, "data-step", string(ph)).R(
							b.DivClass("step-name").R(b.SpanClass("step-dot").R(), b.TE(string(ph))),
							b.DivClass("step-note").TE(note),
						)
					}
				}))
			}),
			b.Div(append([]string{"id", "job-hits"}, hiddenIf(len(hits) == 0)...)...).R(
				panel(b, "Secrets check", "redacted", func() {
					b.DivClass("tablewrap").R(b.Table().R(
						b.THead().R(b.Tr().R(b.Th().T("Source"), b.Th().T("Where"), b.Th().T("Rule"), b.Th().T("Line"))),
						b.TBody().R(element.ForEach(hits, func(h hitView) {
							b.Tr().R(b.Td().TE(h.Source), b.TdClass("path").TE(h.Where), b.Td().TE(h.Rule), b.TdClass("path").TE(h.Excerpt))
						})),
					))
					if isDone && status == "stopped" {
						b.Form("method", "post", "action", "/sync/run", "class", "actions").R(
							b.Label("class", "check").R(
								b.Input("type", "checkbox", "id", "allow-rerun", "name", "allow_secrets", "value", "1").R(),
								b.T(" These are false positives (or I accept the risk): run again and publish anyway"),
							),
							b.ButtonClass("btn danger", "type", "submit", "data-requires", "allow-rerun").T("Re-run sync, publishing anyway"),
						)
					}
				}),
			),
			panel(b, "Output", "", func() {
				b.PreClass("term", "id", "job-term").R(b.Wrap(func() {
					for _, ev := range events {
						if ev.Kind != "line" {
							continue
						}
						cls := ""
						switch {
						case strings.HasPrefix(ev.Text, "› "):
							cls = "note"
						case strings.HasPrefix(ev.Text, "$ "):
							cls = "cmd"
						}
						b.SpanClass(cls).TE(ev.Text, "\n")
					}
				}))
			}),
		)
	})
}

func storedJobPage(ctx rweb.Context, e *core.Env, rec *state.JobRecord) string {
	return layout(ctx, e, "/jobs", rec.Kind, func(b *element.Builder) {
		pageHead(b, "Sync of "+rec.Started.Local().Format("2006-01-02 15:04"),
			"took "+rec.Finished.Sub(rec.Started).Round(100e6).String()+" · stored transcript",
			func() { b.AClass("btn", "href", "/jobs").T("All runs") })
		outcomeBanner(b, rec.Status, rec.Summary)
		panel(b, "Transcript", "", func() {
			b.PreClass("term").R(b.Wrap(func() {
				for _, ln := range strings.Split(rec.Output, "\n") {
					cls := ""
					switch {
					case strings.HasPrefix(ln, "› "):
						cls = "note"
					case strings.HasPrefix(ln, "$ "):
						cls = "cmd"
					case strings.HasPrefix(ln, "!! "):
						cls = "err"
					}
					b.SpanClass(cls).TE(ln, "\n")
				}
			}))
		})
	})
}

// outcomeBanner states how a job ended and what to do next.
func outcomeBanner(b *element.Builder, status, summary string) {
	switch status {
	case "ok":
		b.DivClass("banner good").TE("✓ ", summary)
	case "stopped":
		b.DivClass("banner warn").R(b.TE(summary, ". "),
			b.T("Remove the secret (or mark a false positive with cfgsync:allow-secret on that line) and sync again."))
	default:
		b.DivClass("banner bad").R(b.TE(summary),
			b.Div().R(b.T("Next: "), b.A("href", "/git").T("check the Git page"),
				b.T(" — it shows what is waiting to be pushed and pulled, and can abort a rebase left stopped by hand; ",
					"a failed push can be retried by syncing again.")))
	}
}

func hiddenIf(cond bool) []string {
	if cond {
		return []string{"hidden", "hidden"}
	}
	return nil
}

// jobsPage lists stored runs, plus the one running now.
func jobsPage(ctx rweb.Context, e *core.Env) error {
	var recs []state.JobRecord
	if e.St != nil {
		var err error
		if recs, err = e.St.Jobs(100); err != nil {
			return err
		}
	}
	var running *job
	if srv := serverOf(ctx); srv != nil {
		running = srv.runningJob()
	}
	ok, stopped, failedN := 0, 0, 0
	for _, r := range recs {
		switch r.Status {
		case "ok":
			ok++
		case "stopped":
			stopped++
		default:
			failedN++
		}
	}
	return ctx.WriteHTML(layout(ctx, e, "/jobs", "Sync history", func(b *element.Builder) {
		pageHead(b, "Sync history", "Every sync started from the browser on this machine, with its full transcript.",
			func() {
				b.AClass("btn primary", "href", "/sync").R(b.Wrap(func() { icon(b, "sync") }), b.T(" Sync…"))
			})
		b.DivClass("kpis").R(
			b.Wrap(func() { kpi(b, "Runs", strconv.Itoa(len(recs)), "", "stored") }),
			b.Wrap(func() { kpi(b, "Succeeded", strconv.Itoa(ok), "ok", "") }),
			b.Wrap(func() { kpi(b, "Stopped by secrets check", strconv.Itoa(stopped), toneIf(stopped > 0, "warn"), "") }),
			b.Wrap(func() { kpi(b, "Failed", strconv.Itoa(failedN), toneIf(failedN > 0, "bad"), "") }),
		)
		panel(b, "Runs", "", func() { jobList(b, recs, running) })
	}))
}

// jobList renders runs as a table, the running one first.
func jobList(b *element.Builder, recs []state.JobRecord, running *job) {
	if len(recs) == 0 && running == nil {
		b.PClass("muted").T("No syncs have been run from the browser yet.")
		return
	}
	b.DivClass("tablewrap").R(b.Table().R(
		b.THead().R(b.Tr().R(b.Th().T("When"), b.Th().T("Outcome"), b.Th().T("Summary"))),
		b.TBody().R(
			b.Wrap(func() {
				if running == nil {
					return
				}
				b.Tr().R(
					b.TdClass("path").R(b.A("href", "/jobs/"+running.key).TE(running.started.Format("2006-01-02 15:04"))),
					b.Td().R(b.SpanClass("chip info").R(b.SpanClass("spinner").R(), b.T(" running"))),
					b.Td().T("—"),
				)
			}),
			element.ForEach(recs, func(r state.JobRecord) {
				b.Tr().R(
					b.TdClass("path").R(b.A("href", "/jobs/"+r.Key).TE(r.Started.Local().Format("2006-01-02 15:04")),
						b.DivClass("reason").TE(core.Ago(r.Started))),
					b.Td().R(b.SpanClass("chip "+map[string]string{"ok": "ok", "stopped": "todo"}[r.Status]+statusFallback(r.Status)).TE(r.Status)),
					b.Td().TE(r.Summary),
				)
			}),
		),
	))
}

func statusFallback(s string) string {
	if s != "ok" && s != "stopped" {
		return "bad"
	}
	return ""
}
