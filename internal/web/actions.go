package web

import (
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/rohanthewiz/cfgsync/internal/core"
	"github.com/rohanthewiz/cfgsync/internal/manifest"
	"github.com/rohanthewiz/cfgsync/internal/version"
	"github.com/rohanthewiz/element"
	"github.com/rohanthewiz/rweb"
	"github.com/rohanthewiz/serr"
)

// The handlers in this file change things. They all have the same outline —
// read the form, call one core function, redirect with a flash — and none of
// them decides anything: what is valid, what is safe, and what order the
// steps go in are core's business, so the CLI and these forms cannot differ.

// ── apply ────────────────────────────────────────────────────────────────

// doApply runs the plan the dashboard was showing. It is recomputed here
// rather than trusted from the page, so what runs is the plan as of now.
func doApply(ctx rweb.Context, e *core.Env) error {
	r, err := core.Apply(e, false)
	if err != nil {
		return failed(ctx, "/", err)
	}
	if r.Failed > 0 {
		var why []string
		for _, s := range r.Steps {
			if s.Action == core.ActFailed {
				why = append(why, s.Dst+": "+core.Describe(s.Err))
			}
		}
		return done(ctx, "/", "bad", "Applied with failures — "+r.Summary()+". "+strings.Join(why, "; "))
	}
	return done(ctx, "/", "good", "Applied: "+r.Summary())
}

// ── items ────────────────────────────────────────────────────────────────

func itemFromForm(ctx rweb.Context) manifest.Item {
	req := ctx.Request()
	return manifest.Item{
		Src:    req.FormValue("src"),
		Dst:    req.FormValue("dst"),
		Tags:   core.SplitList(req.FormValue("tags")),
		Only:   core.SplitList(req.FormValue("only")),
		Except: core.SplitList(req.FormValue("except")),
	}
}

func itemIndex(ctx rweb.Context, e *core.Env) (int, error) {
	idx, err := strconv.Atoi(ctx.Request().PathParam("index"))
	if err != nil || idx < 0 || idx >= len(e.Man.Items) {
		return 0, httpError{404, serr.New("no such item", "index", ctx.Request().PathParam("index"))}
	}
	return idx, nil
}

func doUpdateItem(ctx rweb.Context, e *core.Env) error {
	idx, err := itemIndex(ctx, e)
	if err != nil {
		return err
	}
	back := "/items/" + strconv.Itoa(idx)
	if err := core.UpdateItem(e, idx, itemFromForm(ctx)); err != nil {
		return failed(ctx, back, err)
	}
	return done(ctx, back, "good", "Item saved. If what this machine should link has changed, the dashboard shows what apply would do.")
}

func doAddItem(ctx rweb.Context, e *core.Env) error {
	it := itemFromForm(ctx)
	if err := core.AddItem(e, it); err != nil {
		return failed(ctx, "/items/new?src="+url.QueryEscape(it.Src), err)
	}
	return done(ctx, "/", "good", "Added "+it.Src+". Apply to link it on this machine.")
}

func doDeleteItem(ctx rweb.Context, e *core.Env) error {
	idx, err := itemIndex(ctx, e)
	if err != nil {
		return err
	}
	src := e.Man.Items[idx].Src
	keep := ctx.Request().FormValue("keep") == "1"
	if err := core.DeleteItem(e, idx, keep); err != nil {
		return failed(ctx, "/items/"+strconv.Itoa(idx), err)
	}
	msg := "Removed " + src + " from the manifest. The file is still in the repo (see Unlinked)."
	if keep {
		msg += " This machine keeps a real copy where the link was."
	}
	return done(ctx, "/", "good", msg)
}

// newItemForm wires up a file that is already in the repo.
func newItemForm(ctx rweb.Context, e *core.Env) error {
	src := ctx.Request().QueryParam("src")
	noAutoReload(ctx)
	return ctx.WriteHTML(layout(ctx, e, "/items", "New item", func(b *element.Builder) {
		pageHead(b, "Link a repo file", "For a file that is already in the repo. To bring in a file from this machine, use Adopt.")
		b.DivClass("grid g-main").R(
			panel(b, "New item", "", func() {
				b.Form("method", "post", "action", "/items").R(
					b.Wrap(func() { itemFields(b, e, manifest.Item{Src: src}, true) }),
					b.DivClass("actions").R(b.ButtonClass("btn primary", "type", "submit").T("Add item")),
				)
			}),
			panel(b, "How selection works", "", func() {
				b.P().T("Tags: a machine needs all of them. Only: restricts to the named machines and beats a tagged or untagged item ",
					"on the same destination. Except: never on the named machines.")
				b.P().T("Two items may share a destination when tags or only choose between them — that is how the git identity differs ",
					"per machine. A tie is refused, never settled by file order.")
			}),
		)
	}))
}

// itemFields renders the inputs shared by the new-item and edit-item forms.
func itemFields(b *element.Builder, e *core.Env, it manifest.Item, srcEditable bool) {
	field := func(label, name, value, placeholder, help string, readonly bool) {
		attrs := []string{"type", "text", "id", name, "name", name, "value", value,
			"placeholder", placeholder, "autocomplete", "off", "spellcheck", "false"}
		if readonly {
			attrs = append(attrs, "readonly", "readonly")
		}
		b.DivClass("field").R(
			b.Label("for", name).T(label),
			b.Input(attrs...).R(),
			b.Wrap(func() {
				if help != "" {
					b.DivClass("help").TE(help)
				}
			}),
		)
	}
	field("Repo path", "src", it.Src, "shell/aliases", "A file or directory in the repo.", !srcEditable)
	field("Destination", "dst", it.Dst, "~/.config/tool/config", "Where it is linked on a machine. ~ is the home directory.", false)
	field("Tags", "tags", strings.Join(it.Tags, ", "), "", "A machine needs ALL of these to receive the item. Empty = every machine. Known: "+knownTags(e), false)
	field("Only", "only", strings.Join(it.Only, ", "), "", "Restrict to these machines. Beats a tagged or untagged item on the same destination.", false)
	field("Except", "except", strings.Join(it.Except, ", "), "", "Never on these machines.", false)
}

func knownTags(e *core.Env) string {
	seen := map[string]bool{}
	for _, m := range e.Man.Machines {
		for _, t := range m.Tags {
			seen[t] = true
		}
	}
	tags := make([]string, 0, len(seen))
	for t := range seen {
		tags = append(tags, t)
	}
	sort.Strings(tags)
	if len(tags) == 0 {
		return "none yet"
	}
	return strings.Join(tags, ", ")
}

// ── machines ─────────────────────────────────────────────────────────────

// doMachine handles every machine form. The machine is named in a form
// field rather than the URL because names are free text — dots, spaces —
// and would need escaping rules in a path that a hidden input does not.
func doMachine(ctx rweb.Context, e *core.Env) error {
	req := ctx.Request()
	name := req.FormValue("name")
	var err error
	var msg string
	switch req.FormValue("action") {
	case "add":
		err, msg = core.AddMachine(e, name, core.SplitList(req.FormValue("tags"))), "Added machine "+name+"."
	case "tags":
		err, msg = core.SetMachineTags(e, name, core.SplitList(req.FormValue("tags"))), "Tags of "+name+" saved."
	case "rename":
		to := req.FormValue("to")
		err, msg = core.RenameMachine(e, name, to), "Renamed "+name+" to "+to+"."
	case "delete":
		err, msg = core.DeleteMachine(e, name), "Removed machine "+name+" from the manifest."
	case "identity":
		// This machine's own name: a local setting, not a manifest edit.
		err = core.SetMachineName(e, name)
		msg = "This machine now goes by " + e.Machine + "."
	case "register":
		// `cfgsync machine --tags`: add this machine's entry, or retag it.
		// Like "claim" below it writes this machine's name into the shared
		// manifest, so the name must be known rather than guessed.
		if err = e.RequireIdentity(); err != nil {
			break
		}
		tags := core.SplitList(req.FormValue("tags"))
		if _, exists := e.Man.Machines[e.Machine]; exists {
			err = core.SetMachineTags(e, e.Machine, tags)
		} else {
			err = core.AddMachine(e, e.Machine, tags)
		}
		msg = "Registered " + e.Machine + ". The dashboard shows what apply would now link."
	case "claim":
		// `cfgsync machine --claim <entry>`: rename a placeholder entry to
		// this machine's name, keeping its tags and every only/except that
		// names it — rather than adding a second, detached entry.
		if err = e.RequireIdentity(); err != nil {
			break
		}
		if name == e.Machine {
			err = serr.New("this machine already goes by that name; nothing to claim", "entry", name)
			break
		}
		me := e.Machine
		err, msg = core.RenameMachine(e, name, me), "Claimed "+name+": it is now "+me+", tags and only/except references kept."
	default:
		err = serr.New("unknown machine action", "action", req.FormValue("action"))
	}
	if err != nil {
		return failed(ctx, "/machines", err)
	}
	return done(ctx, "/machines", "good", msg)
}

func machinesPage(ctx rweb.Context, e *core.Env) error {
	names := make([]string, 0, len(e.Man.Machines))
	for n := range e.Man.Machines {
		names = append(names, n)
	}
	sort.Strings(names)
	_, known := e.Man.Machines[e.Machine]

	// How many items each machine receives, so a tag edit's effect is visible.
	counts := map[string]int{}
	for _, n := range names {
		if ds, err := e.Man.Select(n); err == nil {
			for _, d := range ds {
				if d.Applies {
					counts[n]++
				}
			}
		}
	}

	// Each machine's heartbeat, as last pulled. Machines that report in
	// without a manifest entry are listed on their own below: that is how
	// a new machine's real hostname shows up here, ready to be claimed.
	fleet := map[string]core.FleetMachine{}
	var unlisted []core.FleetMachine
	for _, f := range core.Fleet(e) {
		fleet[f.Name] = f
		if !f.InManifest && (f.Beat != nil || f.Err != "") {
			unlisted = append(unlisted, f)
		}
	}

	hidden := func(b *element.Builder, action, name string) {
		b.Input("type", "hidden", "name", "action", "value", action).R()
		b.Input("type", "hidden", "name", "name", "value", name).R()
	}
	noAutoReload(ctx)

	return ctx.WriteHTML(layout(ctx, e, "/machines", "Machines", func(b *element.Builder) {
		pageHead(b, "Machines", "Each [machines.<name>] entry and its tags. Items opt in to tags; a machine receives an item when it has all of them.")

		b.DivClass("grid g-2").R(
			panel(b, "This machine", e.Machine, func() {
				b.Dl("class", "kv").R(
					b.Dt().T("Goes by"), b.Dd("class", "mono").TE(e.Machine),
					b.Dt().T("Name from"), b.Dd().TE(e.MachineSource),
					b.Dt().T("In manifest"), b.Dd().R(b.Wrap(func() {
						if known {
							b.SpanClass("chip ok").T("yes")
							b.T(" ")
							tagList(b, "tag", e.Man.Machines[e.Machine].Tags)
						} else {
							b.SpanClass("chip todo").T("no — only untagged items apply")
						}
					})),
				)
				if !known {
					b.H2("style", "margin:16px 0 6px").T("Register it")
					b.Form("method", "post", "action", "/machines", "class", "inline").R(
						b.Input("type", "hidden", "name", "action", "value", "register").R(),
						b.Input("type", "text", "name", "tags", "placeholder", "tags, e.g. personal, mac, claude", "autocomplete", "off").R(),
						b.ButtonClass("btn primary", "type", "submit").T("Register "+e.Machine),
					)
					b.DivClass("help").TE("Known tags: " + knownTags(e) + ". Try them first on the Matrix page's what-if.")
					if len(names) > 0 {
						b.H2("style", "margin:16px 0 6px").T("…or claim a placeholder entry")
						b.Form("method", "post", "action", "/machines", "class", "inline").R(
							b.Input("type", "hidden", "name", "action", "value", "claim").R(),
							b.SelectClass("input", "name", "name", "style", "max-width:220px").R(b.Wrap(func() {
								for _, n := range names {
									b.Option("value", n).TE(n, " (", strings.Join(e.Man.Machines[n].Tags, ", "), ")")
								}
							})),
							b.ButtonClass("btn", "type", "submit").T("Claim as "+e.Machine),
						)
						b.DivClass("help").T("For an entry written from another machine before this one's name was known (like workmac). " +
							"It is renamed, so its tags and every only/except naming it carry over.")
					}
				}
				b.H2("style", "margin:16px 0 6px").T("Name override")
				b.Form("method", "post", "action", "/machines", "class", "inline").R(
					b.Input("type", "hidden", "name", "action", "value", "identity").R(),
					b.Input("type", "text", "name", "name", "placeholder", "name to go by (empty = use the hostname)", "autocomplete", "off").R(),
					b.ButtonClass("btn", "type", "submit").T("Set name"),
				)
				b.DivClass("help").T("Stored on this machine only. Use it when the hostname is unhelpful or changes.")
			}),
			panel(b, "Items received", "", func() {
				rows := make([]barRow, 0, len(names))
				for _, n := range names {
					rows = append(rows, barRow{label: n, href: "#m-" + n, value: counts[n], total: len(e.Man.Items),
						tone: map[bool]string{true: "accent", false: "info"}[n == e.Machine], highlight: n == e.Machine})
				}
				barList(b, rows)
				b.PClass("help", "style", "margin-top:12px").R(b.A("href", "/matrix").T("Matrix →"), b.T(" item by item, with the reasons."))
			}),
		)

		b.DivClass("grid g-2").R(b.Wrap(func() {
			for _, n := range names {
				panel(b, n, strconv.Itoa(counts[n])+" of "+strconv.Itoa(len(e.Man.Items))+" items", func() {
					b.Div("id", "m-"+n).R()
					if n == e.Machine {
						b.SpanClass("chip ok").T("this machine")
					}
					heartbeatKV(b, fleet[n])
					b.Form("method", "post", "action", "/machines", "class", "inline").R(
						b.Wrap(func() { hidden(b, "tags", n) }),
						b.Input("type", "text", "name", "tags", "value", strings.Join(e.Man.Machines[n].Tags, ", "),
							"placeholder", "tags, comma separated", "autocomplete", "off", "spellcheck", "false").R(),
						b.ButtonClass("btn", "type", "submit").T("Save tags"),
					)
					b.Details("style", "margin-top:12px").R(
						b.Summary().T("Rename or remove"),
						b.Form("method", "post", "action", "/machines", "class", "inline").R(
							b.Wrap(func() { hidden(b, "rename", n) }),
							b.Input("type", "text", "name", "to", "placeholder", "new name", "autocomplete", "off").R(),
							b.ButtonClass("btn", "type", "submit").T("Rename"),
						),
						b.DivClass("help").T("Renaming also updates every only/except that mentions it."),
						b.Form("method", "post", "action", "/machines", "class", "inline").R(
							b.Wrap(func() { hidden(b, "delete", n) }),
							b.ButtonClass("btn danger", "type", "submit").T("Remove from manifest"),
						),
					)
				})
			}
		}))

		if len(unlisted) > 0 {
			panel(b, "Reporting, but not in the manifest", strconv.Itoa(len(unlisted)), func() {
				b.PClass("help").T("These machines have synced and pushed a heartbeat, but have no [machines] entry, so they " +
					"receive only untagged items. On the machine itself, `cfgsync machine --claim <entry>` takes over a " +
					"placeholder such as workmac; `--tags …` registers it afresh.")
				for _, f := range unlisted {
					b.H2("style", "margin:16px 0 6px").TE(f.Name)
					heartbeatKV(b, f)
				}
			})
		}

		panel(b, "Add a machine", "", func() {
			b.Form("method", "post", "action", "/machines", "class", "inline").R(
				b.Input("type", "hidden", "name", "action", "value", "add").R(),
				b.Input("type", "text", "name", "name", "placeholder", "hostname -s on that machine", "autocomplete", "off").R(),
				b.Input("type", "text", "name", "tags", "placeholder", "tags, comma separated", "autocomplete", "off").R(),
				b.ButtonClass("btn primary", "type", "submit").T("Add"),
			)
			b.DivClass("help").TE("Known tags: " + knownTags(e))
		})
	}))
}

// heartbeatKV shows a machine's last heartbeat (see core/heartbeat.go): when
// it last reported, its real hostname, the cfgsync it runs and how its items
// stood. Each problem gets a chip in the same tone the Health page uses.
func heartbeatKV(b *element.Builder, f core.FleetMachine) {
	if f.Err != "" {
		b.Dl("class", "kv", "style", "margin-top:12px").R(
			b.Dt().T("Heartbeat"), b.Dd().R(b.SpanClass("chip bad").TE(f.Err)),
		)
		return
	}
	h := f.Beat
	if h == nil {
		b.Dl("class", "kv", "style", "margin-top:12px").R(
			b.Dt().T("Heartbeat"), b.Dd().R(b.SpanClass("chip off").T("none yet"),
				b.SpanClass("reason").T(" · written by its first sync with a current cfgsync")),
		)
		return
	}
	ok, attention := h.Counts()
	b.Dl("class", "kv", "style", "margin-top:12px").R(
		b.Dt().T("Last heartbeat"), b.Dd().R(b.Wrap(func() {
			b.TE(core.Ago(h.Synced))
			if f.Stale(time.Now()) {
				b.T(" ")
				b.SpanClass("chip todo").T("stale")
			}
		})),
		b.Dt().T("Hostname"), b.Dd("class", "mono").TE(orDash(h.Hostname)),
		b.Dt().T("cfgsync"), b.Dd().R(b.Wrap(func() {
			b.SpanClass("mono").TE(f.BuildNote())
			if f.Behind {
				b.T(" ")
				b.SpanClass("chip todo", "title", "A manifest key newer than this build stops cfgsync there. Update with: "+version.InstallCmd).T("update")
			}
		})),
		b.Dt().T("Items"), b.Dd().R(b.Wrap(func() {
			b.TE(plural(ok, "item"), " ok")
			if attention > 0 {
				b.T(" · ")
				b.SpanClass("chip todo").TE(strconv.Itoa(attention), " need attention")
			}
		})),
	)
}

// ── adopt ────────────────────────────────────────────────────────────────

func adoptPage(ctx rweb.Context, e *core.Env) error {
	cands := core.AdoptCandidates(e)
	return ctx.WriteHTML(layout(ctx, e, "/adopt", "Adopt", func(b *element.Builder) {
		pageHead(b, "Adopt a file from this machine", "Moves the file into the repo, leaves a link where it was, and records it in the manifest. "+
			"You see exactly what happens before anything moves.")

		panel(b, "By path", "", func() {
			b.Form("method", "get", "action", "/adopt/plan", "class", "inline").R(
				b.Input("type", "text", "name", "path", "placeholder", "~/.config/tool/config.toml", "autocomplete", "off", "spellcheck", "false").R(),
				b.ButtonClass("btn primary", "type", "submit").T("Plan"),
			)
			b.DivClass("help").T("Any file or directory under your home directory.")
		})

		panel(b, "Suggestions", strconv.Itoa(len(cands)), func() {
			b.PClass("muted").T("Small text files in ~ and ~/.config that nothing manages yet. Credentials, shell history ",
				"and caches are never suggested — a suggestion would be an endorsement, and this repo gets pushed.")
			if len(cands) == 0 {
				return
			}
			b.DivClass("filters", "data-filter-for", "adopt-table").R(
				b.Input("type", "text", "class", "input", "placeholder", "Filter…  ( / )", "data-filter-input", "1", "autocomplete", "off").R(),
				b.SpanClass("count").R(),
			)
			b.DivClass("tablewrap").R(b.Table("id", "adopt-table").R(
				b.THead().R(b.Tr().R(b.Th().T("Path"), b.ThClass("num").T("Size"), b.Th().R())),
				b.TBody().R(
					element.ForEach(cands, func(c core.Candidate) {
						b.Tr("data-search", strings.ToLower(c.Path)).R(
							b.TdClass("path").TE(c.Path),
							b.TdClass("num muted").TE(humanSize(c.Size)),
							b.Td().R(b.AClass("btn small ghost", "href", "/adopt/plan?path="+url.QueryEscape(c.Path)).T("Plan…")),
						)
					}),
				),
			))
		})
	}))
}

func humanSize(n int64) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1024*1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	}
	return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
}

// adoptPlanPage is the preview. It is a GET — it changes nothing — and the
// form on it carries the same inputs on to the POST, where core re-plans
// from scratch; nothing on this page is trusted as a description of what to
// do, only as the user's choices.
func adoptPlanPage(ctx rweb.Context, e *core.Env) error {
	req := ctx.Request()
	path, as := req.QueryParam("path"), req.QueryParam("as")
	tags, only := req.QueryParam("tags"), req.QueryParam("only")
	plan, planErr := core.PlanAdopt(e, path, as, core.SplitList(tags), core.SplitList(only))

	noAutoReload(ctx)
	return ctx.WriteHTML(layout(ctx, e, "/adopt", "Adopt", func(b *element.Builder) {
		pageHead(b, "Adopt "+path, "Nothing has moved yet. Review the plan, adjust the options, then adopt.")

		if planErr != nil {
			b.DivClass("banner bad").TE(core.Describe(planErr))
		} else {
			b.DivClass("panel panel-body").R(
				b.Dl("class", "kv").R(
					b.Dt().T("1. Move"), b.Dd("class", "mono").TE(plan.Item.Dst+"  →  "+e.Link.ShortDst(e.Link.SrcPath(plan.Item.Src))),
					b.Dt().T("2. Link"), b.Dd("class", "mono").TE(plan.Item.Dst+"  →  the file's new place in the repo"),
					b.Dt().T("3. Record"), b.Dd().R(
						b.T("an item in cfgsync.toml, selected by: "),
						b.Wrap(func() { selectors(b, plan.Item.Tags, plan.Item.Only, nil) }),
					),
				),
			)
		}

		// The same form both refines the plan (GET, re-renders this page)
		// and confirms it (POST), chosen by which button is pressed.
		b.DivClass("panel").R(b.DivClass("panel-head").R(b.H2().T("Options")), b.DivClass("panel-body").R(
			b.Form("method", "get", "action", "/adopt/plan").R(
				b.Input("type", "hidden", "name", "path", "value", path).R(),
				b.DivClass("field").R(b.Label("for", "as").T("Repo path"),
					b.Input("type", "text", "id", "as", "name", "as", "value", as, "placeholder", "derived from its location", "autocomplete", "off", "spellcheck", "false").R(),
					b.DivClass("help").T("Where it lives in the repo. Leave empty for the default shown above.")),
				b.DivClass("field").R(b.Label("for", "tags").T("Tags"),
					b.Input("type", "text", "id", "tags", "name", "tags", "value", tags, "autocomplete", "off", "spellcheck", "false").R(),
					b.DivClass("help").TE("This machine must have them too, or it would lose the file it is adopting. Known: "+knownTags(e))),
				b.DivClass("field").R(b.Label("for", "only").T("Only"),
					b.Input("type", "text", "id", "only", "name", "only", "value", only, "autocomplete", "off", "spellcheck", "false").R()),
				b.DivClass("actions").R(
					b.ButtonClass("btn", "type", "submit").T("Update plan"),
					b.Wrap(func() {
						if planErr == nil {
							b.ButtonClass("btn primary", "type", "submit", "formmethod", "post", "formaction", "/adopt").T("Adopt")
						}
					}),
				),
			),
		))
	}))
}

func doAdopt(ctx rweb.Context, e *core.Env) error {
	req := ctx.Request()
	path := req.FormValue("path")
	back := "/adopt/plan?path=" + url.QueryEscape(path)
	plan, err := core.PlanAdopt(e, path, req.FormValue("as"),
		core.SplitList(req.FormValue("tags")), core.SplitList(req.FormValue("only")))
	if err != nil {
		return failed(ctx, back, err)
	}
	if err := core.Adopt(e, plan); err != nil {
		return failed(ctx, back, err)
	}
	return done(ctx, "/", "good", "Adopted "+plan.Item.Dst+" as "+plan.Item.Src+". Sync to publish it.")
}
