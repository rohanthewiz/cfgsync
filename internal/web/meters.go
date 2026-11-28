package web

import (
	"fmt"
	"strconv"

	"github.com/rohanthewiz/element"
)

// Meters: the small charts the dashboard is built from. Each is plain SVG or
// HTML drawn on the server — no chart library, no script — so they render
// under the page's strict CSP, print, and need nothing to be "loaded".
//
// Colour is never the only carrier of meaning: every segment has a
// <title> (a native tooltip) and every meter sits beside its numbers in text.
// Tones are CSS classes (ok/warn/bad/info/off/accent) resolved by the theme,
// so the same markup is right in light and dark mode.

// seg is one part of a donut or stacked bar.
type seg struct {
	value int
	tone  string // ok, warn, bad, info, off, accent
	label string
}

// donut draws a ring split into segments, with a headline in the middle.
//
// The geometry uses pathLength="100" on each circle, which lets every
// dash be expressed in percent of the circumference instead of in user
// units of 2πr:
//
//	stroke-dasharray  = "<len> <100-len>"   one visible dash per segment
//	stroke-dashoffset = -<start>            shifted to where the last ended
//
// The SVG is rotated -90° (in CSS) so the first segment starts at 12 o'clock.
// A segment of 0 is skipped rather than drawn as a zero-length dash, which
// some renderers show as a dot because of the round line cap.
func donut(b *element.Builder, segs []seg, center, sub string) {
	total := 0
	for _, s := range segs {
		total += s.value
	}
	b.DivClass("donut").R(
		b.Ele("svg", "viewBox", "0 0 120 120", "class", "donut-svg", "aria-hidden", "true").R(
			b.Ele("circle", "class", "donut-track", "cx", "60", "cy", "60", "r", "50", "pathLength", "100").R(),
			b.Wrap(func() {
				if total == 0 {
					return
				}
				start := 0.0
				for _, s := range segs {
					if s.value == 0 {
						continue
					}
					l := float64(s.value) * 100 / float64(total)
					// A 0.6 gap between segments reads as separation without
					// distorting the proportions noticeably; a lone segment
					// gets none so a full ring closes.
					gap := 0.6
					if l >= 99.9 {
						gap = 0
					}
					b.Ele("circle", "class", "donut-seg tone-"+s.tone, "cx", "60", "cy", "60", "r", "50",
						"pathLength", "100",
						"stroke-dasharray", fmt.Sprintf("%.2f %.2f", max(l-gap, 0.1), 100-l+gap),
						"stroke-dashoffset", fmt.Sprintf("%.2f", -start)).R(
						b.Ele("title").TE(s.label, ": ", strconv.Itoa(s.value)),
					)
					start += l
				}
			}),
		),
		b.DivClass("donut-center").R(
			b.DivClass("donut-value").TE(center),
			b.DivClass("donut-sub").TE(sub),
		),
	)
}

// stackBar is a horizontal bar of proportional segments, with a legend.
func stackBar(b *element.Builder, segs []seg) {
	total := 0
	for _, s := range segs {
		total += s.value
	}
	b.DivClass("stack").R(b.Wrap(func() {
		for _, s := range segs {
			if s.value == 0 || total == 0 {
				continue
			}
			b.DivClass("stack-seg tone-"+s.tone,
				"style", fmt.Sprintf("flex-grow:%d", s.value),
				"title", s.label+": "+strconv.Itoa(s.value)).R()
		}
	}))
	b.UlClass("legend").R(b.Wrap(func() {
		for _, s := range segs {
			b.LiClass("legend-item").R(
				b.SpanClass("swatch tone-"+s.tone).R(),
				b.SpanClass("legend-label").TE(s.label),
				b.SpanClass("legend-value").TE(strconv.Itoa(s.value)),
			)
		}
	}))
}

// column is one day (or bucket) of the activity chart.
type column struct {
	label string // tooltip, e.g. "2026-10-01 · 3 events"
	value int
	mark  bool // highlight (today)
}

// columns draws a compact column chart: one bar per bucket, heights scaled
// to the largest bucket. Empty buckets get a 1-unit stub so the time axis
// stays visible, distinguished from real bars by class.
func columns(b *element.Builder, cols []column) {
	peak := 1
	for _, c := range cols {
		peak = max(peak, c.value)
	}
	const h, w, gap = 48.0, 8.0, 3.0
	width := float64(len(cols))*(w+gap) - gap
	b.Ele("svg", "viewBox", fmt.Sprintf("0 0 %.0f %.0f", width, h), "class", "columns",
		"preserveAspectRatio", "none", "role", "img", "aria-label", "activity per day").R(
		b.Wrap(func() {
			for i, c := range cols {
				bh := h * float64(c.value) / float64(peak)
				cls := "col"
				if c.value == 0 {
					bh, cls = 1.5, "col empty"
				}
				if c.mark {
					cls += " mark"
				}
				b.Ele("rect", "class", cls, "x", fmt.Sprintf("%.1f", float64(i)*(w+gap)),
					"y", fmt.Sprintf("%.1f", h-bh), "width", fmt.Sprintf("%.0f", w), "height", fmt.Sprintf("%.1f", bh),
					"rx", "1.5").R(b.Ele("title").TE(c.label))
			}
		}),
	)
}

// barRow is one row of a horizontal bar list.
type barRow struct {
	label, href, note string
	value, total      int
	tone              string
	highlight         bool
}

// barList draws labelled horizontal bars: "MacBook-Air ████░░ 9/11".
func barList(b *element.Builder, rows []barRow) {
	b.DivClass("barlist").R(b.Wrap(func() {
		for _, r := range rows {
			pct := 0.0
			if r.total > 0 {
				pct = float64(r.value) * 100 / float64(r.total)
			}
			cls := "barrow"
			if r.highlight {
				cls += " hl"
			}
			b.DivClass(cls).R(
				b.DivClass("barrow-label").R(b.Wrap(func() {
					if r.href != "" {
						b.A("href", r.href).TE(r.label)
					} else {
						b.TE(r.label)
					}
					if r.note != "" {
						b.SpanClass("barrow-note").TE(r.note)
					}
				})),
				b.DivClass("barrow-track").R(
					b.DivClass("barrow-fill tone-"+r.tone, "style", fmt.Sprintf("width:%.1f%%", pct)).R(),
				),
				b.DivClass("barrow-value").TE(strconv.Itoa(r.value), "/", strconv.Itoa(r.total)),
			)
		}
	}))
}

// gauge is a thin linear meter with a tone, for a single quantity against a
// scale (freshness, share of items).
func gauge(b *element.Builder, pct float64, tone, title string) {
	pct = min(max(pct, 0), 100)
	b.DivClass("gauge", "title", title).R(
		b.DivClass("gauge-fill tone-"+tone, "style", fmt.Sprintf("width:%.1f%%", pct)).R(),
	)
}

// kpi is a headline number with a label and a sub-line.
func kpi(b *element.Builder, label, value, tone, sub string) {
	b.DivClass("kpi").R(
		b.DivClass("kpi-label").TE(label),
		b.DivClass("kpi-value tone-text-"+tone).TE(value),
		b.Wrap(func() {
			if sub != "" {
				b.DivClass("kpi-sub").TE(sub)
			}
		}),
	)
}
