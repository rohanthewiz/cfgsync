package web

import (
	"net/url"
	"os"
	"strconv"

	"github.com/rohanthewiz/cfgsync/internal/core"
	"github.com/rohanthewiz/cfgsync/internal/gitx"
	"github.com/rohanthewiz/cfgsync/internal/manifest"
	"github.com/rohanthewiz/cfgsync/internal/monaco"
	"github.com/rohanthewiz/element"
	"github.com/rohanthewiz/rweb"
)

// Editing a file's contents is a three-page flow, because the file is live
// (see core/files.go) and a save should never be a surprise:
//
//	GET  /edit?path=…     the editor
//	         │ "Review changes"
//	         ▼
//	POST /edit/review     validate, then show the diff — nothing written yet
//	         │ "Save"            │ invalid → back to the editor, text intact
//	         ▼
//	POST /edit/save       core.SaveFile: re-validates, backs up, writes
//
// The new text rides along in a hidden textarea from page to page. The hash
// of the content as first loaded rides with it; core.SaveFile refuses the
// write if the file has changed underneath in the meantime.
//
// Monaco is progressive enhancement. The editor *is* the <textarea>: app.js
// swaps a Monaco instance in over it when Monaco is installed and copies the
// text back on submit. Without Monaco — not installed, or script blocked —
// the same form works as plain HTML.

// monacoLanguage maps core's syntax kinds onto Monaco language ids. Monaco
// has no TOML or git-config mode; "ini" is the closest highlighter for both.
var monacoLanguage = map[string]string{
	"zsh": "shell", "bash": "shell", "sh": "shell",
	"json": "json", "toml": "ini", "ini": "ini",
	"markdown": "markdown", "yaml": "yaml", "go": "go",
}

// editState is what the editor page needs to draw itself, whether fresh
// from disk or bounced back from a failed review with the user's text.
type editState struct {
	path    string
	content string // what to show in the editor
	base    string // hash of the on-disk content the edit started from
	problem error  // shown above the editor
}

func editPage(ctx rweb.Context, e *core.Env) error {
	f, err := core.LoadFile(e, ctx.Request().QueryParam("path"))
	if err != nil {
		return httpError{400, err}
	}
	return renderEditor(ctx, e, editState{path: f.Path, content: f.Content, base: f.Hash})
}

func renderEditor(ctx rweb.Context, e *core.Env, st editState) error {
	home, _ := os.UserHomeDir()
	hasMonaco := monaco.Installed(home)
	lang := monacoLanguage[core.SyntaxKind(e, st.path, st.content)]
	if lang == "" {
		lang = "plaintext"
	}
	active := ""
	if st.path == manifest.FileName {
		active = "/edit?path=" + manifest.FileName
	}

	// Live reload would throw away whatever is in the editor.
	noAutoReload(ctx)
	return ctx.WriteHTML(layout(ctx, e, active, "Edit "+st.path, func(b *element.Builder) {
		pageHead(b, "Edit "+st.path, "")
		if st.problem != nil {
			b.DivClass("banner bad").TE(core.Describe(st.problem))
		}
		b.PClass("muted").R(b.Wrap(func() {
			if st.path == manifest.FileName {
				b.T("The manifest itself. It is checked the same way as the forms: it must parse, and no two items may tie on a destination.")
			} else {
				b.T("This file is live — it is what the link on this machine points at. Review shows the diff before anything is written, ",
					"and the previous version is kept under ~/.config/cfgsync/backups.")
			}
		}))

		b.Form("method", "post", "action", "/edit/review", "id", "editform").R(
			b.Input("type", "hidden", "name", "path", "value", st.path).R(),
			b.Input("type", "hidden", "name", "base", "value", st.base).R(),
			// Monaco mounts here; hidden until app.js has it running.
			b.Div("id", "monaco", "class", "monaco-host").R(),
			b.TextArea("id", "content", "name", "content", "class", "code", "data-lang", lang,
				"spellcheck", "false", "autocapitalize", "off", "autocomplete", "off", "wrap", "off").TE(st.content),
			b.DivClass("actions").R(
				b.ButtonClass("btn primary", "type", "submit").T("Review changes"),
				b.AClass("btn", "href", backLink(e, st.path)).T("Cancel"),
			),
		)

		if hasMonaco {
			// Loaded from this server only (see the CSP in server.go).
			// loader.js must come first: app.js looks for its `require`.
			b.Script("src", "/monaco/vs/loader.js").R()
			b.Script("src", "/app.js").R()
		} else {
			b.DivClass("panel panel-body", "style", "margin-top:18px").R(
				b.H2("style", "margin-bottom:6px").T("Plain editor"),
				b.P().T("For syntax highlighting, install the Monaco editor. It is downloaded once from the npm registry (about 18 MB), ",
					"checked against a hash built into cfgsync, and then served from this machine — no third-party script ever runs in this page."),
				b.Form("method", "post", "action", "/monaco/install").R(
					b.Input("type", "hidden", "name", "path", "value", st.path).R(),
					b.ButtonClass("btn", "type", "submit").T("Install Monaco "+monaco.Version),
				),
			)
		}
	}))
}

// backLink is where Cancel (and a finished save) goes: the item that owns
// the file, or the dashboard for the manifest.
func backLink(e *core.Env, path string) string {
	for i, it := range e.Man.Items {
		if path == it.Src {
			return "/items/" + strconv.Itoa(i)
		}
		if len(path) > len(it.Src) && path[:len(it.Src)+1] == it.Src+"/" {
			return "/items/" + strconv.Itoa(i) + "?file=" + url.QueryEscape(path[len(it.Src)+1:])
		}
	}
	return "/"
}

// submitted reads the editor form. The text is put back to LF line endings
// where the browser's form encoding turned them into CRLF (core.FromForm).
func submitted(ctx rweb.Context, e *core.Env) (cur *core.FileForEdit, st editState, err error) {
	req := ctx.Request()
	if cur, err = core.LoadFile(e, req.FormValue("path")); err != nil {
		return nil, st, httpError{400, err}
	}
	st = editState{
		path:    cur.Path,
		content: core.FromForm(req.FormValue("content"), cur.Content),
		base:    req.FormValue("base"),
	}
	return cur, st, nil
}

func editReview(ctx rweb.Context, e *core.Env) error {
	cur, st, err := submitted(ctx, e)
	if err != nil {
		return err
	}
	// Check now what SaveFile will check later, so a problem is reported
	// while the user can still fix it in the editor, text intact.
	switch {
	case cur.Hash != st.base:
		st.problem = core.ErrStale
	case st.content == cur.Content:
		return done(ctx, backLink(e, st.path), "warn", "No changes to "+st.path+".")
	default:
		st.problem = core.Validate(e, st.path, st.content)
	}
	if st.problem != nil {
		return renderEditor(ctx, e, st)
	}

	diff, err := gitx.DiffText(cur.Content, st.content, st.path)
	if err != nil {
		return err
	}
	noAutoReload(ctx)
	return ctx.WriteHTML(layout(ctx, e, "", "Review "+st.path, func(b *element.Builder) {
		pageHead(b, "Review changes to "+st.path, "")
		b.DivClass("banner good").T("Checked: the new content is well-formed. Nothing has been written yet.")
		renderDiff(b, diff)

		// Two forms over the same hidden fields: one saves, one returns to
		// the editor with the text as it now stands.
		carry := func() {
			b.Input("type", "hidden", "name", "path", "value", st.path).R()
			b.Input("type", "hidden", "name", "base", "value", st.base).R()
			b.TextArea("name", "content", "hidden", "hidden").TE(st.content)
		}
		b.DivClass("actions").R(
			b.Form("method", "post", "action", "/edit/save").R(b.Wrap(carry),
				b.ButtonClass("btn primary", "type", "submit").T("Save")),
			b.Form("method", "post", "action", "/edit/back").R(b.Wrap(carry),
				b.ButtonClass("btn", "type", "submit").T("Keep editing")),
		)
	}))
}

// editBack returns to the editor with the text from the review page.
func editBack(ctx rweb.Context, e *core.Env) error {
	_, st, err := submitted(ctx, e)
	if err != nil {
		return err
	}
	return renderEditor(ctx, e, st)
}

func editSave(ctx rweb.Context, e *core.Env) error {
	_, st, err := submitted(ctx, e)
	if err != nil {
		return err
	}
	if err := core.SaveFile(e, st.path, st.content, st.base); err != nil {
		// Validation and staleness were checked at review, so reaching here
		// means something changed in between. Back to the editor with the
		// text, rather than an error page that would lose it.
		st.problem = err
		return renderEditor(ctx, e, st)
	}
	return done(ctx, backLink(e, st.path), "good", "Saved "+st.path+". It is live now; sync to publish it.")
}

// doInstallMonaco runs the download. It blocks this request (and, through
// the server's mutex, the UI) for the few seconds it takes, which for a
// one-time, user-initiated step is simpler and more honest than a progress
// channel: the page returns when it is done.
func doInstallMonaco(ctx rweb.Context, e *core.Env) error {
	back := "/edit?path=" + url.QueryEscape(ctx.Request().FormValue("path"))
	if err := monaco.Install(e.Home); err != nil {
		return failed(ctx, back, err)
	}
	e.LogEvent("install", "monaco "+monaco.Version)
	return done(ctx, back, "good", "Monaco "+monaco.Version+" installed and verified.")
}

// appJS upgrades the editor textarea to Monaco. Served as a file, not
// inlined, so the Content-Security-Policy can forbid inline script entirely.
const appJS = `(function () {
  var ta = document.getElementById('content');
  var host = document.getElementById('monaco');
  if (!ta || !host || typeof require !== 'function') return;

  require.config({ paths: { vs: '/monaco/vs' } });
  require(['vs/editor/editor.main'], function () {
    // Follow the app's theme: a pinned data-theme on <html> wins, and
    // "auto" (no attribute) follows the OS, live.
    var dark = window.matchMedia('(prefers-color-scheme: dark)');
    var pinned = document.documentElement.getAttribute('data-theme');
    var isDark = function () { return pinned ? pinned === 'dark' : dark.matches; };
    var editor = monaco.editor.create(host, {
      value: ta.value,
      language: ta.dataset.lang || 'plaintext',
      theme: isDark() ? 'vs-dark' : 'vs',
      automaticLayout: true,
      minimap: { enabled: false },
      fontSize: 13,
      scrollBeyondLastLine: false,
      renderWhitespace: 'boundary',
      // Config files mix tabs and spaces by convention (gitconfig uses tabs);
      // follow each file rather than imposing one.
      detectIndentation: true
    });
    dark.addEventListener('change', function () {
      monaco.editor.setTheme(isDark() ? 'vs-dark' : 'vs');
    });

    // Only now hide the textarea: if anything above threw, it is still there.
    host.style.display = 'block';
    ta.style.display = 'none';

    ta.form.addEventListener('submit', function () { ta.value = editor.getValue(); });
    editor.addCommand(monaco.KeyMod.CtrlCmd | monaco.KeyCode.KeyS, function () {
      ta.form.requestSubmit();
    });
    editor.focus();
  });
})();
`
