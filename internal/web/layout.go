package web

import (
	"strconv"
	"strings"

	"github.com/rohanthewiz/cfgsync/internal/core"
	"github.com/rohanthewiz/cfgsync/internal/manifest"
	"github.com/rohanthewiz/element"
	"github.com/rohanthewiz/rweb"
)

// Escaping rule for this package. element has two text terminators, and
// choosing between them is the whole XSS story here:
//
//	T(...)   writes its arguments verbatim — for literals written in this
//	         package, the only place markup such as <code> may appear
//	TE(...)  HTML-escapes them — for everything else
//
// Nearly everything these pages show originates outside the program (paths,
// file contents, git output, manifest values, error text), so TE is the
// default and a T() holding anything but string literals is a bug. Attribute
// values need no helper: element escapes the double quote, the one character
// that can end a quoted attribute.

type navItem struct{ href, label, icon string }

// navGroup is a titled section of the sidebar.
type navGroup struct {
	title string
	items []navItem
}

// navGroups is the sidebar, and also the page list of the command palette.
// The grouping follows the work: look (Overview), decide what goes where
// (Configuration), move it between machines (Repo), and the rest.
var navGroups = []navGroup{
	{"Overview", []navItem{
		{"/", "Dashboard", "dashboard"},
		{"/health", "Health", "health"},
		{"/log", "Activity", "log"},
	}},
	{"Configuration", []navItem{
		{"/items", "Items", "items"},
		{"/matrix", "Matrix", "matrix"},
		{"/machines", "Machines", "machines"},
		{"/edit?path=" + manifest.FileName, "Manifest", "manifest"},
	}},
	{"Repo", []navItem{
		{"/sync", "Sync", "sync"},
		{"/git", "Git", "git"},
		{"/jobs", "Sync history", "jobs"},
		{"/unlinked", "Unlinked", "unlinked"},
		{"/adopt", "Adopt", "adopt"},
	}},
	{"System", []navItem{
		{"/settings", "Settings", "settings"},
	}},
}

// layout wraps a page body in the shared chrome:
//
//	┌──────────┬───────────────────────────────────────────────────┐
//	│ sidebar  │ top bar: live pills (branch, dirty, ↑↓, pending)  │
//	│  brand   │          quick actions, ⌘K, theme                 │
//	│  nav     ├───────────────────────────────────────────────────┤
//	│  groups  │ warnings · flash                                  │
//	│          │ page body                                         │
//	│  live ●  │                                                   │
//	└──────────┴───────────────────────────────────────────────────┘
//
// e may be nil (the error page can be reached before an Env exists, and the
// job page renders without one while a sync holds the lock); the machine
// name then comes from the live pulse. The pulse also supplies the top
// bar's numbers, so drawing the chrome never runs git.
func layout(ctx rweb.Context, e *core.Env, active, title string, body func(b *element.Builder)) string {
	fl := takeFlash(ctx)
	ui := settingsFor(ctx)
	srv := serverOf(ctx)
	var p pulse
	var running *job
	if srv != nil {
		p, running = srv.getPulse(), srv.runningJob()
	}
	machine := p.Machine
	if e != nil {
		machine = e.Machine
	}

	b := element.AcquireBuilder()
	defer element.ReleaseBuilder(b)

	htmlAttrs := []string{"lang", "en"}
	if ui.Theme == "light" || ui.Theme == "dark" {
		htmlAttrs = append(htmlAttrs, "data-theme", ui.Theme)
	}
	bodyCls := "app"
	if ui.Compact {
		bodyCls += " compact"
	}
	noReload := ctx != nil && ctx.Has("noreload")

	b.Html(htmlAttrs...).R(
		b.Head().R(
			b.Meta("charset", "utf-8").R(),
			b.Meta("name", "viewport", "content", "width=device-width, initial-scale=1").R(),
			b.Title().TE(title, " · cfgsync"),
			b.Link("rel", "stylesheet", "href", "/css/app.css").R(),
			// No inline script anywhere: the Content-Security-Policy set in
			// server.go allows scripts from this origin only, so even markup
			// that slipped past TE() could not execute. ui.js is deferred so
			// the page paints first; nothing on it needs the script to work.
			b.Script("src", "/ui.js", "defer", "defer").R(),
		),
		b.Body("class", bodyCls, "data-autorefresh", boolAttr(ui.AutoRefresh && !noReload), "data-active", active).R(
			b.AsideClass("sidebar").R(
				b.AClass("brand", "href", "/").R(
					b.SpanClass("brand-mark").T("↻"),
					b.SpanClass("brand-name").T("cfgsync"),
				),
				b.Wrap(func() {
					for _, g := range navGroups {
						b.DivClass("nav-group").R(
							b.DivClass("nav-title").TE(g.title),
							b.Wrap(func() {
								for _, n := range g.items {
									cls := "nav-link"
									if n.href == active {
										cls += " active"
									}
									b.AClass(cls, "href", n.href).R(
										b.Wrap(func() { icon(b, n.icon) }),
										b.SpanClass("nav-label").TE(n.label),
										b.Wrap(func() { navBadge(b, n.href, p, running) }),
									)
								}
							}),
						)
					}
				}),
				b.DivClass("sidebar-foot").R(
					b.DivClass("machine-mini", "title", machineSource(e)).R(
						b.SpanClass("mm-label").T("this machine"),
						b.SpanClass("mm-name mono", "data-pulse", "machine").TE(machine),
					),
					b.DivClass("live", "data-live-dot", "1", "title", "live updates").R(
						b.SpanClass("live-dot").R(), b.SpanClass("live-text").T("connecting…"),
					),
				),
			),
			b.DivClass("main-col").R(
				b.HeaderClass("topbar").R(
					b.DivClass("pills").R(b.Wrap(func() { topPills(b, p) })),
					b.DivClass("top-actions").R(
						b.Wrap(func() {
							if running != nil {
								b.AClass("btn small running", "href", "/jobs/"+running.key).R(
									b.SpanClass("spinner").R(), b.TE(" ", running.title, " running…"))
							}
						}),
						b.Form("method", "post", "action", "/fetch", "class", "inline-form").R(
							b.Input("type", "hidden", "name", "back", "value", currentPath(ctx)).R(),
							b.ButtonClass("btn small ghost", "type", "submit", "title", "git fetch — refresh ahead/behind").R(
								b.Wrap(func() { icon(b, "fetch") }), b.T(" Fetch")),
						),
						b.AClass("btn small ghost", "href", "/#plan", "title", "Preview and run apply").R(
							b.Wrap(func() { icon(b, "apply") }), b.T(" Apply")),
						b.AClass("btn small primary", "href", "/sync", "title", "Commit, pull, apply, push").R(
							b.Wrap(func() { icon(b, "sync") }), b.T(" Sync")),
						b.ButtonClass("btn small ghost palette-btn", "type", "button", "data-palette-open", "1", "title", "Command palette").R(
							b.Wrap(func() { icon(b, "search") }), b.Ele("kbd").T("⌘K")),
						b.Form("method", "post", "action", "/settings", "class", "inline-form").R(
							b.Input("type", "hidden", "name", "theme", "value", nextTheme(ui.Theme)).R(),
							b.Input("type", "hidden", "name", "back", "value", currentPath(ctx)).R(),
							b.ButtonClass("btn small ghost icon-only", "type", "submit", "title", "Theme: "+ui.Theme+" (click for "+nextTheme(ui.Theme)+")").R(
								b.Wrap(func() { icon(b, themeIcon(ui.Theme)) })),
						),
					),
				),
				b.Main("class", "content").R(
					b.Wrap(func() {
						if e != nil {
							for _, w := range e.Warnings {
								b.DivClass("banner warn").TE(w)
							}
						}
						if fl.msg != "" {
							b.DivClass("banner flash " + fl.kind).TE(fl.msg)
						}
						body(b)
					}),
				),
			),
			// Command palette. A <dialog> so the browser handles focus,
			// Escape and the backdrop; ui.js fills the list from /api/palette.
			b.DialogClass("palette", "id", "palette").R(
				b.Input("type", "text", "class", "palette-input", "placeholder", "Jump to a page, item, machine or action…",
					"autocomplete", "off", "spellcheck", "false", "aria-label", "Search").R(),
				b.UlClass("palette-list").R(),
				b.DivClass("palette-foot").T("↑↓ to move · Enter to open · Esc to close"),
			),
			b.DivClass("toasts", "id", "toasts", "aria-live", "polite").R(),
		),
	)
	return b.String()
}

// topPills are the top bar's live numbers. Each carries data-pulse so ui.js
// can update it in place from a pulse event without reloading.
func topPills(b *element.Builder, p pulse) {
	branch := p.Branch
	if branch == "" {
		branch = "—"
	}
	b.AClass("pill-stat", "href", "/git", "title", "branch").R(
		b.Wrap(func() { icon(b, "git") }), b.SpanClass("mono", "data-pulse", "branch").TE(branch))
	b.AClass("pill-stat "+toneIf(p.Dirty > 0, "warn"), "href", "/git", "title", "uncommitted changes", "data-pulse-tone", "dirty").R(
		b.SpanClass("pv", "data-pulse", "dirty").TE(strconv.Itoa(p.Dirty)), b.T(" uncommitted"))
	b.AClass("pill-stat "+toneIf(p.Ahead > 0, "info"), "href", "/sync", "title", "commits to push", "data-pulse-tone", "ahead").R(
		b.T("↑"), b.SpanClass("pv", "data-pulse", "ahead").TE(strconv.Itoa(p.Ahead)))
	b.AClass("pill-stat "+toneIf(p.Behind > 0, "warn"), "href", "/sync", "title", "commits to pull (as of last fetch)", "data-pulse-tone", "behind").R(
		b.T("↓"), b.SpanClass("pv", "data-pulse", "behind").TE(strconv.Itoa(p.Behind)))
	// With the machine's name unknown there is no plan to link to (the
	// dashboard does not render one), so the pill points at Health, which
	// says why and what to do.
	pendHref, pendTitle := "/#plan", "links apply would change"
	if p.NameUnknown {
		pendHref, pendTitle = "/health", "unknown: this machine's name could not be read, so apply has no plan"
	}
	b.AClass("pill-stat "+toneIf(p.Pending > 0 && !p.NameUnknown, "warn"), "href", pendHref, "title", pendTitle, "data-pulse-tone", "pending").R(
		b.SpanClass("pv", "data-pulse", "pending").TE(p.pendingText()), b.T(" to apply"))
	b.SpanClass("pill-stat quiet", "title", "last contact with the remote").R(
		b.T("fetched "), b.SpanClass("pv", "data-pulse", "fetched").TE(core.Ago(p.LastFetch)))
	if p.Rebase {
		b.AClass("pill-stat bad", "href", "/git").T("rebase stopped")
	}
}

// navBadge puts a live count beside the nav entries that have one.
func navBadge(b *element.Builder, href string, p pulse, running *job) {
	var n int
	var key, tone string
	switch href {
	case "/":
		if p.NameUnknown { // see pulse.NameUnknown: a guessed count is not shown
			b.SpanClass("nav-badge", "data-pulse", "pending", "title", "this machine's name is unknown").T("?")
			return
		}
		n, key, tone = p.Pending, "pending", "warn"
	case "/git":
		n, key, tone = p.Dirty, "dirty", "warn"
	case "/sync":
		n, key, tone = p.Ahead+p.Behind, "aheadbehind", "info"
		if running != nil {
			b.SpanClass("nav-badge spin").R(b.SpanClass("spinner").R())
			return
		}
	default:
		return
	}
	cls := "nav-badge tone-" + tone
	if n == 0 {
		cls += " zero"
	}
	b.SpanClass(cls, "data-pulse", key).TE(strconv.Itoa(n))
}

func toneIf(cond bool, tone string) string {
	if cond {
		return tone
	}
	return ""
}

func boolAttr(v bool) string {
	if v {
		return "1"
	}
	return "0"
}

func nextTheme(t string) string {
	switch t {
	case "auto":
		return "light"
	case "light":
		return "dark"
	}
	return "auto"
}

func themeIcon(t string) string {
	switch t {
	case "light":
		return "sun"
	case "dark":
		return "moon"
	}
	return "auto"
}

func machineSource(e *core.Env) string {
	if e == nil {
		return ""
	}
	return "name from " + e.MachineSource
}

// currentPath is the request's path and query, for forms that return the
// user to where they were. Only ever used as a same-site redirect target.
func currentPath(ctx rweb.Context) string {
	if ctx == nil {
		return "/"
	}
	p := ctx.Request().Path()
	if q := ctx.Request().Query(); q != "" {
		p += "?" + q
	}
	return p
}

// noAutoReload marks a page that live reload must leave alone: one with a
// form whose half-typed content a reload would throw away.
func noAutoReload(ctx rweb.Context) {
	if ctx != nil {
		ctx.Set("noreload", true)
	}
}

// ── page building blocks ─────────────────────────────────────────────────
//
// Small helpers so every page is assembled from the same few parts. Each
// returns any (always nil) so it can sit inside an element R(...) list,
// where children are written as their arguments are evaluated.

// pageHead is a page's title row with a one-line description.
func pageHead(b *element.Builder, title, desc string, actions ...func()) any {
	b.DivClass("page-head").R(
		b.Div().R(
			b.H1().TE(title),
			b.Wrap(func() {
				if desc != "" {
					b.PClass("page-desc").TE(desc)
				}
			}),
		),
		b.DivClass("page-actions").R(b.Wrap(func() {
			for _, a := range actions {
				a()
			}
		})),
	)
	return nil
}

// panel is a titled card. badge, when set, is a small label beside the title.
func panel(b *element.Builder, title, badge string, body func(), headActions ...func()) any {
	b.SectionClass("panel").R(
		b.Wrap(func() {
			if title == "" {
				return
			}
			b.DivClass("panel-head").R(
				b.H2().R(b.TE(title), b.Wrap(func() {
					if badge != "" {
						b.SpanClass("panel-badge").TE(badge)
					}
				})),
				b.DivClass("panel-actions").R(b.Wrap(func() {
					for _, a := range headActions {
						a()
					}
				})),
			)
		}),
		b.DivClass("panel-body").R(b.Wrap(body)),
	)
	return nil
}

// field is a labelled form row.
func field(b *element.Builder, label, help string, input func()) any {
	b.DivClass("field").R(
		b.Wrap(func() {
			if label != "" {
				b.Label().TE(label)
			}
		}),
		b.Wrap(input),
		b.Wrap(func() {
			if help != "" {
				b.DivClass("help").TE(help)
			}
		}),
	)
	return nil
}

// toggle is a checkbox styled as a switch, with a label and help line. The
// hidden-then-checkbox pair is not used: the handler reads absence as off.
func toggle(b *element.Builder, name string, on bool, label, help string) any {
	attrs := []string{"type", "checkbox", "name", name, "value", "1", "class", "switch-input"}
	if on {
		attrs = append(attrs, "checked", "checked")
	}
	b.LabelClass("switch").R(
		b.Input(attrs...).R(),
		b.SpanClass("switch-track").R(b.SpanClass("switch-thumb").R()),
		b.SpanClass("switch-text").R(
			b.StrongClass("switch-label").TE(label),
			b.Wrap(func() {
				if help != "" {
					b.SpanClass("help").TE(help)
				}
			}),
		),
	)
	return nil
}

type opt struct{ value, label string }

// segmented is a radio group drawn as a segmented control.
func segmented(b *element.Builder, name, current string, opts []opt) any {
	b.DivClass("segmented", "role", "radiogroup").R(b.Wrap(func() {
		for _, o := range opts {
			attrs := []string{"type", "radio", "name", name, "value", o.value}
			if o.value == current {
				attrs = append(attrs, "checked", "checked")
			}
			b.Label().R(b.Input(attrs...).R(), b.Span().TE(o.label))
		}
	}))
	return nil
}

func errorPage(ctx rweb.Context, e *core.Env, err error) string {
	return layout(ctx, e, "", "Error", func(b *element.Builder) {
		pageHead(b, "Something is wrong", "")
		b.DivClass("banner bad").TE(core.Describe(err))
		b.PClass("muted").R(
			b.T("Nothing was changed. If this is about cfgsync.toml, fix it in the "),
			b.A("href", "/edit?path="+manifest.FileName).T("manifest editor"),
			b.T(" (which validates before saving) or by hand, and reload."),
		)
	})
}

// busyPage answers a request that could not get the lock because a job
// holds it. It links to the job, and ui.js reloads it when the job ends.
func busyPage(ctx rweb.Context, j *job) string {
	return layout(ctx, nil, "", "Busy", func(b *element.Builder) {
		pageHead(b, "A sync is running", "This page will load as soon as it finishes.")
		b.DivClass("banner info", "data-reload-on-job", "1").R(b.Wrap(func() {
			if j == nil {
				b.T("Another operation holds the repository. Reload in a moment.")
				return
			}
			b.SpanClass("spinner").R()
			b.TE(" ", j.title, " started ", core.Ago(j.started), ". ")
			b.A("href", "/jobs/"+j.key).T("Watch it live →")
		}))
	})
}

func signedOutPage() string {
	return layout(nil, nil, "", "Sign in", func(b *element.Builder) {
		pageHead(b, "This browser is not signed in", "")
		b.P().T("Open the link that ", "<code>cfgsync serve</code>", " printed in the terminal — the one ending in ",
			"<code>?token=…</code>", ". It sets a cookie, after which this address works by itself.")
	})
}

// chip renders an item state as a coloured label. The marker glyph from the
// CLI is kept inside it, so the two interfaces share a vocabulary.
func chip(b *element.Builder, k core.Kind) {
	cls, label := "chip ", ""
	switch k {
	case core.KindOK:
		cls, label = cls+"ok", "linked"
	case core.KindMissing:
		cls, label = cls+"todo", "missing"
	case core.KindWrongLink:
		cls, label = cls+"todo", "wrong link"
	case core.KindBlocked:
		cls, label = cls+"todo", "real file in the way"
	case core.KindSrcMissing:
		cls, label = cls+"bad", "missing in repo"
	case core.KindLeftover:
		cls, label = cls+"todo", "leftover link"
	default:
		cls, label = cls+"off", "skipped"
	}
	b.SpanClass(cls).R(
		b.Wrap(func() {
			// The CLI's glyph is shown for states that call for action, where
			// matching the terminal output helps. On "linked" and "skipped"
			// it only repeats the label ("ok linked").
			if k.NeedsAction() {
				b.SpanClass("glyph").TE(strings.TrimSpace(k.Marker()), " ")
			}
			b.TE(label)
		}),
	)
}

// tagList renders tags/only/except as small pills, or a dash when empty.
func tagList(b *element.Builder, kind string, vals []string) {
	if len(vals) == 0 {
		return
	}
	for _, v := range vals {
		b.SpanClass("pill "+kind, "title", kind).TE(v)
	}
}
