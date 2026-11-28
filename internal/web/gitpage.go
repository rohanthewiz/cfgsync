package web

import (
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/rohanthewiz/cfgsync/internal/core"
	"github.com/rohanthewiz/cfgsync/internal/gitx"
	"github.com/rohanthewiz/element"
	"github.com/rohanthewiz/rweb"
	"github.com/rohanthewiz/serr"
)

// gitPage is the repository as git sees it: what is uncommitted (each file's
// diff a click away), what is waiting to be pushed or pulled, and recent
// history. The only actions are the safe ones — fetch, and aborting a
// stopped rebase; committing and pushing are the Sync page's job, behind
// its secrets check.
func gitPage(ctx rweb.Context, e *core.Env) error {
	fetch := ctx.Request().QueryParam("fetch") == "1"
	git := gitx.Repo{Dir: e.Repo}
	info, err := git.Status(fetch, core.FetchTimeout)
	if err != nil {
		return err
	}
	changes := gitx.ParsePorcelain(info.Dirty)
	history, _ := git.Log(40, "")
	var unpushed, incoming []gitx.Commit
	if info.HasUpstream {
		unpushed, incoming = git.Unpushed(), git.Incoming()
	}
	unpushedSet := map[string]bool{}
	for _, c := range unpushed {
		unpushedSet[c.Hash] = true
	}
	rebase := git.RebaseInProgress()
	remote := git.UpstreamRemote()
	lastFetch := git.LastFetch()

	return ctx.WriteHTML(layout(ctx, e, "/git", "Git", func(b *element.Builder) {
		pageHead(b, "Git", "The config repo at "+e.Link.ShortDst(e.Repo)+". Commit, pull and push happen on the Sync page, behind the secrets check.",
			func() {
				b.Form("method", "post", "action", "/fetch", "class", "inline-form").R(
					b.Input("type", "hidden", "name", "back", "value", "/git").R(),
					b.ButtonClass("btn", "type", "submit").R(b.Wrap(func() { icon(b, "fetch") }), b.T(" Fetch")),
				)
			},
			func() {
				b.AClass("btn primary", "href", "/sync").R(b.Wrap(func() { icon(b, "sync") }), b.T(" Sync…"))
			},
		)

		if rebase {
			b.DivClass("banner bad").R(
				b.Strong().T("A pull --rebase stopped part-way. "),
				b.TE("Conflicted: ", orDash(strings.Join(git.Conflicts(), ", ")), ". "),
				b.T("Resolve the files in an editor and run git rebase --continue, or abort to return to where the sync started."),
				b.Form("method", "post", "action", "/git/abort-rebase", "style", "margin-top:8px").R(
					b.ButtonClass("btn danger small", "type", "submit").T("Abort the rebase"),
				),
			)
		}

		b.DivClass("kpis").R(
			b.Wrap(func() { kpi(b, "Branch", info.Branch, "", orDash(remote)) }),
			b.Wrap(func() {
				kpi(b, "Uncommitted", strconv.Itoa(len(changes)), toneIf(len(changes) > 0, "warn"), "files")
			}),
			b.Wrap(func() {
				if !info.HasUpstream {
					kpi(b, "Ahead / behind", "—", "off", "no upstream")
					return
				}
				kpi(b, "To push", strconv.Itoa(info.Ahead), toneIf(info.Ahead > 0, "info"), "commits ahead")
			}),
			b.Wrap(func() {
				if info.HasUpstream {
					kpi(b, "To pull", strconv.Itoa(info.Behind), toneIf(info.Behind > 0, "warn"), "as of last fetch")
				}
			}),
			b.Wrap(func() {
				sub := ""
				if fetch && !info.Fetched {
					sub = "remote unreachable just now"
				} else if info.Fetched {
					sub = "checked just now"
				}
				kpi(b, "Last fetch", core.Ago(lastFetch), freshTone(lastFetch, 24*time.Hour, 7*24*time.Hour), sub)
			}),
		)

		b.DivClass("grid g-main").R(
			b.Div().R(
				panel(b, "Working tree", strconv.Itoa(len(changes))+" changed", func() {
					if len(changes) == 0 {
						b.PClass("muted").T("Clean — nothing to commit.")
						return
					}
					for _, c := range changes {
						b.Details("data-diff-src", "/git/diff?path="+url.QueryEscape(c.Path)).R(
							b.Summary().R(
								b.SpanClass("chip "+changeTone(c), "style", "min-width:76px;justify-content:center").TE(c.Label()),
								b.SpanClass("mono").TE(" ", c.Path),
								b.Wrap(func() {
									if c.From != "" {
										b.SpanClass("reason").TE(" (from ", c.From, ")")
									}
								}),
							),
							b.DivClass("diff-slot", "style", "margin:8px 0 4px").R(b.SpanClass("muted").T("Loading…")),
						)
					}
				}),
				panel(b, "History", "", func() { commitList(b, history, unpushedSet) }),
			),
			b.Div().R(
				panel(b, "Remote", remote, func() {
					b.Dl("class", "kv").R(
						b.Dt().T("URL"), b.Dd("class", "mono").TE(orDash(git.RemoteURL(remote))),
						b.Dt().T("Upstream"), b.Dd("class", "mono").R(b.Wrap(func() {
							if info.HasUpstream {
								b.TE(remote, "/", info.Branch)
							} else {
								b.T("none — sync will not pull or push")
							}
						})),
						b.Dt().T("Author"), b.Dd("class", "mono").R(b.Wrap(func() {
							if em := git.UserEmail(); em != "" {
								b.TE(em)
							} else {
								b.SpanClass("chip bad").T("no user.email — commits will be refused")
							}
						})),
					)
				}),
				panel(b, "Waiting to push", strconv.Itoa(len(unpushed)), func() {
					if len(unpushed) == 0 {
						b.PClass("muted").T("Nothing.")
						return
					}
					commitList(b, unpushed, nil)
				}),
				panel(b, "Waiting to pull", strconv.Itoa(len(incoming)), func() {
					if len(incoming) == 0 {
						b.PClass("muted").R(b.T("Nothing, as of the last fetch ("), b.TE(core.Ago(lastFetch)), b.T(")."))
						return
					}
					commitList(b, incoming, nil)
				}),
			),
		)
	}))
}

func changeTone(c gitx.Change) string {
	switch c.Label() {
	case "new", "added":
		return "info"
	case "deleted", "conflict":
		return "bad"
	}
	return "todo"
}

// gitDiff returns one changed file's diff as an HTML fragment, for the Git
// page's lazily opened rows. The path must be one git currently reports as
// changed: that list is the allow-list, so the parameter cannot be used to
// read an arbitrary file — and for an untracked file, whose content is shown
// instead of a diff, the resolved path must also stay inside the repo.
func gitDiff(ctx rweb.Context, e *core.Env) error {
	path := ctx.Request().QueryParam("path")
	git := gitx.Repo{Dir: e.Repo}
	info, err := git.Status(false, 0)
	if err != nil {
		return err
	}
	var change *gitx.Change
	for _, c := range gitx.ParsePorcelain(info.Dirty) {
		if c.Path == path {
			change = &c
			break
		}
	}
	if change == nil {
		return httpError{404, serr.New("not a changed file", "path", path)}
	}

	b := element.AcquireBuilder()
	defer element.ReleaseBuilder(b)
	switch {
	case change.Untracked():
		abs := filepath.Join(e.Repo, filepath.FromSlash(strings.TrimSuffix(path, "/")))
		if rel, err := filepath.Rel(e.Repo, abs); err != nil || strings.HasPrefix(rel, "..") {
			return httpError{400, serr.New("path is outside the repo", "path", path)}
		}
		if fi, err := os.Stat(abs); err == nil && fi.IsDir() {
			files := listFiles(abs)
			b.PClass("muted").F("New directory, %d file(s):", len(files))
			b.Ul("class", "files").R(element.ForEach(files, func(f string) { b.Li().TE(f) }))
		} else {
			b.PClass("muted").T("New file — not in git yet. Its full content:")
			renderFile(b, abs)
		}
	default:
		diff, err := git.Diff(path)
		if err != nil {
			return err
		}
		if diff == "" {
			b.PClass("muted").T("No content change (mode or staging only).")
		} else {
			renderDiff(b, diff)
		}
	}
	return ctx.WriteHTML(b.String())
}

// doFetch contacts the remote and returns to the page the button was on.
func doFetch(ctx rweb.Context, e *core.Env) error {
	back := safeBack(ctx.Request().FormValue("back"))
	if err := (gitx.Repo{Dir: e.Repo}).Fetch(core.FetchTimeout); err != nil {
		return done(ctx, back, "warn", "Could not reach the remote: "+core.Describe(err))
	}
	info, _ := (gitx.Repo{Dir: e.Repo}).Status(false, 0)
	return done(ctx, back, "good", "Fetched. "+core.GitSummary(info)+".")
}

// doAbortRebase backs out of a stopped pull --rebase.
func doAbortRebase(ctx rweb.Context, e *core.Env) error {
	var out strings.Builder
	if err := (gitx.Repo{Dir: e.Repo, Out: &out}).AbortRebase(); err != nil {
		return failed(ctx, "/git", serr.Wrap(err, "rebase --abort failed", "output", strings.TrimSpace(out.String())))
	}
	e.LogEvent("sync", "aborted a stopped rebase")
	return done(ctx, "/git", "good", "Rebase aborted: the branch is back where the sync left it before pulling. Your local commit is kept.")
}

// safeBack accepts a redirect target only if it is a path on this site.
// "//host" is a scheme-relative URL to another site, so it is refused too.
func safeBack(back string) string {
	if back == "" || !strings.HasPrefix(back, "/") || strings.HasPrefix(back, "//") || strings.ContainsAny(back, "\\\r\n") {
		return "/"
	}
	return back
}
