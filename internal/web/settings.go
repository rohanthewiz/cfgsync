package web

import (
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/rohanthewiz/cfgsync/internal/core"
	"github.com/rohanthewiz/cfgsync/internal/manifest"
	"github.com/rohanthewiz/cfgsync/internal/monaco"
	"github.com/rohanthewiz/cfgsync/internal/state"
	"github.com/rohanthewiz/element"
	"github.com/rohanthewiz/rweb"
	"github.com/rohanthewiz/serr"
)

// ── assets ───────────────────────────────────────────────────────────────

// The stylesheet sources and the page script ship inside the binary, so
// `go install` is the whole deployment and the server needs no files beside
// it. Stylus sources are compiled by go-styl on first request (see routes).
//
//go:embed styles/*.styl
var stylesEmbed embed.FS

//go:embed assets/ui.js
var uiJS []byte

func stylesFS() fs.FS {
	sub, err := fs.Sub(stylesEmbed, "styles")
	if err != nil {
		panic(err) // the embed directive guarantees the directory exists
	}
	return sub
}

// themeTokens are the Stylus variables compiled to CSS custom properties
// (go-styl's CustomProperties). A rule written `color ink` becomes
// `color: var(--ink)`, so the dark palette — declared in app.styl as plain
// custom-property overrides — re-themes every rule without a second build.
var themeTokens = []string{
	"bg", "bg2", "panel", "panel2", "ink", "ink2", "muted", "line", "line2",
	"accent", "accent-ink", "ok", "warn", "bad", "info", "off",
	"ok-soft", "warn-soft", "bad-soft", "info-soft", "off-soft", "accent-soft",
	"shadow", "term-bg", "term-ink", "add-bg", "del-bg",
}

// ── preferences ──────────────────────────────────────────────────────────

// uiSettings are the web app's preferences. They are per machine — stored
// in the state database, not the repo — because they are about this screen,
// not about the configuration being synced.
type uiSettings struct {
	Theme       string // auto, light, dark
	AutoRefresh bool   // reload an idle page when something changes on disk
	AutoFetch   int    // minutes between background fetches; 0 = off
	Compact     bool   // denser tables and panels
	ShowSkipped bool   // list items that do not apply here
	SyncMessage string // commit message template; "" = core's default
}

const (
	keyTheme       = "ui.theme"
	keyAutoRefresh = "ui.autorefresh"
	keyAutoFetch   = "ui.autofetch"
	keyCompact     = "ui.compact"
	keyShowSkipped = "ui.show_skipped"
	keySyncMessage = "ui.sync_message"
)

func defaultSettings() uiSettings {
	return uiSettings{Theme: "auto", AutoRefresh: true, ShowSkipped: true}
}

// loadSettings reads the preferences, falling back to the defaults for
// anything unset — or for everything, when state is unavailable.
func loadSettings(e *core.Env) uiSettings {
	s := defaultSettings()
	if e.St == nil {
		return s
	}
	get := func(k string) string { v, _ := e.St.Get(k); return v }
	if v := get(keyTheme); v == "light" || v == "dark" || v == "auto" {
		s.Theme = v
	}
	if v := get(keyAutoRefresh); v != "" {
		s.AutoRefresh = v == "1"
	}
	if v := get(keyShowSkipped); v != "" {
		s.ShowSkipped = v == "1"
	}
	s.Compact = get(keyCompact) == "1"
	s.AutoFetch = e.St.GetInt(keyAutoFetch, 0)
	s.SyncMessage = get(keySyncMessage)
	return s
}

func (srv *server) settings() uiSettings {
	srv.uiMu.RLock()
	defer srv.uiMu.RUnlock()
	return srv.ui
}

// settingsFor is the preferences in effect for a request: the server's, or
// the defaults outside one (tests, the signed-out page).
func settingsFor(ctx rweb.Context) uiSettings {
	if srv := serverOf(ctx); srv != nil {
		return srv.settings()
	}
	return defaultSettings()
}

// syncMessage expands the commit-message template: {machine} and {date}.
func (s uiSettings) syncMessage(machine string) string {
	if strings.TrimSpace(s.SyncMessage) == "" {
		return ""
	}
	r := strings.NewReplacer("{machine}", machine, "{date}", time.Now().Format("2006-01-02"))
	return r.Replace(s.SyncMessage)
}

func (srv *server) doSettings(ctx rweb.Context, e *core.Env) error {
	if e.St == nil {
		return failed(ctx, "/settings", serr.New("local state is unavailable, so preferences cannot be saved"))
	}
	req := ctx.Request()
	s := srv.settings()

	// One form posts every field; a field-specific quick toggle (the theme
	// button in the top bar) posts only "theme", so each field is applied
	// only when present.
	if v := req.FormValue("theme"); v == "auto" || v == "light" || v == "dark" {
		s.Theme = v
	}
	if req.FormValue("form") == "full" {
		s.AutoRefresh = req.FormValue("autorefresh") == "1"
		s.Compact = req.FormValue("compact") == "1"
		s.ShowSkipped = req.FormValue("show_skipped") == "1"
		s.SyncMessage = strings.TrimSpace(req.FormValue("sync_message"))
		if n, err := strconv.Atoi(req.FormValue("autofetch")); err == nil && n >= 0 && n <= 24*60 {
			s.AutoFetch = n
		}
	}
	b2s := func(b bool) string {
		if b {
			return "1"
		}
		return "0"
	}
	for k, v := range map[string]string{
		keyTheme: s.Theme, keyAutoRefresh: b2s(s.AutoRefresh), keyCompact: b2s(s.Compact),
		keyShowSkipped: b2s(s.ShowSkipped), keySyncMessage: s.SyncMessage, keyAutoFetch: strconv.Itoa(s.AutoFetch),
	} {
		if err := e.St.Set(k, v); err != nil {
			return failed(ctx, "/settings", err)
		}
	}
	srv.uiMu.Lock()
	srv.ui = s
	srv.uiMu.Unlock()

	back := "/settings"
	if req.FormValue("back") != "" {
		back = safeBack(req.FormValue("back")) // only ever redirect within this site
	}
	return done(ctx, back, "good", "Preferences saved.")
}

// doRotateToken replaces the access token. Every other browser holding the
// old cookie is signed out; this one is handed the new cookie in the same
// response, so the person pressing the button stays signed in.
func (srv *server) doRotateToken(ctx rweb.Context, e *core.Env) error {
	if e.St == nil {
		return failed(ctx, "/settings", serr.New("local state is unavailable; the token lives only for this run"))
	}
	if err := e.St.Delete(state.KeyUIToken); err != nil {
		return failed(ctx, "/settings", err)
	}
	tok, err := loadOrCreateToken(e)
	if err != nil {
		return failed(ctx, "/settings", err)
	}
	srv.tokenMu.Lock()
	srv.token = tok
	srv.tokenMu.Unlock()
	ctx.SetCookieWithOptions(&rweb.Cookie{
		Name: cookieName, Value: tok, Path: "/", MaxAge: 365 * 24 * 3600,
		HttpOnly: true, SameSite: rweb.SameSiteStrictMode,
	})
	e.LogEvent("settings", "access token rotated")
	return done(ctx, "/settings", "good",
		"New access token issued. Other browsers are signed out; restart `cfgsync serve` to print the new sign-in link.")
}

// ── page ─────────────────────────────────────────────────────────────────

func (srv *server) settingsPage(ctx rweb.Context, e *core.Env) error {
	s := srv.settings()
	hasMonaco := monaco.Installed(e.Home)
	return ctx.WriteHTML(layout(ctx, e, "/settings", "Settings", func(b *element.Builder) {
		pageHead(b, "Settings", "Preferences for this screen, and what this server is running on. Stored on this machine only.")

		b.DivClass("grid g-2").R(
			panel(b, "Preferences", "", func() {
				b.Form("method", "post", "action", "/settings", "class", "form").R(
					b.Input("type", "hidden", "name", "form", "value", "full").R(),
					field(b, "Theme", "", func() {
						segmented(b, "theme", s.Theme, []opt{{"auto", "Auto"}, {"light", "Light"}, {"dark", "Dark"}})
					}),
					toggle(b, "autorefresh", s.AutoRefresh, "Live reload",
						"When the repo or a link changes on disk, idle pages reload themselves. Pages with a form you are filling in never do."),
					toggle(b, "show_skipped", s.ShowSkipped, "Show skipped items",
						"List items that do not apply to this machine on the dashboard and Items page."),
					toggle(b, "compact", s.Compact, "Compact density", "Tighter tables and panels, for big manifests."),
					field(b, "Background fetch", "Contacts the remote on a timer so 'behind' is current without pressing anything. Off by default: it uses the network.", func() {
						b.SelectClass("input", "name", "autofetch").R(b.Wrap(func() {
							for _, o := range []opt{{"0", "Off"}, {"5", "Every 5 minutes"}, {"15", "Every 15 minutes"}, {"60", "Every hour"}} {
								attrs := []string{"value", o.value}
								if o.value == strconv.Itoa(s.AutoFetch) {
									attrs = append(attrs, "selected", "selected")
								}
								b.Option(attrs...).TE(o.label)
							}
						}))
					}),
					field(b, "Sync commit message", "Template for the commit sync makes of local edits. {machine} and {date} are filled in. Empty = cfgsync's default.", func() {
						b.Input("type", "text", "class", "input", "name", "sync_message", "value", s.SyncMessage,
							"placeholder", core.DefaultSyncMessage(e), "autocomplete", "off").R()
					}),
					b.DivClass("actions").R(b.ButtonClass("btn primary", "type", "submit").T("Save preferences")),
				)
			}),
			panel(b, "This server", "", func() {
				bi, _ := debug.ReadBuildInfo()
				ver := "(unknown)"
				if bi != nil {
					ver = bi.Main.Version
					for _, st := range bi.Settings {
						if st.Key == "vcs.revision" && len(st.Value) >= 7 {
							ver += " · " + st.Value[:7]
						}
					}
				}
				exe, _ := os.Executable()
				b.Dl("class", "kv").R(
					b.Dt().T("Address"), b.Dd("class", "mono").TE("http://127.0.0.1:"+strconv.Itoa(srv.opts.Port)),
					b.Dt().T("Running since"), b.Dd().TE(srv.started.Format("2006-01-02 15:04"), " (", core.Ago(srv.started), ")"),
					b.Dt().T("Build"), b.Dd("class", "mono").TE(ver, " · ", runtime.Version(), " · ", runtime.GOOS, "/", runtime.GOARCH),
					b.Dt().T("Binary"), b.Dd("class", "mono").TE(e.Link.ShortDst(exe)),
					b.Dt().T("Repo"), b.Dd("class", "mono").TE(e.Link.ShortDst(e.Repo)),
					b.Dt().T("State"), b.Dd("class", "mono").TE(e.Link.ShortDst(state.DefaultPath(e.Home)), stateAvail(e)),
					b.Dt().T("Live tabs"), b.Dd().TE(strconv.Itoa(srv.hub.ClientCount()), " connected"),
					b.Dt().T("Editor"), b.Dd().R(b.Wrap(func() {
						if hasMonaco {
							b.SpanClass("chip ok").T("Monaco " + monaco.Version)
							return
						}
						b.SpanClass("chip off").T("plain textarea")
						b.Form("method", "post", "action", "/monaco/install", "class", "inline-form").R(
							b.Input("type", "hidden", "name", "path", "value", manifest.FileName).R(),
							b.ButtonClass("btn small", "type", "submit").T("Install Monaco "+monaco.Version),
						)
					})),
					b.Dt().T("Backups"), b.Dd().R(b.Wrap(func() {
						n, size := countFiles(state.BackupsDir(e.Home))
						b.TE(fmt.Sprintf("%d editor backup(s), %s", n, humanSize(size)))
						b.DivClass("help").T("Previous versions kept by the file editor, under ~/.config/cfgsync/backups.")
					})),
				)
			}),
		)

		b.DivClass("grid g-2").R(
			panel(b, "Access", "", func() {
				b.P().T("This app can rewrite files under your home directory, so it answers only to a browser holding its token cookie. ",
					"Rotating the token signs out every other browser; this one is handed the new cookie.")
				b.Form("method", "post", "action", "/settings/token").R(
					b.ButtonClass("btn danger", "type", "submit").T("Rotate access token"),
				)
			}),
			panel(b, "Keyboard", "", func() {
				b.Dl("class", "kv").R(
					b.Dt().R(b.Ele("kbd").T("⌘K"), b.T(" / "), b.Ele("kbd").T("Ctrl K")), b.Dd().T("Command palette — jump to any page, item or machine"),
					b.Dt().R(b.Ele("kbd").T("/")), b.Dd().T("Focus the filter on list pages"),
					b.Dt().R(b.Ele("kbd").T("g"), b.T(" then "), b.Ele("kbd").T("d s i g m")), b.Dd().T("Dashboard, Sync, Items, Git, Machines"),
					b.Dt().R(b.Ele("kbd").T("⌘S")), b.Dd().T("In the editor: review changes"),
				)
			}),
		)

		panel(b, "Server log", "live", func() {
			b.PreClass("term", "id", "server-log", "data-live-log", "1").R(b.Wrap(func() {
				for _, ln := range srv.logs.snapshot() {
					b.TE(ln, "\n")
				}
			}))
		})
	}))
}

func stateAvail(e *core.Env) string {
	if e.St == nil {
		return " (unavailable)"
	}
	return ""
}

// countFiles sums the regular files under dir.
func countFiles(dir string) (n int, size int64) {
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if fi, err := d.Info(); err == nil {
			n++
			size += fi.Size()
		}
		return nil
	})
	return n, size
}
