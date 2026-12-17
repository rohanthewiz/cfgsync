// Package web is `cfgsync serve`: the same operations as the CLI, rendered as
// HTML. It holds no logic of its own about manifests or links — handlers
// call internal/core and draw what comes back (see core's package doc).
//
// # Threat model
//
// This server can rewrite files under $HOME and, in later phases, push to a
// git remote. It is reachable by anything that can open a TCP connection to
// its port, which on a desktop includes every web page in every browser tab
// (a page may make requests to http://127.0.0.1 freely; it just cannot read
// the replies). Three layers keep those out, all in guard():
//
//	request
//	   │
//	   ├─ Host header is 127.0.0.1:<port> or localhost:<port>?   no → 403
//	   │     defeats DNS rebinding, where evil.example is re-pointed at
//	   │     127.0.0.1 so the browser treats our pages as same-origin with it
//	   │
//	   ├─ ?token=<secret> in the URL?   yes → set cookie, redirect to clean URL
//	   │     the one-time handshake from the link `serve` prints
//	   │
//	   ├─ cookie carries the secret?    no → 403
//	   │     SameSite=Strict, so the browser omits it on any request a
//	   │     foreign page initiates — such requests arrive unauthenticated
//	   │
//	   └─ non-GET without an Origin header naming this server?   → 403
//	         browsers attach Origin to every POST, so a missing one means
//	         "not a browser form from our pages"; belt and braces on top
//	         of SameSite for the requests that change things
//
// and the listener binds to 127.0.0.1 only, never 0.0.0.0.
package web

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rohanthewiz/cfgsync/internal/core"
	"github.com/rohanthewiz/cfgsync/internal/monaco"
	"github.com/rohanthewiz/cfgsync/internal/state"
	"github.com/rohanthewiz/go-styl/stylserve"
	"github.com/rohanthewiz/logger"
	"github.com/rohanthewiz/rweb"
	"github.com/rohanthewiz/rweb/middleware/stylus"
	"github.com/rohanthewiz/serr"
)

// DefaultPort is fixed rather than ephemeral so the UI has a stable address
// to bookmark. The digits have no meaning beyond being unclaimed by anything
// common.
const DefaultPort = 7420

const cookieName = "cfgsync_token"

// Options configures the server.
type Options struct {
	Port     int
	RepoFlag string // passed through to core.Open on every request
	Open     bool   // open the browser once listening
}

type server struct {
	opts    Options
	tokenMu sync.RWMutex // token is read by every request and replaced by Settings → Rotate
	token   string
	home    string // resolved once at startup; anchors the Monaco asset route
	repo    string // the repo found at startup; the watcher's fingerprint root
	started time.Time

	// background tracks the top-bar refreshes started after an action (see
	// page). They open the state database, so whoever tears the server down
	// — the tests, removing a temporary $HOME — must wait for them first.
	background sync.WaitGroup

	// mu serialises request handling. Each request opens its own core.Env —
	// so every page reflects the manifest and links as they are right now,
	// including edits made by the CLI or an editor while we run — and the
	// state database underneath is a single-writer file. One person using
	// one local tool has no use for concurrency, and a mutex is much easier
	// to reason about than shared-engine lifetimes across requests.
	//
	// A sync job holds it for its whole run (see jobs.go). The watcher only
	// ever TryLocks it, and the SSE streams never take it, which is what
	// lets a tab watch a sync that is holding it.
	mu sync.Mutex

	web *rweb.Server // for SetupSSE in per-job streams
	hub *rweb.SSEHub // the /events stream every tab listens to (live.go)

	pulseMu sync.RWMutex
	pulse   pulse // the top bar's live numbers (live.go)

	uiMu sync.RWMutex
	ui   uiSettings // the web app's preferences, cached from state (settings.go)

	jobsMu  sync.Mutex
	jobs    map[string]*job // recent jobs by key (jobs.go)
	running *job            // the one in progress, if any

	logs *logRing // the server log's tail, for the Settings page
}

// Run starts the server and blocks until it exits.
func Run(opts Options) error {
	if opts.Port == 0 {
		opts.Port = DefaultPort
	}
	// Buffered (capacity 1) because rweb signals readiness with a
	// non-blocking send: on an unbuffered channel the signal is dropped
	// unless the goroutine below is already parked on <-ready at that exact
	// moment. If it lost that race, the banner (and --open) would silently
	// never happen. The buffer holds the one signal until it is read; rweb
	// also warns at startup when given an unbuffered ReadyChan.
	ready := make(chan struct{}, 1)
	srv, s, err := newServer(opts, ready)
	if err != nil {
		return err
	}
	defer logger.CloseLog()
	go srv.watch()

	addr := "127.0.0.1:" + strconv.Itoa(opts.Port)
	logger.Info("cfgsync serve starting", "addr", addr, "repo", srv.repo)
	link := fmt.Sprintf("http://%s/?token=%s", addr, srv.token)
	go func() {
		select {
		case <-ready:
		case <-time.After(5 * time.Second): // Run() failed; it reports why
			return
		}
		fmt.Printf("cfgsync is serving at http://%s\n\n", addr)
		fmt.Printf("  first visit from a browser, use:  %s\n\n", link)
		fmt.Println("That link signs the browser in (a cookie remembers it); afterwards the")
		fmt.Println("plain address works. Ctrl-C to stop.")
		if opts.Open {
			openBrowser(link)
		}
	}()
	if err := s.Run(); err != nil {
		return serr.Wrap(err, "server stopped", "addr", addr)
	}
	return nil
}

// newServer assembles everything Run serves — state, middleware, routes —
// without listening, so tests can drive the real routes in-process through
// rweb's Server.Request.
func newServer(opts Options, ready chan struct{}) (*server, *rweb.Server, error) {
	srv := &server{
		opts:    opts,
		started: time.Now(),
		jobs:    map[string]*job{},
		logs:    &logRing{max: 400},
		// The heartbeat keeps idle streams from being cut by anything that
		// times out quiet connections; MaxDropped evicts a tab that has
		// stopped reading (asleep, or gone without closing cleanly).
		hub: rweb.NewSSEHub(rweb.SSEHubOptions{ChannelSize: 64, MaxDropped: 20, HeartbeatInterval: 20 * time.Second}),
	}
	srv.initLogging()

	// Opening the env here serves three purposes: fail now, with a clear
	// message, if there is no repo to serve; fetch the persisted token; and
	// load the UI preferences.
	e, err := core.Open(opts.RepoFlag)
	if err != nil {
		return nil, nil, err
	}
	srv.token, err = loadOrCreateToken(e)
	srv.home, srv.repo = e.Home, e.Repo
	srv.ui = loadSettings(e)
	e.Close()
	if err != nil {
		return nil, nil, err
	}
	srv.mu.Lock()
	srv.pulse = srv.computePulse()
	srv.mu.Unlock()

	addr := "127.0.0.1:" + strconv.Itoa(opts.Port)
	s := rweb.NewServer(serverOptions(addr, ready))
	srv.web = s
	// requestLog first, so it wraps guard and the requests guard refuses
	// (wrong Host, no cookie, cross-origin POST) are in the log too — a
	// refusal is exactly what someone debugging "the button does nothing"
	// needs to see.
	s.Use(srv.requestLog)
	s.Use(srv.guard)
	srv.routes(s)
	return srv, s, nil
}

// serverOptions are the rweb options the control panel runs with.
//
// SSECfg.SendConnectedEvent: every event stream starts with one message
// ("event: message", data "Connected"), written as it opens. WebKit
// (Safari) fires an EventSource's open event only when the first body
// bytes arrive, not on the response headers as Chrome does, and the hub
// otherwise sends nothing until an event or its 20 s heartbeat — so in
// Safari the top bar said "connecting…" for up to 20 s after every page
// load, and the tabs sharing the stream "connecting… (shared)". Both stream
// readers in ui.js (/events and a job's stream) parse each message as JSON
// and skip one that is not, so the extra message changes nothing else.
func serverOptions(addr string, ready chan struct{}) rweb.ServerOptions {
	return rweb.ServerOptions{Address: addr, ReadyChan: ready,
		SSECfg: rweb.SSECfg{SendConnectedEvent: true}}
}

// loadOrCreateToken returns the persisted access token, creating one on
// first use. Without state (see state's package doc) the token lives only
// for this run: still safe, just not bookmarkable.
//
// The same goes for a read that fails. "No token stored" and "could not
// read the token" are different answers, and only the first is a reason to
// store a new one: writing after a failed read would replace a token that
// is very likely still there, and sign out every browser holding it.
func loadOrCreateToken(e *core.Env) (string, error) {
	persist := false
	if e.St != nil {
		t, err := e.St.Get(state.KeyUIToken)
		if t != "" {
			return t, nil
		}
		persist = err == nil
	}
	buf := make([]byte, 24) // 192 bits; far beyond guessing over loopback
	if _, err := rand.Read(buf); err != nil {
		return "", serr.Wrap(err, "could not generate access token")
	}
	t := hex.EncodeToString(buf)
	if persist {
		_ = e.St.Set(state.KeyUIToken, t)
	}
	return t, nil
}

func (srv *server) tokenOK(candidate string) bool {
	// Constant-time so response timing says nothing about how much of a
	// guess was right.
	return subtle.ConstantTimeCompare([]byte(candidate), []byte(srv.currentToken())) == 1
}

func (srv *server) currentToken() string {
	srv.tokenMu.RLock()
	defer srv.tokenMu.RUnlock()
	return srv.token
}

// guard is the access middleware; the package doc explains each step.
func (srv *server) guard(ctx rweb.Context) error {
	req := ctx.Request()
	port := strconv.Itoa(srv.opts.Port)

	// Host() needs rweb >= v0.1.29. Before that it ignored the Host header
	// and answered "localhost" for every origin-form request, so this check
	// would have compared a constant and caught nothing. It now returns the
	// header as sent (port included); a request naming no host at all yields
	// "localhost" without a port, which fails the comparison, as it should.
	if h := req.Host(); h != "127.0.0.1:"+port && h != "localhost:"+port {
		return ctx.SetStatus(403).WriteString("cfgsync: unexpected Host header")
	}

	if t := req.QueryParam("token"); t != "" && srv.tokenOK(t) {
		ctx.SetCookieWithOptions(&rweb.Cookie{
			Name:     cookieName,
			Value:    srv.currentToken(),
			Path:     "/",
			MaxAge:   365 * 24 * 3600,
			HttpOnly: true, // page scripts never need it
			SameSite: rweb.SameSiteStrictMode,
		})
		// Redirect so the secret does not linger in the address bar,
		// history, or a Referer header — to the same URL minus the token,
		// keeping any other parameters, so a deep link such as
		// /edit?path=…&token=… still arrives where it was going.
		return ctx.Redirect(303, withoutToken(req.Path(), req.Query()))
	}

	if c, err := ctx.GetCookie(cookieName); err != nil || !srv.tokenOK(c) {
		return ctx.SetStatus(403).WriteHTML(signedOutPage())
	}

	if req.Method() != "GET" && req.Method() != "HEAD" {
		u, err := url.Parse(req.Header("Origin"))
		if err != nil || (u.Host != "127.0.0.1:"+port && u.Host != "localhost:"+port) {
			return ctx.SetStatus(403).WriteString("cfgsync: cross-origin request refused")
		}
	}

	// Defence in depth for the pages themselves. Every dynamic string goes
	// through TE() (see layout.go), but if one ever did not, this policy
	// still stops it running: scripts only from this origin, and no inline
	// script at all. The allowances are Monaco's: it styles itself with
	// inline style attributes, starts its language workers from blob: URLs,
	// and embeds its icon font as data:.
	ctx.Response().SetHeader("Content-Security-Policy",
		"default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; "+
			"worker-src 'self' blob:; font-src 'self' data:; img-src 'self' data:; "+
			"frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
	ctx.Response().SetHeader("X-Content-Type-Options", "nosniff")
	// same-origin, not no-referrer. Both keep every URL of this app out of
	// requests to other sites, which is the point. But under no-referrer the
	// Fetch spec has the browser send "Origin: null" on a plain form POST,
	// and the Origin check above then refuses every form in the app — a
	// policy meant to protect the pages would break them.
	ctx.Response().SetHeader("Referrer-Policy", "same-origin")
	return ctx.Next()
}

// sameOriginSSE wraps a handler that opens an SSE stream and narrows the
// CORS header rweb's SetSSEHeaders adds, `Access-Control-Allow-Origin: *`,
// to this server's own origin.
//
// The wildcard is not exploitable here: the streams sit behind guard(), and
// a browser never sends the SameSite=Strict cookie on a request a foreign
// page starts — and never sends credentials at all to a wildcard-CORS read.
// But it is an opt-out where this app wants an opt-in: if the cookie rule
// ever loosened, the wildcard would be the next thing standing between a
// foreign page and the live log. Our own pages are same-origin with the
// stream, and same-origin reads need no CORS header, so naming the origin
// the browser used costs nothing.
//
// Why overwrite rather than remove: rweb's Response has no way to delete a
// header, and SSE headers are only queued — rweb writes them after the
// handler returns — so overwriting here takes effect. The Host header is
// safe to echo: guard() has already refused anything but 127.0.0.1:<port>
// or localhost:<port>. A handler that answered without opening a stream (a
// 404 for an unknown job) has no such header, and is left alone.
//
// The real fix, not setting the wildcard by default, shipped in rweb v0.3.0
// (its N-054: CORS on a stream is opt-in through SSECfg.AllowedOrigins, and
// cfgsync does not opt in). On v0.3.0 and later this wrapper finds no header
// and does nothing, so a stream carries no CORS header at all, which is
// stricter still. It stays anyway: it costs one header lookup per stream,
// and it keeps the wildcard away if a later rweb default ever changes back.
func sameOriginSSE(h rweb.Handler) rweb.Handler {
	return func(ctx rweb.Context) error {
		if err := h(ctx); err != nil {
			return err
		}
		if ctx.Response().Header("Access-Control-Allow-Origin") != "" {
			ctx.Response().SetHeader("Access-Control-Allow-Origin", "http://"+ctx.Request().Host())
		}
		return nil
	}
}

// httpError lets a handler choose the status for a failure. Without it every
// error is a 500, which is wrong for "no such item": that is the request's
// fault, and a 5xx in a log should mean the server's.
type httpError struct {
	status int
	err    error
}

func (h httpError) Error() string { return h.err.Error() }
func (h httpError) Unwrap() error { return h.err }

// withoutToken rebuilds a request URL with the token parameter removed.
func withoutToken(path, rawQuery string) string {
	q, err := url.ParseQuery(rawQuery)
	if err != nil {
		return path // an unparseable query is not worth preserving
	}
	q.Del("token")
	if len(q) == 0 {
		return path
	}
	return path + "?" + q.Encode()
}

// page adapts a handler that needs a core.Env: open one for this request,
// serialised by srv.mu, and render any error as a page rather than a bare
// 500 — the usual error here is a manifest someone is halfway through
// editing, which deserves its message shown.
//
// While a sync job holds the lock, a page waits up to busyWait for it and
// then answers with a "busy" page pointing at the job, instead of leaving
// the tab spinning for the length of a pull and push.
func (srv *server) page(h func(ctx rweb.Context, e *core.Env) error) rweb.Handler {
	return func(ctx rweb.Context) error {
		ctx.Set(ctxServer, srv)
		if !srv.lockWithin(busyWait) {
			return ctx.SetStatus(503).WriteHTML(busyPage(ctx, srv.runningJob()))
		}
		// An action has probably changed what the top bar shows. Refresh it
		// as soon as the lock is free rather than waiting for the watcher's
		// next round. Deferred before the unlock, so it runs after it.
		if ctx.Request().Method() != "GET" {
			defer srv.background.Go(srv.refreshPulse)
		}
		defer srv.mu.Unlock()

		e, err := core.Open(srv.opts.RepoFlag)
		if err != nil {
			return ctx.SetStatus(500).WriteHTML(errorPage(ctx, nil, err))
		}
		defer e.Close()
		if err := h(ctx, e); err != nil {
			status := 500
			var he httpError
			if errors.As(err, &he) {
				status, err = he.status, he.err
			}
			return ctx.SetStatus(status).WriteHTML(errorPage(ctx, e, err))
		}
		return nil
	}
}

// bare adapts a handler that must not take the lock — the pages that watch
// a job holding it. It still gets the server in its context, for the
// layout's preferences and live numbers.
func (srv *server) bare(h rweb.Handler) rweb.Handler {
	return func(ctx rweb.Context) error {
		ctx.Set(ctxServer, srv)
		return h(ctx)
	}
}

// busyWait is how long a page waits for the lock before giving up and
// showing the busy page. Ordinary requests take milliseconds, so this is
// only ever reached when a job (a sync over the network) holds the lock.
const busyWait = 2500 * time.Millisecond

// lockWithin acquires srv.mu, or reports false after d. sync.Mutex has no
// timed lock; polling TryLock is crude but entirely adequate for one user.
func (srv *server) lockWithin(d time.Duration) bool {
	deadline := time.Now().Add(d)
	for {
		if srv.mu.TryLock() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// ctxServer is the context key under which handlers find the server.
const ctxServer = "cfgsync.server"

// serverOf returns the server stored in a request's context, or nil (the
// signed-out page, tests).
func serverOf(ctx rweb.Context) *server {
	if ctx == nil {
		return nil
	}
	srv, _ := ctx.Get(ctxServer).(*server)
	return srv
}

// routes. Every state change is a POST that ends in a 303 redirect to a GET
// page (post/redirect/get), so reloading or going back never repeats an
// action, and each POST's outcome is reported by a flash message on the
// page it lands on.
func (srv *server) routes(s *rweb.Server) {
	// ── overview ──
	s.Get("/", srv.page(dashboard))
	s.Get("/health", srv.page(healthPage))
	s.Get("/log", srv.page(eventLog))

	// ── configuration ──
	s.Get("/items", srv.page(itemsPage))
	s.Get("/items/new", srv.page(newItemForm))
	s.Get("/items/:index", srv.page(itemPage))
	s.Get("/matrix", srv.page(matrix))
	s.Get("/machines", srv.page(machinesPage))
	s.Get("/edit", srv.page(editPage))

	// ── repo ──
	s.Get("/git", srv.page(gitPage))
	s.Get("/git/diff", srv.page(gitDiff))
	s.Get("/sync", srv.page(syncPage))
	s.Get("/jobs", srv.page(jobsPage))
	s.Get("/jobs/:key", srv.bare(srv.jobPage))
	s.Get("/jobs/:key/stream", sameOriginSSE(srv.jobStream))
	s.Get("/unlinked", srv.page(unlinked))
	s.Get("/adopt", srv.page(adoptPage))
	s.Get("/adopt/plan", srv.page(adoptPlanPage))

	// ── system ──
	s.Get("/settings", srv.page(srv.settingsPage))
	s.Get("/events", sameOriginSSE(srv.hub.Handler(s)))
	s.Get("/api/palette", srv.page(palette))
	s.Get("/api/pulse", func(ctx rweb.Context) error {
		return ctx.WriteJSON(srv.getPulse().json(srv.runningJob()))
	})

	// actions — each a POST answered with a redirect (see above)
	s.Post("/apply", srv.page(doApply))
	s.Post("/fetch", srv.page(doFetch))
	s.Post("/items", srv.page(doAddItem))
	s.Post("/items/:index", srv.page(doUpdateItem))
	s.Post("/items/:index/delete", srv.page(doDeleteItem))
	s.Post("/machines", srv.page(doMachine))
	s.Post("/adopt", srv.page(doAdopt))
	s.Post("/edit/review", srv.page(editReview))
	s.Post("/edit/back", srv.page(editBack))
	s.Post("/edit/save", srv.page(editSave))
	s.Post("/monaco/install", srv.page(doInstallMonaco))
	s.Post("/git/abort-rebase", srv.page(doAbortRebase))
	s.Post("/sync/run", srv.bare(srv.doSync))
	s.Post("/settings", srv.page(srv.doSettings))
	s.Post("/settings/token", srv.page(srv.doRotateToken))

	// assets
	// The stylesheet is Stylus, compiled by go-styl through rweb's stylus
	// middleware: /css/app.css compiles styles/app.styl from the embedded
	// tree, once, and serves it with an ETag. The theme tokens are compiled
	// to CSS custom properties, which is what lets the light/dark switch be
	// a data-theme attribute instead of a second stylesheet (see app.styl).
	s.Get("/css/*path", stylus.Handler(stylserve.Options{FS: stylesFS(), CustomProperties: themeTokens}))
	s.Get("/favicon.ico", func(ctx rweb.Context) error {
		ctx.Response().SetHeader("Content-Type", "image/svg+xml")
		ctx.Response().SetHeader("Cache-Control", "max-age=86400")
		return ctx.WriteString(faviconSVG)
	})
	s.Get("/ui.js", func(ctx rweb.Context) error {
		ctx.Response().SetHeader("Content-Type", "text/javascript; charset=utf-8")
		return ctx.Bytes(uiJS)
	})
	s.Get("/app.js", func(ctx rweb.Context) error {
		ctx.Response().SetHeader("Content-Type", "text/javascript; charset=utf-8")
		return ctx.WriteString(appJS)
	})
	// The locally installed editor (see internal/monaco): /monaco/vs/loader.js
	// -> <state>/monaco/<version>/vs/loader.js. StaticFilesAbs (rweb >= v0.1.30)
	// because the tree lives at an absolute path under the state directory,
	// which plain StaticFiles — always relative to the working directory —
	// cannot reach. Registered unconditionally: until Monaco is installed the
	// files are absent and requests get 404, and once the Install button has
	// run they are found, with no restart. It sits behind guard like every
	// other route, and brings traversal protection and If-Modified-Since.
	s.StaticFilesAbs("/monaco/", monaco.Dir(srv.home), 1)
}

// ── flash messages ───────────────────────────────────────────────────────

const flashCookie = "cfgsync_flash"

type flash struct{ kind, msg string } // kind is a banner class: good, warn, bad

// setFlash leaves a one-shot message for the next page. It travels in a
// cookie because the next request is a redirect's GET, which carries nothing
// else from this one; the value is query-escaped since cookie values may not
// hold spaces, commas or semicolons.
func setFlash(ctx rweb.Context, kind, msg string) {
	_ = ctx.SetCookieWithOptions(&rweb.Cookie{
		Name: flashCookie, Value: url.QueryEscape(kind + "|" + msg),
		Path: "/", MaxAge: 60, HttpOnly: true, SameSite: rweb.SameSiteStrictMode,
	})
}

// takeFlash reads and clears the message. ctx is nil for pages rendered
// outside a request's normal flow (the signed-out page).
func takeFlash(ctx rweb.Context) flash {
	if ctx == nil || !ctx.HasCookie(flashCookie) {
		return flash{}
	}
	raw, err := ctx.GetCookieAndClear(flashCookie)
	if err != nil {
		return flash{}
	}
	decoded, err := url.QueryUnescape(raw)
	if err != nil {
		return flash{}
	}
	kind, msg, _ := strings.Cut(decoded, "|")
	switch kind {
	case "good", "warn", "bad":
		return flash{kind, msg}
	}
	return flash{} // an unknown kind would become a CSS class; drop it
}

// done finishes an action: report, then redirect to a page that shows it.
func done(ctx rweb.Context, to, kind, msg string) error {
	setFlash(ctx, kind, msg)
	return ctx.Redirect(303, to)
}

// failed reports an action's error on the page the user came from, rather
// than a bare error page they would have to navigate back from.
func failed(ctx rweb.Context, to string, err error) error {
	return done(ctx, to, "bad", core.Describe(err))
}

// openBrowser is best effort; the link has already been printed.
func openBrowser(link string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", link)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", link)
	default:
		cmd = exec.Command("xdg-open", link)
	}
	_ = cmd.Start()
}

// faviconSVG is the sidebar's mark as a tab icon. Browsers accept SVG served
// at /favicon.ico when the content type says so, which saves a <link>.
const faviconSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32">` +
	`<rect width="32" height="32" rx="8" fill="#3d5bd9"/>` +
	`<path d="M23 11a8 8 0 1 0 1.5 7" fill="none" stroke="#fff" stroke-width="3" stroke-linecap="round"/>` +
	`<path d="M24 5v6h-6" fill="none" stroke="#fff" stroke-width="3" stroke-linecap="round" stroke-linejoin="round"/></svg>`
