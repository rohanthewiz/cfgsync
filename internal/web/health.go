package web

import (
	"strconv"

	"github.com/rohanthewiz/cfgsync/internal/core"
	"github.com/rohanthewiz/element"
	"github.com/rohanthewiz/rweb"
)

// healthPage shows every check core.Doctor runs, grouped by area, worst
// first within each group. The checks and their wording live in core so a
// future `cfgsync doctor` command would say the same things.
func healthPage(ctx rweb.Context, e *core.Env) error {
	r, err := core.Status(e, false)
	if err != nil {
		return err
	}
	checks := core.Doctor(e, r)
	byLevel := map[core.CheckLevel]int{}
	for _, c := range checks {
		byLevel[c.Level]++
	}
	areas := []struct{ key, title string }{
		{"machine", "This machine"}, {"links", "Links"}, {"git", "Repository"}, {"remote", "Remote"}, {"fleet", "Other machines"}, {"install", "Installation"},
	}

	return ctx.WriteHTML(layout(ctx, e, "/health", "Health", func(b *element.Builder) {
		pageHead(b, "Health", "Checks for the ways a config repo and its machines drift apart, each with its fix. "+
			"Nothing here changes anything.")

		b.DivClass("grid g-main").R(
			panel(b, "Summary", "", func() {
				b.DivClass("health-row").R(
					b.Wrap(func() {
						donut(b, []seg{
							{byLevel[core.CheckOK], "ok", "passing"},
							{byLevel[core.CheckInfo], "info", "for information"},
							{byLevel[core.CheckWarn], "warn", "warnings"},
							{byLevel[core.CheckFail], "bad", "failing"},
						}, strconv.Itoa(byLevel[core.CheckOK])+"/"+strconv.Itoa(len(checks)), "checks passing")
					}),
					b.Div("style", "flex:1;min-width:200px").R(b.Wrap(func() {
						stackBar(b, []seg{
							{byLevel[core.CheckOK], "ok", "passing"},
							{byLevel[core.CheckInfo], "info", "info"},
							{byLevel[core.CheckWarn], "warn", "warning"},
							{byLevel[core.CheckFail], "bad", "failing"},
						})
					})),
				)
			}),
			panel(b, "Most urgent", "", func() {
				shown := 0
				b.UlClass("checks").R(b.Wrap(func() {
					for _, lvl := range []core.CheckLevel{core.CheckFail, core.CheckWarn} {
						for _, c := range checks {
							if c.Level == lvl && shown < 4 {
								shown++
								checkRow(b, c)
							}
						}
					}
				}))
				if shown == 0 {
					b.PClass("muted").T("Nothing failing and nothing to warn about.")
				}
			}),
		)

		b.DivClass("grid g-2").R(b.Wrap(func() {
			for _, a := range areas {
				var in []core.Check
				for _, lvl := range []core.CheckLevel{core.CheckFail, core.CheckWarn, core.CheckInfo, core.CheckOK} {
					for _, c := range checks {
						if c.Area == a.key && c.Level == lvl {
							in = append(in, c)
						}
					}
				}
				if len(in) == 0 {
					continue
				}
				panel(b, a.title, strconv.Itoa(len(in)), func() {
					b.UlClass("checks").R(b.Wrap(func() {
						for _, c := range in {
							checkRow(b, c)
						}
					}))
				})
			}
		}))
	}))
}

// checkRow draws one check: a mark, the question, what was found, the fix.
func checkRow(b *element.Builder, c core.Check) {
	mark := map[core.CheckLevel]string{core.CheckOK: "✓", core.CheckInfo: "i", core.CheckWarn: "!", core.CheckFail: "✕"}[c.Level]
	b.LiClass("check lvl-"+c.Level.String()).R(
		b.SpanClass("check-mark", "title", c.Level.String()).TE(mark),
		b.Div().R(b.SpanClass("check-name").TE(c.Name), b.SpanClass("area-tag").TE(c.Area)),
		b.Wrap(func() {
			if c.Detail != "" {
				b.DivClass("check-detail").TE(c.Detail)
			}
			if c.Fix != "" && c.Level != core.CheckOK {
				b.DivClass("check-fix").TE(c.Fix)
			}
		}),
	)
}
