package web

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/rohanthewiz/cfgsync/internal/core"
	"github.com/rohanthewiz/element"
)

// insideDir is the only place a request names a filesystem path, so it is
// the one function here where a bug is a security hole rather than a glitch.
func TestInsideDirStopsTraversal(t *testing.T) {
	base := filepath.Join("claude", "commands")
	ok := map[string]string{
		"commit.md":        filepath.Join(base, "commit.md"),
		"sub/x.md":         filepath.Join(base, "sub", "x.md"),
		"sub/../commit.md": filepath.Join(base, "commit.md"), // leaves and re-enters: still inside
		"./commit.md":      filepath.Join(base, "commit.md"),
	}
	for in, want := range ok {
		got, err := insideDir(base, in)
		if err != nil || got != want {
			t.Errorf("insideDir(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{
		"..", "../skills/x", "../../.gitignore", "sub/../../x", "/etc/passwd",
		"../commands-evil/x", // shares a name prefix with the base; must not pass on a string match
	} {
		if got, err := insideDir(base, in); err == nil {
			t.Errorf("insideDir(%q) allowed %q", in, got)
		}
	}
}

// Every dynamic string must reach the page through TE, not T (see layout.go).
// A file whose contents are HTML must come out inert.
func TestFileContentsAreEscaped(t *testing.T) {
	b := element.B()
	renderDiff(b, "+<script>alert(1)</script>\n-<b>x</b>\n <i>ctx</i>")
	out := b.String()
	for _, bad := range []string{"<script>", "<b>x", "<i>ctx"} {
		if strings.Contains(out, bad) {
			t.Errorf("unescaped %q in output: %s", bad, out)
		}
	}
	if !strings.Contains(out, "&lt;script&gt;") {
		t.Errorf("expected escaped script tag, got: %s", out)
	}
}

func TestLayoutEscapesTitleAndMachine(t *testing.T) {
	e := &core.Env{Machine: `<img src=x onerror=1>`, MachineSource: `"><script>`}
	out := layout(nil, e, "/", `</title><script>`, func(*element.Builder) {})
	for _, bad := range []string{"<img src=x", "</title><script>", `"><script>`} {
		if strings.Contains(out, bad) {
			t.Errorf("unescaped %q reached the page", bad)
		}
	}
}

// The sign-in redirect must drop the secret and nothing else.
func TestWithoutToken(t *testing.T) {
	cases := map[[2]string]string{
		{"/", "token=abc"}:                          "/",
		{"/matrix", "token=abc"}:                    "/matrix",
		{"/edit", "path=shell%2Faliases&token=abc"}: "/edit?path=shell%2Faliases",
		{"/edit", "token=abc&path=cfgsync.toml"}:    "/edit?path=cfgsync.toml",
		{"/", ""}:                                   "/",
	}
	for in, want := range cases {
		if got := withoutToken(in[0], in[1]); got != want {
			t.Errorf("withoutToken(%q, %q) = %q, want %q", in[0], in[1], got, want)
		}
		if strings.Contains(withoutToken(in[0], in[1]), "abc") {
			t.Errorf("token survived in %q", withoutToken(in[0], in[1]))
		}
	}
}
