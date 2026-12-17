package web

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/rohanthewiz/cfgsync/internal/core"
	"github.com/rohanthewiz/cfgsync/internal/gitx"
	"github.com/rohanthewiz/cfgsync/internal/state"
	"github.com/rohanthewiz/element"
	"github.com/rohanthewiz/rweb"
	"github.com/rohanthewiz/serr"
)

// ── Dashboard ────────────────────────────────────────────────────────────

// dashboard is `cfgsync status` as a control panel: headline numbers, the
// link-health ring, the apply plan with its button, the repo's sync state,
// the fleet, recent activity and the health checks that are not passing.
//
// The remote is only contacted on request (?fetch=1, or the Fetch button):
// a page that may be reloaded casually — and that live reload may reload on
// its own — should not make every load wait on the network. Every place
// that shows "behind" says how fresh it is.
func dashboard(ctx rweb.Context, e *core.Env) error {
	fetch := ctx.Request().QueryParam("fetch") == "1"
	r, err := core.Status(e, fetch)
	if err != nil {
		return err
	}
	// The dry run is what `apply` would do; shown only when there is
	// something to do. Cheap: it inspects the same dozen paths again.
	//
	// Not asked for when the machine's name is unknown: core.Apply refuses
	// then, even dry, and the page should still render — with the warning
	// banner and the failing health check saying why there is no plan —
	// rather than turn into an error page.
	var plan *core.ApplyReport
	if r.Pending > 0 && e.IdentityErr == nil {
		if plan, err = core.Apply(e, true); err != nil {
			return err
		}
	}
	m, err := core.Matrix(e)
	if err != nil {
		return err
	}
	checks := core.Doctor(e, r)
	git := gitx.Repo{Dir: e.Repo}
	lastFetch := git.LastFetch()
	head, hasHead := git.Head()
	var events []state.Event
	if e.St != nil {
		events, _ = e.St.Events(500)
	}
	ui := settingsFor(ctx)
	counts := kindCounts(r.Items)

	return ctx.WriteHTML(layout(ctx, e, "/", "Dashboard", func(b *element.Builder) {
		pageHead(b, "Dashboard", "",
			func() {
				b.AClass("btn", "href", "/health").R(b.Wrap(func() { icon(b, "health") }), b.T(" Health"))
			},
			func() {
				b.AClass("btn primary", "href", "/sync").R(b.Wrap(func() { icon(b, "sync") }), b.T(" Sync"))
			},
		)

		if !r.Known {
			b.DivClass("banner warn").R(
				b.Strong().TE(r.Machine),
				b.T(" is not in cfgsync.toml, so it receives only untagged items. "),
				b.A("href", "/machines").T("Register it or claim a placeholder entry →"),
			)
		}

		// ── headline numbers ──
		applies := counts[core.KindOK] + counts[core.KindMissing] + counts[core.KindWrongLink] +
			counts[core.KindBlocked] + counts[core.KindSrcMissing]
		b.DivClass("kpis").R(
			b.Wrap(func() {
				tone := "ok"
				if r.Pending > 0 {
					tone = "warn"
				}
				if counts[core.KindSrcMissing] > 0 {
					tone = "bad"
				}
				b.DivClass("kpi").R(
					b.DivClass("kpi-label").T("Links in place"),
					b.DivClass("kpi-value tone-text-"+tone).TE(strconv.Itoa(counts[core.KindOK]), "/", strconv.Itoa(applies)),
					b.DivClass("kpi-sub").R(b.Wrap(func() {
						switch {
						case e.IdentityErr != nil:
							// The count would be under the guessed name, and
							// #plan is not rendered in this state (no dry run;
							// see above), so neither is shown. Health says why.
							b.A("href", "/health").T("no plan: machine name unknown")
						case r.Pending == 0:
							b.T("nothing to apply")
						default:
							b.A("href", "#plan").TE(strconv.Itoa(r.Pending), " need attention")
						}
					})),
					b.Wrap(func() { gauge(b, pct(counts[core.KindOK], applies), tone, "share of applying items linked correctly") }),
				)
			}),
			b.Wrap(func() {
				n := len(r.Git.Dirty)
				if n > 0 {
					kpi(b, "Uncommitted", strconv.Itoa(n), "warn", "files changed in the repo")
				} else {
					kpi(b, "Uncommitted", "0", "off", "working tree clean")
				}
			}),
			b.Wrap(func() {
				val := "↑" + strconv.Itoa(r.Git.Ahead) + " ↓" + strconv.Itoa(r.Git.Behind)
				tone := "off"
				switch {
				case r.Git.Behind > 0:
					tone = "warn"
				case r.Git.Ahead > 0:
					tone = "info"
				}
				sub := "fetched " + core.Ago(lastFetch)
				if !r.Git.HasUpstream {
					val, sub = "—", "no upstream"
				}
				kpi(b, "To push / pull", val, tone, sub)
			}),
			b.Wrap(func() {
				val, sub, tone := "never", "no sync on this machine", "warn"
				if r.LastSync != nil {
					val, sub = core.Ago(r.LastSync.At), r.LastSync.Detail
					tone = freshTone(r.LastSync.At, 3*24*time.Hour, 14*24*time.Hour)
				}
				kpi(b, "Last sync", val, tone, sub)
			}),
			b.Wrap(func() {
				val, sub, tone := "never", "", "off"
				if r.LastApply != nil {
					val, sub, tone = core.Ago(r.LastApply.At), r.LastApply.Detail, "ok"
				}
				kpi(b, "Last apply", val, tone, sub)
			}),
			b.Wrap(func() {
				warn, fail := checkCounts(checks)
				val, tone := "all good", "ok"
				switch {
				case fail > 0:
					val, tone = strconv.Itoa(fail)+" failing", "bad"
				case warn > 0:
					val, tone = plural(warn, "warning"), "warn"
				}
				b.AClass("kpi", "href", "/health").R(
					b.DivClass("kpi-label").T("Health"),
					b.DivClass("kpi-value tone-text-"+tone).TE(val),
					b.DivClass("kpi-sub").TE(strconv.Itoa(len(checks)), " checks"),
				)
			}),
		)

		b.DivClass("grid g-main").R(
			// ── left column ──
			b.Div().R(
				panel(b, "Link health", "", func() {
					b.DivClass("health-row").R(
						b.Wrap(func() {
							donut(b, kindSegs(counts, ui.ShowSkipped),
								fmt.Sprintf("%.0f%%", pct(counts[core.KindOK], applies)), "of applying items linked")
						}),
						b.Div("style", "flex:1;min-width:220px").R(
							b.Wrap(func() { stackBar(b, kindSegs(counts, true)) }),
							b.PClass("help", "style", "margin-top:12px").T(
								"Linked: the destination is a symlink to the repo file. Pending: apply would create, repoint, or ",
								"move a real file aside. Leftover: a link this machine no longer consumes, which apply removes.",
							),
						),
					)
				}),
				b.Wrap(func() {
					if plan == nil {
						return
					}
					panel(b, "What apply would do", strconv.Itoa(r.Pending)+" change(s)", func() {
						b.Div("id", "plan").R()
						b.DivClass("tablewrap").R(b.Table().R(b.TBody().R(
							element.ForEach(plan.Steps, func(s core.ApplyStep) {
								if what := describeStep(s); what != "" {
									b.Tr().R(b.TdClass("path").TE(s.Dst), b.Td().TE(what))
								}
							}),
						)))
						b.Form("method", "post", "action", "/apply", "class", "actions").R(
							b.ButtonClass("btn primary", "type", "submit").R(
								b.Wrap(func() { icon(b, "apply") }), b.F(" Apply %d change(s)", r.Pending)),
							b.SpanClass("help").TE("A real file in the way is moved to *.bak-<timestamp>, never overwritten. ",
								"The plan is worked out again when you press the button."),
						)
					})
				}),
				panel(b, "Items", strconv.Itoa(len(r.Items)), func() {
					itemsTable(b, r.Items, nil, nil, ui.ShowSkipped, false, "")
				}, func() { b.AClass("btn small ghost", "href", "/items").T("All items →") }),
			),
			// ── right column ──
			b.Div().R(
				panel(b, "Repository", r.Git.Branch, func() {
					b.Dl("class", "kv").R(
						b.Dt().T("Checkout"), b.Dd("class", "mono").TE(r.RepoShort),
						b.Dt().T("Remote"), b.Dd("class", "mono").TE(orDash(git.RemoteURL(git.UpstreamRemote()))),
						b.Dt().T("State"), b.Dd().TE(core.GitSummary(r.Git)),
						b.Dt().T("Last fetch"), b.Dd().R(b.Wrap(func() {
							b.TE(core.Ago(lastFetch))
							switch {
							case !r.Git.HasUpstream:
							case r.Git.Fetched:
								b.SpanClass("reason").T(" · checked just now")
							case fetch:
								b.SpanClass("reason").T(" · remote unreachable just now")
							}
							gauge(b, 100-pct(int(time.Since(lastFetch).Minutes()), 7*24*60),
								freshTone(lastFetch, 24*time.Hour, 7*24*time.Hour), "freshness: full = just fetched, empty = a week or more")
						})),
						b.Wrap(func() {
							if hasHead {
								b.Dt().T("Head")
								b.Dd().R(b.SpanClass("hash").TE(head.Hash), b.TE(" ", head.Subject),
									b.SpanClass("reason").TE(" · ", core.Ago(head.When)))
							}
						}),
					)
					b.DivClass("actions").R(
						b.Form("method", "post", "action", "/fetch", "class", "inline-form").R(
							b.Input("type", "hidden", "name", "back", "value", "/").R(),
							b.ButtonClass("btn small", "type", "submit").R(b.Wrap(func() { icon(b, "fetch") }), b.T(" Check remote")),
						),
						b.AClass("btn small", "href", "/git").T("Git →"),
					)
				}),
				panel(b, "Fleet", strconv.Itoa(len(m.Machines))+" machines", func() {
					rows := make([]barRow, 0, len(m.Machines))
					for col, name := range m.Machines {
						n := 0
						for _, row := range m.Rows {
							if row.Cells[col].Applies {
								n++
							}
						}
						note := ""
						if _, known := e.Man.Machines[name]; !known {
							note = "not in manifest"
						} else if name == m.This {
							note = "this one"
						}
						rows = append(rows, barRow{label: name, href: "/machines#m-" + name, value: n, total: len(m.Rows),
							tone: map[bool]string{true: "accent", false: "info"}[name == m.This], highlight: name == m.This, note: note})
					}
					barList(b, rows)
					b.DivClass("tag-cloud", "style", "margin-top:12px").R(b.Wrap(func() {
						for _, t := range strings.Split(knownTags(e), ", ") {
							b.SpanClass("pill").TE(t)
						}
					}))
				}, func() { b.AClass("btn small ghost", "href", "/matrix").T("Matrix →") }),
				panel(b, "Activity", "30 days", func() {
					activityChart(b, events, 30)
					recentEvents(b, events, 6)
				}, func() { b.AClass("btn small ghost", "href", "/log").T("All →") }),
				panel(b, "Health", "", func() {
					shown := 0
					b.UlClass("checks").R(b.Wrap(func() {
						for _, c := range checks {
							if c.Level == core.CheckOK || shown >= 5 {
								continue
							}
							shown++
							checkRow(b, c)
						}
					}))
					if shown == 0 {
						b.PClass("muted").T("Every check passes.")
					}
				}, func() { b.AClass("btn small ghost", "href", "/health").T("All checks →") }),
			),
		)
	}))
}

// kindCounts tallies items by state.
func kindCounts(items []core.ItemStatus) map[core.Kind]int {
	c := map[core.Kind]int{}
	for _, it := range items {
		c[it.Kind]++
	}
	return c
}

// kindSegs turns the tallies into meter segments, in the order a reader
// scans them: good, needs work, broken, not applicable.
func kindSegs(c map[core.Kind]int, withSkipped bool) []seg {
	s := []seg{
		{c[core.KindOK], "ok", "linked"},
		{c[core.KindMissing] + c[core.KindWrongLink] + c[core.KindBlocked], "warn", "pending"},
		{c[core.KindLeftover], "info", "leftover"},
		{c[core.KindSrcMissing], "bad", "missing in repo"},
	}
	if withSkipped {
		s = append(s, seg{c[core.KindSkipped], "off", "skipped"})
	}
	return s
}

func pct(n, total int) float64 {
	if total <= 0 {
		return 0
	}
	return float64(n) * 100 / float64(total)
}

// freshTone colours an age: ok until warnAfter, warn until badAfter, then bad.
func freshTone(t time.Time, warnAfter, badAfter time.Duration) string {
	switch age := time.Since(t); {
	case t.IsZero() || age > badAfter:
		return "bad"
	case age > warnAfter:
		return "warn"
	}
	return "ok"
}

func checkCounts(checks []core.Check) (warn, fail int) {
	for _, c := range checks {
		switch c.Level {
		case core.CheckWarn:
			warn++
		case core.CheckFail:
			fail++
		}
	}
	return warn, fail
}

// plural is "1 warning" / "3 warnings".
func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return strconv.Itoa(n) + " " + word + "s"
}

func orDash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}

// activityChart is one column per day for the last n days, from the event log.
func activityChart(b *element.Builder, events []state.Event, days int) {
	perDay := map[string]int{}
	for _, ev := range events {
		perDay[ev.At.Local().Format("2006-01-02")]++
	}
	cols := make([]column, days)
	now := time.Now()
	for i := 0; i < days; i++ {
		d := now.AddDate(0, 0, i-days+1).Format("2006-01-02")
		n := perDay[d]
		cols[i] = column{label: fmt.Sprintf("%s · %d event(s)", d, n), value: n, mark: i == days-1}
	}
	columns(b, cols)
	b.DivClass("axis").R(b.Span().TE(now.AddDate(0, 0, -days+1).Format("Jan 2")), b.Span().T("today"))
}

func recentEvents(b *element.Builder, events []state.Event, n int) {
	if len(events) == 0 {
		b.PClass("muted", "style", "margin-top:10px").T("Nothing recorded yet.")
		return
	}
	b.UlClass("plain", "style", "margin-top:10px").R(b.Wrap(func() {
		for i, ev := range events {
			if i >= n {
				break
			}
			b.Li().R(
				b.DivClass("split").R(b.StrongClass("action-"+ev.Action).TE(ev.Action), b.SpanClass("reason").TE(core.Ago(ev.At))),
				b.DivClass("reason").TE(ev.Detail),
			)
		}
	}))
}

// itemsTable is the shared item listing: the dashboard's compact version
// and the Items page's full one (with machine dots, git state and filters).
// cells and changed are only given for the full version.
func itemsTable(b *element.Builder, items []core.ItemStatus, m *core.MatrixReport, changes []gitx.Change,
	showSkipped, full bool, tableID string) {
	b.DivClass("tablewrap").R(
		b.Table("id", tableID).R(
			b.THead().R(b.Tr().R(
				b.Th().T("State"), b.Th().T("Destination"), b.Th().T("Repo path"), b.Th().T("Selected by"),
				b.Wrap(func() {
					if full {
						b.Th().T("Machines")
						b.Th().T("Git")
						b.Th().R()
					}
				}),
			)),
			b.TBody().R(
				element.ForEach(items, func(it core.ItemStatus) {
					if !showSkipped && it.Kind == core.KindSkipped {
						return
					}
					stateKey := map[bool]string{true: "attention", false: ""}[it.Kind.NeedsAction()]
					switch it.Kind {
					case core.KindOK:
						stateKey = "linked"
					case core.KindSkipped:
						stateKey = "skipped"
					}
					tags := strings.Join(it.Item.Tags, " ")
					search := strings.ToLower(it.Item.Src + " " + it.Dst + " " + tags + " " + strings.Join(it.Item.Only, " "))
					b.Tr("data-state", stateKey, "data-tags", tags, "data-search", search).R(
						b.Td().R(b.Wrap(func() {
							chip(b, it.Kind)
							switch {
							case it.Kind == core.KindWrongLink:
								b.DivClass("reason").TE("points to ", it.Target)
							case it.Reason != "":
								b.DivClass("reason").TE(it.Reason)
							}
						})),
						b.TdClass("path").TE(it.Dst),
						b.TdClass("path").R(b.A("href", "/items/"+strconv.Itoa(it.Index)).TE(it.Item.Src)),
						b.Td().R(b.Wrap(func() { selectors(b, it.Item.Tags, it.Item.Only, it.Item.Except) })),
						b.Wrap(func() {
							if !full {
								return
							}
							b.Td().R(b.SpanClass("dots").R(b.Wrap(func() {
								if m == nil {
									return
								}
								for col, name := range m.Machines {
									cell := m.Rows[it.Index].Cells[col]
									title := name + ": receives it"
									if !cell.Applies {
										title = name + ": " + cell.Reason
									}
									b.SpanClass("dot "+map[bool]string{true: "on", false: ""}[cell.Applies], "title", title).R()
								}
							})))
							b.Td().R(b.Wrap(func() { gitChip(b, it.Item.Src, changes) }))
							b.Td().R(b.AClass("btn small ghost", "href", "/items/"+strconv.Itoa(it.Index)).T("Open"))
						}),
					)
				}),
			),
		),
	)
}

// gitChip says whether an item's files have uncommitted changes, from the
// porcelain list the caller already has (no git call per row).
func gitChip(b *element.Builder, src string, changes []gitx.Change) {
	n, untracked := 0, false
	for _, c := range changes {
		if c.Path == src || strings.HasPrefix(c.Path, strings.TrimSuffix(src, "/")+"/") ||
			strings.HasPrefix(src, strings.TrimSuffix(c.Path, "/")+"/") {
			n++
			untracked = untracked || c.Untracked()
		}
	}
	switch {
	case n == 0:
		b.SpanClass("chip off").T("clean")
	case untracked:
		b.SpanClass("chip info").T("new")
	default:
		b.SpanClass("chip todo").F("%d changed", n)
	}
}

func lastEvent(b *element.Builder, label string, ev *state.Event) {
	if ev == nil {
		return
	}
	b.DivClass("muted").TE(label, " ", ev.At.Local().Format("2006-01-02 15:04"), " — ", ev.Detail)
}

// selectors shows what restricts an item, or says plainly that nothing does.
func selectors(b *element.Builder, tags, only, except []string) {
	if len(tags)+len(only)+len(except) == 0 {
		b.SpanClass("muted").T("every machine")
		return
	}
	tagList(b, "tag", tags)
	tagList(b, "only", only)
	tagList(b, "except", except)
}

// describeStep words an apply step; empty for steps that change nothing.
func describeStep(s core.ApplyStep) string {
	switch s.Action {
	case core.ActLink:
		return "create link to " + s.Item.Src
	case core.ActRepoint:
		return "repoint link (now: " + s.Target + ")"
	case core.ActBackup:
		return "move existing file to " + filepath.Base(s.Backup) + ", then link to " + s.Item.Src
	case core.ActPrune:
		return "remove link — " + s.Reason
	case core.ActFailed:
		return "would fail: " + core.Describe(s.Err)
	}
	return ""
}

// ── Items ────────────────────────────────────────────────────────────────

// itemsPage is every item with filters: by state, by tag, by text.
// Filtering is client-side over the rendered rows (ui.js); without script
// the full list is simply shown.
func itemsPage(ctx rweb.Context, e *core.Env) error {
	items, err := core.ItemStatuses(e, e.Machine)
	if err != nil {
		return err
	}
	m, err := core.Matrix(e)
	if err != nil {
		return err
	}
	info, err := (gitx.Repo{Dir: e.Repo}).Status(false, 0)
	if err != nil {
		return err
	}
	changes := gitx.ParsePorcelain(info.Dirty)
	counts := kindCounts(items)

	tagSet := map[string]bool{}
	for _, it := range e.Man.Items {
		for _, t := range it.Tags {
			tagSet[t] = true
		}
	}
	tags := make([]string, 0, len(tagSet))
	for t := range tagSet {
		tags = append(tags, t)
	}
	sort.Strings(tags)

	return ctx.WriteHTML(layout(ctx, e, "/items", "Items", func(b *element.Builder) {
		pageHead(b, "Items", "Every [[item]] in cfgsync.toml and its state on "+e.Machine+". Dots show which machines receive each one.",
			func() {
				b.AClass("btn", "href", "/unlinked").T("Link a repo file…")
			},
			func() {
				b.AClass("btn primary", "href", "/adopt").R(b.Wrap(func() { icon(b, "adopt") }), b.T(" Adopt from this machine"))
			},
		)
		b.DivClass("kpis").R(
			b.Wrap(func() {
				kpi(b, "Items", strconv.Itoa(len(items)), "", strconv.Itoa(len(e.Man.Machines))+" machines in the manifest")
			}),
			b.Wrap(func() { kpi(b, "Linked here", strconv.Itoa(counts[core.KindOK]), "ok", "") }),
			b.Wrap(func() {
				n := 0
				for _, it := range items {
					if it.Kind.NeedsAction() {
						n++
					}
				}
				kpi(b, "Need attention", strconv.Itoa(n), toneIf(n > 0, "warn"), "")
			}),
			b.Wrap(func() { kpi(b, "Skipped here", strconv.Itoa(counts[core.KindSkipped]), "off", "for other machines") }),
		)
		b.DivClass("filters", "data-filter-for", "items-table").R(
			b.Input("type", "text", "class", "input", "placeholder", "Filter…  ( / )", "data-filter-input", "1",
				"autocomplete", "off", "spellcheck", "false").R(),
			segmented(b, "f-state", "all", []opt{{"all", "All"}, {"attention", "Needs attention"}, {"linked", "Linked"}, {"skipped", "Skipped"}}),
			b.SelectClass("input", "data-filter-tag", "1", "style", "max-width:180px").R(
				b.Option("value", "").T("any tag"),
				b.Wrap(func() {
					for _, t := range tags {
						b.Option("value", t).TE(t)
					}
				}),
			),
			b.SpanClass("count").R(),
		)
		itemsTable(b, items, m, changes, true, true, "items-table")
	}))
}

// ── Matrix ───────────────────────────────────────────────────────────────

// matrix is machines × items from the manifest alone, plus a what-if
// column: a machine that does not exist yet, evaluated by the real Select.
func matrix(ctx rweb.Context, e *core.Env) error {
	m, err := core.Matrix(e)
	if err != nil {
		return err
	}
	req := ctx.Request()
	simName, simTags := strings.TrimSpace(req.QueryParam("sim_name")), req.QueryParam("sim_tags")
	simulating := req.QueryParam("sim") == "1"
	var sim []core.ItemStatus
	var simErr error
	if simulating {
		ds, err := core.Simulate(e, simName, core.SplitList(simTags))
		if err != nil {
			simErr = err
		}
		for i, d := range ds {
			sim = append(sim, core.ItemStatus{Index: i, Item: d.Item, Reason: d.Reason,
				Kind: map[bool]core.Kind{true: core.KindOK, false: core.KindSkipped}[d.Applies]})
		}
	}

	return ctx.WriteHTML(layout(ctx, e, "/matrix", "Matrix", func(b *element.Builder) {
		pageHead(b, "Machines × items", "Which machine consumes what, worked out from cfgsync.toml alone — "+
			"so it is just as true for machines other than this one. Hover a dash for the reason.")

		panel(b, "What-if", "simulate a machine", func() {
			b.Div("id", "whatif").R()
			b.Form("method", "get", "action", "/matrix", "class", "inline").R(
				b.Input("type", "hidden", "name", "sim", "value", "1").R(),
				b.Input("type", "text", "name", "sim_name", "value", simName, "placeholder", "name (optional, matters for only/except)",
					"autocomplete", "off", "spellcheck", "false").R(),
				b.Input("type", "text", "name", "sim_tags", "value", simTags, "placeholder", "tags, comma separated — e.g. personal, mac",
					"autocomplete", "off", "spellcheck", "false").R(),
				b.ButtonClass("btn primary", "type", "submit").T("Simulate"),
				b.Wrap(func() {
					if simulating {
						b.AClass("btn ghost", "href", "/matrix").T("Clear")
					}
				}),
			)
			b.DivClass("help").TE("Before registering a new machine: see exactly what it would receive. Known tags: " + knownTags(e))
			if simErr != nil {
				b.DivClass("banner bad", "style", "margin-top:10px").TE("This machine would make the manifest inconsistent: ", core.Describe(simErr))
			}
		})

		thisCls := func(name, base string) string {
			if name == m.This {
				return strings.TrimSpace(base + " this")
			}
			return base
		}
		totals := make([]int, len(m.Machines))
		simTotal := 0
		b.DivClass("tablewrap").R(
			b.Table().R(
				b.THead().R(b.Tr().R(
					b.Th().T("Repo path"), b.Th().T("Destination"), b.Th().T("Selected by"),
					element.ForEach(m.Machines, func(name string) {
						b.ThClass(thisCls(name, "center")).R(
							b.TE(name),
							b.Wrap(func() {
								b.Br().R()
								tags := e.Man.Machines[name].Tags
								if _, known := e.Man.Machines[name]; !known {
									b.SpanClass("reason").T("not in manifest")
								}
								tagList(b, "tag", tags)
							}),
						)
					}),
					b.Wrap(func() {
						if simulating && simErr == nil {
							b.ThClass("center this").R(b.T("what-if"), b.Br().R(), b.Wrap(func() { tagList(b, "tag", core.SplitList(simTags)) }))
						}
					}),
				)),
				b.TBody().R(
					element.ForEach(m.Rows, func(row core.MatrixRow) {
						b.Tr().R(
							b.TdClass("path").R(b.A("href", "/items/"+strconv.Itoa(row.Index)).TE(row.Item.Src)),
							b.TdClass("path").TE(row.Dst),
							b.Td().R(b.Wrap(func() { selectors(b, row.Item.Tags, row.Item.Only, row.Item.Except) })),
							b.Wrap(func() {
								for col, cell := range row.Cells {
									cls := thisCls(m.Machines[col], "center")
									if cell.Applies {
										totals[col]++
										b.TdClass(cls).R(b.SpanClass("yes", "title", m.Machines[col]+" receives it").T("●"))
									} else {
										b.TdClass(cls).R(b.SpanClass("no", "title", cell.Reason).T("–"))
									}
								}
								if simulating && simErr == nil && row.Index < len(sim) {
									s := sim[row.Index]
									if s.Kind == core.KindOK {
										simTotal++
										b.TdClass("center this").R(b.SpanClass("yes").T("●"))
									} else {
										b.TdClass("center this").R(b.SpanClass("no", "title", s.Reason).T("–"))
									}
								}
							}),
						)
					}),
				),
				b.TFoot().R(b.Tr().R(
					b.Td("colspan", "3").T("Items received"),
					b.Wrap(func() {
						for col := range m.Machines {
							b.TdClass(thisCls(m.Machines[col], "center")).TE(strconv.Itoa(totals[col]))
						}
						if simulating && simErr == nil {
							b.TdClass("center this").TE(strconv.Itoa(simTotal))
						}
					}),
				)),
			),
		)
	}))
}

// ── Item ─────────────────────────────────────────────────────────────────

func itemPage(ctx rweb.Context, e *core.Env) error {
	idx, err := strconv.Atoi(ctx.Request().PathParam("index"))
	if err != nil || idx < 0 || idx >= len(e.Man.Items) {
		return httpError{404, serr.New("no such item", "index", ctx.Request().PathParam("index"))}
	}
	statuses, err := core.ItemStatuses(e, e.Machine)
	if err != nil {
		return err
	}
	m, err := core.Matrix(e)
	if err != nil {
		return err
	}
	st, item := statuses[idx], e.Man.Items[idx]
	git := gitx.Repo{Dir: e.Repo}

	// Which file to show: the src itself, or — for a directory item — the
	// one named by ?file=, which must resolve to somewhere inside the src.
	srcAbs := e.Link.SrcPath(item.Src)
	info, statErr := os.Stat(srcAbs)
	isDir := statErr == nil && info.IsDir()

	showRel := item.Src // repo-relative path of the file on display
	var listing []string
	if isDir {
		listing = listFiles(srcAbs)
		showRel = ""
		if f := ctx.Request().QueryParam("file"); f != "" {
			rel, err := insideDir(item.Src, f)
			if err != nil {
				return err
			}
			showRel = rel
		}
	}

	diff, _ := git.Diff(item.Src)
	history, _ := git.LogPath(8, item.Src)
	noAutoReload(ctx) // the settings form below must not be reloaded away

	return ctx.WriteHTML(layout(ctx, e, "/items", item.Src, func(b *element.Builder) {
		pageHead(b, item.Src, st.Dst, func() {
			if showRel != "" && statErr == nil {
				b.AClass("btn primary", "href", "/edit?path="+url.QueryEscape(showRel)).R(b.Wrap(func() { icon(b, "edit") }), b.T(" Edit file"))
			}
		})

		b.DivClass("grid g-main").R(
			b.Div().R(
				b.Wrap(func() {
					if diff == "" {
						return
					}
					panel(b, "Uncommitted changes", "", func() { renderDiff(b, diff) })
				}),
				b.Wrap(func() {
					if !isDir {
						return
					}
					panel(b, "Files", strconv.Itoa(len(listing)), func() {
						b.Ul("class", "files").R(
							element.ForEach(listing, func(rel string) {
								b.Li().R(b.A("href", "/items/"+strconv.Itoa(idx)+"?file="+url.QueryEscape(rel)).TE(rel))
							}),
						)
						if len(listing) >= maxListFiles {
							b.PClass("muted").F("Showing the first %d.", maxListFiles)
						}
					})
				}),
				b.Wrap(func() {
					if showRel == "" || statErr != nil {
						return
					}
					panel(b, "Contents", showRel, func() { renderFile(b, filepath.Join(e.Repo, showRel)) },
						func() {
							b.AClass("btn small", "href", "/edit?path="+url.QueryEscape(showRel)).R(b.Wrap(func() { icon(b, "edit") }), b.T(" Edit"))
						})
				}),
				b.Wrap(func() {
					if len(history) == 0 {
						return
					}
					panel(b, "History", "", func() { commitList(b, history, nil) })
				}),
			),
			b.Div().R(
				panel(b, "State here", "", func() {
					b.Dl("class", "kv").R(
						b.Dt().T("State"), b.Dd().R(b.Wrap(func() {
							chip(b, st.Kind)
							if st.Reason != "" {
								b.SpanClass("reason").TE(" ", st.Reason)
							}
							if st.Kind == core.KindWrongLink {
								b.SpanClass("reason").TE(" points to ", st.Target)
							}
						})),
						b.Dt().TE("Destination"), b.Dd("class", "mono").TE(st.Dst),
						b.Dt().T("Selected by"), b.Dd().R(b.Wrap(func() { selectors(b, item.Tags, item.Only, item.Except) })),
						b.Dt().T("Machines"), b.Dd().R(b.Wrap(func() {
							for col, name := range m.Machines {
								if cell := m.Rows[idx].Cells[col]; cell.Applies {
									b.SpanClass("pill tag").TE(name)
								} else {
									b.SpanClass("pill struck", "title", cell.Reason).TE(name)
								}
							}
						})),
						b.Dt().T("In git"), b.Dd().R(b.Wrap(func() {
							switch {
							case statErr != nil:
								b.SpanClass("chip bad").T("path does not exist in the repo")
							case !git.IsTracked(item.Src):
								b.SpanClass("chip todo").T("untracked — not committed yet")
							case diff != "":
								b.SpanClass("chip todo").T("modified since last commit")
							default:
								b.SpanClass("chip ok").T("committed, unchanged")
							}
						})),
					)
				}),
				panel(b, "Item settings", "", func() {
					b.Form("method", "post", "action", "/items/"+strconv.Itoa(idx)).R(
						b.Wrap(func() { itemFields(b, e, item, true) }),
						b.DivClass("actions").R(b.ButtonClass("btn primary", "type", "submit").T("Save item")),
					)
				}),
				panel(b, "Remove", "", func() {
					b.Form("method", "post", "action", "/items/"+strconv.Itoa(idx)+"/delete").R(
						b.P().T("Removes the item from cfgsync.toml on every machine. The file stays in the repo. ",
							"Other machines remove their link at their next apply or sync."),
						b.Wrap(func() {
							if st.Kind != core.KindOK {
								return // nothing linked here, so nothing to keep
							}
							b.Label("class", "check").R(
								b.Input("type", "checkbox", "name", "keep", "value", "1", "checked", "checked").R(),
								b.T(" Keep it working on this machine: replace the link with a real copy of the file"),
							)
							b.DivClass("help").T("Unticked, the link is removed and this machine no longer has the file in place.")
						}),
						b.DivClass("actions").R(b.ButtonClass("btn danger", "type", "submit").T("Remove item")),
					)
				}),
			),
		)
	}))
}

// commitList renders commits as a compact list; unpushed ones are marked.
func commitList(b *element.Builder, cs []gitx.Commit, unpushed map[string]bool) {
	b.UlClass("plain").R(b.Wrap(func() {
		for _, c := range cs {
			b.Li().R(
				b.DivClass("split").R(
					b.Span().R(b.SpanClass("hash").TE(c.Hash), b.TE(" ", c.Subject)),
					b.Wrap(func() {
						if unpushed[c.Hash] {
							b.SpanClass("chip info").T("not pushed")
						}
					}),
				),
				b.DivClass("reason").TE(c.Author, " · ", c.When.Local().Format("2006-01-02 15:04"), " · ", core.Ago(c.When)),
			)
		}
	}))
}

// ── Unlinked ─────────────────────────────────────────────────────────────

func unlinked(ctx rweb.Context, e *core.Env) error {
	groups, err := core.Unlinked(e)
	if err != nil {
		return err
	}
	total := 0
	for _, g := range groups {
		total += len(g.Files)
	}
	return ctx.WriteHTML(layout(ctx, e, "/unlinked", "Unlinked", func(b *element.Builder) {
		pageHead(b, "Recorded, but linked nowhere", "Files the repo tracks that no manifest item consumes. Archives and IDE exports "+
			"belong here; a config file here is usually one that was committed and never wired into cfgsync.toml.")
		b.DivClass("kpis").R(
			b.Wrap(func() { kpi(b, "Files", strconv.Itoa(total), "", "tracked, consumed by no item") }),
			b.Wrap(func() { kpi(b, "Groups", strconv.Itoa(len(groups)), "", "top-level entries") }),
		)
		rows := make([]barRow, 0, len(groups))
		for _, g := range groups {
			rows = append(rows, barRow{label: g.Name, value: len(g.Files), total: total, tone: "info"})
		}
		sort.Slice(rows, func(i, j int) bool { return rows[i].value > rows[j].value })
		b.DivClass("grid g-main").R(
			panel(b, "Contents", "", func() {
				for _, g := range groups {
					if !strings.HasSuffix(g.Name, "/") {
						b.Div("class", "mono").R(b.Wrap(func() { unlinkedFile(b, g.Name) }))
						continue
					}
					b.Details().R(
						b.Summary().R(b.SpanClass("mono").TE(g.Name), b.SpanClass("muted").F("  %d file(s)", len(g.Files))),
						b.Ul("class", "files").R(element.ForEach(g.Files, func(f string) { b.Li().R(b.Wrap(func() { unlinkedFile(b, f) })) })),
					)
				}
			}),
			panel(b, "By size of group", "", func() { barList(b, rows) }),
		)
	}))
}

// unlinkedFile is one row of the Unlinked page: the path, and a way to give
// it an item.
func unlinkedFile(b *element.Builder, rel string) {
	b.TE(rel)
	b.T(" ")
	b.AClass("rowlink", "href", "/items/new?src="+url.QueryEscape(rel)).T("link…")
}

// ── Log ──────────────────────────────────────────────────────────────────

func eventLog(ctx rweb.Context, e *core.Env) error {
	var events []state.Event
	if e.St != nil {
		var err error
		if events, err = e.St.Events(500); err != nil {
			return err
		}
	}
	byAction := map[string]int{}
	for _, ev := range events {
		byAction[ev.Action]++
	}
	actions := make([]string, 0, len(byAction))
	for a := range byAction {
		actions = append(actions, a)
	}
	sort.Strings(actions)

	return ctx.WriteHTML(layout(ctx, e, "/log", "Activity", func(b *element.Builder) {
		pageHead(b, "Activity on this machine", "Every apply, adopt, edit and sync made here, newest first. Kept in the local state database.")
		b.DivClass("grid g-main").R(
			panel(b, "Last 60 days", "", func() { activityChart(b, events, 60) }),
			panel(b, "By kind", "", func() {
				rows := make([]barRow, 0, len(actions))
				for _, a := range actions {
					rows = append(rows, barRow{label: a, value: byAction[a], total: len(events), tone: "accent"})
				}
				barList(b, rows)
			}),
		)
		if len(events) == 0 {
			b.DivClass("panel empty").T("Nothing recorded yet.")
			return
		}
		b.DivClass("filters", "data-filter-for", "log-table").R(
			b.Input("type", "text", "class", "input", "placeholder", "Filter…  ( / )", "data-filter-input", "1", "autocomplete", "off").R(),
			b.SelectClass("input", "data-filter-tag", "1", "style", "max-width:180px").R(
				b.Option("value", "").T("any kind"),
				b.Wrap(func() {
					for _, a := range actions {
						b.Option("value", a).TE(a)
					}
				}),
			),
			b.SpanClass("count").R(),
		)
		b.DivClass("tablewrap").R(b.Table("id", "log-table").R(
			b.THead().R(b.Tr().R(b.Th().T("When"), b.Th().T("Kind"), b.Th().T("Detail"))),
			b.TBody().R(element.ForEach(events, func(ev state.Event) {
				b.Tr("data-tags", ev.Action, "data-search", strings.ToLower(ev.Action+" "+ev.Detail)).R(
					b.TdClass("path").R(b.TE(ev.At.Local().Format("2006-01-02 15:04:05")), b.DivClass("reason").TE(core.Ago(ev.At))),
					b.Td().R(b.SpanClass("chip "+eventTone(ev.Action)).TE(ev.Action)),
					b.Td().TE(ev.Detail),
				)
			})),
		))
	}))
}

func eventTone(action string) string {
	switch action {
	case "sync":
		return "info"
	case "apply":
		return "ok"
	case "adopt", "edit":
		return "todo"
	}
	return "off"
}
