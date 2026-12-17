package web

import (
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rohanthewiz/cfgsync/internal/manifest"
	"github.com/rohanthewiz/rweb"
)

// testServer builds the real server — middleware, routes, embedded assets
// — over a throwaway home and repo, and returns it with the headers a
// signed-in browser on the right port would send.
func testServer(t *testing.T) (*rweb.Server, []rweb.Header) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home, repo := filepath.Join(root, "home"), filepath.Join(root, "repo")
	t.Setenv("HOME", home)
	t.Setenv("CFGSYNC_REPO", repo)
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, d := range []string{home, filepath.Join(repo, "shell")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(rel, content string) {
		if err := os.WriteFile(filepath.Join(repo, rel), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("shell/aliases", "alias ll='ls -l'\n")
	write(manifest.FileName, "[machines.box]\ntags = [\"x\"]\n\n[[item]]\nsrc = \"shell/aliases\"\ndst = \"~/.aliases\"\n")
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "--all"},
		{"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "base"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write("shell/aliases", "alias ll='ls -l'\nalias la='ls -a'\n") // something uncommitted to show

	srv, s, err := newServer(Options{Port: 7499}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		srv.hub.Close()
		// A POST leaves a top-bar refresh running, which opens state under
		// the temporary $HOME; t.TempDir's removal (registered earlier, so
		// run later) would race it and fail with "directory not empty".
		srv.background.Wait()
	})
	return s, []rweb.Header{{Key: "Host", Value: "127.0.0.1:7499"}, {Key: "Cookie", Value: cookieName + "=" + srv.currentToken()}}
}

// Every page renders through the real middleware with a 200 and a title,
// and the stylesheet compiles — a broken page or sheet fails here rather
// than in a browser.
func TestEveryPageRenders(t *testing.T) {
	s, hdr := testServer(t)
	for _, p := range []string{
		"/", "/health", "/log", "/items", "/items/new", "/items/0", "/matrix", "/matrix?sim=1&sim_tags=x",
		"/machines", "/edit?path=cfgsync.toml", "/git", "/git/diff?path=shell%2Faliases", "/sync", "/jobs",
		"/unlinked", "/adopt", "/settings",
	} {
		res := s.Request("GET", p, hdr, nil)
		if res.Status() != 200 {
			t.Errorf("GET %s = %d\n%.400s", p, res.Status(), res.Body())
			continue
		}
		if p != "/git/diff?path=shell%2Faliases" && !strings.Contains(string(res.Body()), "<title>") {
			t.Errorf("GET %s: no <title>", p)
		}
	}
	css := s.Request("GET", "/css/app.css", hdr, nil)
	if css.Status() != 200 || !strings.Contains(string(css.Body()), "var(--bg)") {
		t.Errorf("app.css = %d, %.200s", css.Status(), css.Body())
	}
	for _, p := range []string{"/ui.js", "/api/palette", "/api/pulse", "/favicon.ico"} {
		if res := s.Request("GET", p, hdr, nil); res.Status() != 200 {
			t.Errorf("GET %s = %d", p, res.Status())
		}
	}
}

// The diff endpoint is an allow-list of currently changed files: anything
// else, including a traversal, is refused.
func TestGitDiffOnlyServesChangedFiles(t *testing.T) {
	s, hdr := testServer(t)
	for _, p := range []string{"cfgsync.toml", "../../etc/passwd", "/etc/passwd"} {
		res := s.Request("GET", "/git/diff?path="+url.QueryEscape(p), hdr, nil)
		if res.Status() == 200 {
			t.Errorf("diff of %q served: %.200s", p, res.Body())
		}
	}
}

// A state-changing request needs a same-origin Origin header; with one, it
// is carried out and redirected (post/redirect/get).
func TestPostsNeedOrigin(t *testing.T) {
	s, hdr := testServer(t)
	form := []rweb.Header{{Key: "Content-Type", Value: "application/x-www-form-urlencoded"}}
	if res := s.Request("POST", "/apply", append(hdr, form...), strings.NewReader("")); res.Status() != 403 {
		t.Errorf("POST without Origin = %d, want 403", res.Status())
	}
	withOrigin := append(append(hdr, form...), rweb.Header{Key: "Origin", Value: "http://127.0.0.1:7499"})
	if res := s.Request("POST", "/apply", withOrigin, strings.NewReader("")); res.Status() != 303 {
		t.Errorf("POST with Origin = %d, want 303: %.300s", res.Status(), res.Body())
	}
	if _, err := os.Readlink(filepath.Join(os.Getenv("HOME"), ".aliases")); err != nil {
		t.Errorf("apply did not link: %v", err)
	}
}

// Redirect targets taken from forms must stay on this site.
func TestSafeBack(t *testing.T) {
	for in, want := range map[string]string{
		"/git": "/git", "/items?x=1": "/items?x=1", "": "/", "https://evil.example/": "/",
		"//evil.example/": "/", "/\\evil": "/", "javascript:alert(1)": "/",
	} {
		if got := safeBack(in); got != want {
			t.Errorf("safeBack(%q) = %q, want %q", in, got, want)
		}
	}
}

// Git's output arrives in arbitrary chunks; the job cuts it into one event
// per line, treating a carriage return (a progress redraw) as a line end,
// and finish flushes a partial last line before "done".
func TestJobWriterLines(t *testing.T) {
	j := newJob("sync", "Sync")
	j.Write([]byte("one\ntw"))
	j.Write([]byte("o\rthree"))
	j.finish("ok", "fine")
	events, done, status, _, _ := j.snapshot()
	var lines []string
	for _, ev := range events {
		if ev.Kind == "line" {
			lines = append(lines, ev.Text)
		}
	}
	if strings.Join(lines, "|") != "one|two|three" {
		t.Errorf("lines = %q", lines)
	}
	if !done || status != "ok" || events[len(events)-1].Kind != "done" {
		t.Errorf("finish: done=%v status=%q last=%+v", done, status, events[len(events)-1])
	}
	for i, ev := range events {
		if ev.Seq != i+1 {
			t.Errorf("event %d has seq %d", i, ev.Seq)
		}
	}
}

func TestSyncMessageTemplate(t *testing.T) {
	if got := (uiSettings{}).syncMessage("box"); got != "" {
		t.Errorf("empty template = %q, want core's default (\"\")", got)
	}
	got := (uiSettings{SyncMessage: "sync {machine} on {date}"}).syncMessage("box")
	if !strings.HasPrefix(got, "sync box on 20") {
		t.Errorf("template = %q", got)
	}
}

// An SSE stream never carries the wildcard Access-Control-Allow-Origin, and
// a handler that answers without a stream gains no CORS header at all.
//
// Two answers are correct for a stream, depending on the rweb version:
//   - rweb v0.3.0 and later (its N-054), the version in go.mod, sets no
//     CORS header unless the server opts in with SSECfg.AllowedOrigins,
//     which cfgsync does not, so there is nothing to narrow and the header
//     is absent;
//   - rweb up to v0.2.0 set "*" in SetSSEHeaders, and sameOriginSSE
//     narrowed it to this server's own origin. sameOriginSSE stays as a
//     guard should a default like that ever return.
//
// Absent is the stricter of the two (only same-origin pages can read the
// stream, and those need no CORS header), so the test accepts either and
// refuses only the wildcard or a foreign origin. It checks the property
// that matters, never "*", rather than which of the two mechanisms gave it.
func TestSSEStreamsAreSameOrigin(t *testing.T) {
	s := rweb.NewServer(rweb.ServerOptions{})
	s.Get("/stream", sameOriginSSE(func(ctx rweb.Context) error {
		ch := make(chan any)
		close(ch) // a finished stream, so the synthetic request returns
		return s.SetupSSE(ctx, ch, "message")
	}))
	s.Get("/missing", sameOriginSSE(func(ctx rweb.Context) error {
		return ctx.SetStatus(404).WriteString("no such running job")
	}))

	for _, host := range []string{"127.0.0.1:7499", "localhost:7499"} {
		res := s.Request("GET", "/stream", []rweb.Header{{Key: "Host", Value: host}}, nil)
		if got := res.Header("Access-Control-Allow-Origin"); got != "" && got != "http://"+host {
			t.Errorf("Host %s: Access-Control-Allow-Origin = %q, want %q or none", host, got, "http://"+host)
		}
	}
	res := s.Request("GET", "/missing", []rweb.Header{{Key: "Host", Value: "127.0.0.1:7499"}}, nil)
	if got := res.Header("Access-Control-Allow-Origin"); got != "" {
		t.Errorf("non-stream answer gained Access-Control-Allow-Origin = %q", got)
	}
}

// Every event stream starts with a message as it opens. WebKit fires an
// EventSource's open event only on the first body bytes, so without it
// Safari showed "connecting…" until the hub's first heartbeat, up to 20 s.
// The option is what is checked: a synthetic request does not capture a
// stream's body, which goes straight to the connection. (End to end it was
// checked with curl and Playwright's WebKit; see N-043.)
func TestStreamsOpenWithAMessage(t *testing.T) {
	if !serverOptions("127.0.0.1:0", nil).SSECfg.SendConnectedEvent {
		t.Error("serverOptions does not open streams with a message")
	}
}
