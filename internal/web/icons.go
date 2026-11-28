package web

import "github.com/rohanthewiz/element"

// icons are 24×24 stroke glyphs, drawn inline as SVG so they inherit the
// text colour (stroke="currentColor") and need no font, sprite or request.
// Each is a list of path data strings; all share the same stroke settings.
// They are drawn for this app (simple geometric forms), not copied from an
// icon set.
var icons = map[string][]string{
	"dashboard": {"M4 4h7v7H4z", "M13 4h7v4h-7z", "M13 10h7v10h-7z", "M4 13h7v7H4z"},
	"health":    {"M3 12h4l2-6 4 12 2-6h6"},
	"items":     {"M8 6h12", "M8 12h12", "M8 18h12", "M4 6h.01", "M4 12h.01", "M4 18h.01"},
	"matrix":    {"M4 4h16v16H4z", "M4 10h16", "M4 15h16", "M10 4v16", "M15 4v16"},
	"machines":  {"M3 5h18v11H3z", "M8 20h8", "M12 16v4"},
	"manifest":  {"M6 3h9l4 4v14H6z", "M14 3v5h5", "M9 13h7", "M9 17h5"},
	"git":       {"M6 3v12", "M18 9a3 3 0 1 0 0-.01", "M6 21a3 3 0 1 0 0-.01", "M18 12c0 5-6 4-12 6"},
	"sync":      {"M20 7a8 8 0 0 0-14.5-2", "M4 4v4h4", "M4 17a8 8 0 0 0 14.5 2", "M20 20v-4h-4"},
	"unlinked":  {"M9 15l-2 2a3 3 0 0 1-4-4l2-2", "M15 9l2-2a3 3 0 0 1 4 4l-2 2", "M8 8l-3-3", "M16 16l3 3"},
	"adopt":     {"M12 3v12", "M7 10l5 5 5-5", "M4 19h16"},
	"log":       {"M12 7v5l3 2", "M12 21a9 9 0 1 0 0-18 9 9 0 0 0 0 18z"},
	"settings":  {"M4 6h10", "M18 6h2", "M16 4v4", "M4 12h4", "M12 12h8", "M10 10v4", "M4 18h12", "M20 18h0", "M18 16v4"},
	"jobs":      {"M4 5h16v14H4z", "M7 9l3 3-3 3", "M12 15h5"},
	"search":    {"M11 18a7 7 0 1 0 0-14 7 7 0 0 0 0 14z", "M20 20l-4-4"},
	"fetch":     {"M12 4v10", "M8 10l4 4 4-4", "M5 20h14"},
	"apply":     {"M5 12l5 5 9-10"},
	"edit":      {"M4 20h4L19 9l-4-4L4 16z", "M13 7l4 4"},
	"sun":       {"M12 16a4 4 0 1 0 0-8 4 4 0 0 0 0 8z", "M12 2v2", "M12 20v2", "M4.9 4.9l1.4 1.4", "M17.7 17.7l1.4 1.4", "M2 12h2", "M20 12h2", "M4.9 19.1l1.4-1.4", "M17.7 6.3l1.4-1.4"},
	"moon":      {"M20 14.5A8 8 0 0 1 9.5 4 8 8 0 1 0 20 14.5z"},
	"auto":      {"M12 21a9 9 0 1 0 0-18z", "M12 3a9 9 0 0 1 0 18"},
	"warn":      {"M12 3l10 18H2z", "M12 10v4", "M12 18h.01"},
	"x":         {"M6 6l12 12", "M18 6L6 18"},
	"plus":      {"M12 5v14", "M5 12h14"},
	"external":  {"M14 4h6v6", "M20 4l-9 9", "M18 14v6H4V6h6"},
	"bolt":      {"M13 2L4 14h7l-1 8 9-12h-7z"},
}

// icon draws a named glyph. Unknown names draw nothing — an icon is never
// the only label for anything, so a missing one costs looks, not meaning.
func icon(b *element.Builder, name string) {
	paths, ok := icons[name]
	if !ok {
		return
	}
	b.Ele("svg", "class", "icon", "viewBox", "0 0 24 24", "fill", "none", "stroke", "currentColor",
		"stroke-width", "1.8", "stroke-linecap", "round", "stroke-linejoin", "round", "aria-hidden", "true").R(
		b.Wrap(func() {
			for _, d := range paths {
				b.Ele("path", "d", d).R()
			}
		}),
	)
}
