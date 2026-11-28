package gitx

import (
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// testRepo makes a one-commit repo, with git cut off from the developer's
// own configuration so hooks, signing and credential helpers cannot take
// part. It returns the repo and a helper that runs git in it and fails the
// test on error.
func testRepo(t *testing.T) (Repo, func(args ...string) string) {
	t.Helper()
	for k, v := range map[string]string{
		"GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@t", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@t",
	} {
		t.Setenv(k, v)
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "f"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "--all")
	git("commit", "-q", "-m", "base")
	return Repo{Dir: dir}, git
}

// silentRemote is a server that accepts every connection and then says
// nothing: the remote behind a VPN that is half up, or a captive portal. It
// is the case a timeout exists for — a refused or unresolvable remote fails
// by itself at once.
//
// It keeps the connections it accepted, so a test can ask afterwards whether
// the client on the other end is still alive.
type silentRemote struct {
	ln    net.Listener
	mu    sync.Mutex
	conns []net.Conn
}

func newSilentRemote(t *testing.T) *silentRemote {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &silentRemote{ln: ln}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return // listener closed: the test is over
			}
			s.mu.Lock()
			s.conns = append(s.conns, c)
			s.mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, c := range s.conns {
			c.Close()
		}
	})
	return s
}

func (s *silentRemote) url() string { return "http://" + s.ln.Addr().String() + "/x.git" }

func (s *silentRemote) accepted() []net.Conn {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]net.Conn(nil), s.conns...)
}

// within runs fn and fails the test if it has not returned by limit. fn runs
// in a goroutine so that a regression shows up as a failure with a message,
// not as the whole test binary hanging until `go test` gives up on it.
func within(t *testing.T, limit time.Duration, what string, fn func()) time.Duration {
	t.Helper()
	start := time.Now()
	done := make(chan struct{})
	go func() { fn(); close(done) }()
	select {
	case <-done:
		return time.Since(start)
	case <-time.After(limit):
		t.Fatalf("%s had not returned after %s", what, limit)
		return 0
	}
}

// A fetch's timeout must hold against a remote that accepts the connection
// and never answers. It did not: git was killed at the deadline, but its
// transport helper (git-remote-http) lived on holding git's output pipe, and
// cmd.Run waited for that pipe — a 6 s bound was measured at 30 s, and in the
// web app the wait is spent holding the server lock.
//
// Two things are checked. The call returns close to its deadline; and the
// helper is dead afterwards, which is seen from the server's side: a killed
// client's socket is closed by the kernel, so the connection it opened reads
// EOF (or a reset) instead of staying open.
func TestFetchTimeoutHoldsAgainstASilentRemote(t *testing.T) {
	repo, git := testRepo(t)
	remote := newSilentRemote(t)
	git("remote", "add", "origin", remote.url())

	const timeout = time.Second
	// The deadline, the grace period after the kill, and slack for a loaded
	// machine. Far below the tens of seconds the bug cost, far above what a
	// working kill needs.
	limit := timeout + killGrace + 4*time.Second

	var err error
	took := within(t, limit, "Fetch", func() { err = repo.Fetch(timeout) })
	if err == nil {
		t.Fatal("Fetch succeeded against a remote that never answers")
	}
	t.Logf("Fetch returned after %s: %v", took.Round(10*time.Millisecond), err)

	conns := remote.accepted()
	if len(conns) == 0 {
		// This git has no HTTP transport, so it failed without ever
		// connecting. The bound above still held; there is no helper whose
		// death could be checked.
		t.Skip("git made no connection (no http transport?); helper check skipped")
	}
	if took < timeout/2 {
		t.Errorf("Fetch returned after %s, before its %s deadline, despite having connected", took, timeout)
	}
	for _, c := range conns {
		// Drain whatever request the helper sent, then expect the stream to
		// end. A read that times out instead means the peer is still there.
		_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
		buf := make([]byte, 4096)
		for {
			if _, rerr := c.Read(buf); rerr != nil {
				var ne net.Error
				if errors.As(rerr, &ne) && ne.Timeout() {
					t.Error("the transport helper is still connected after Fetch gave up: git's process group was not killed")
				}
				break
			}
		}
	}
}

// Status with fetch set is the path `cfgsync status` and the web pages take.
// A remote that hangs is not an error for it: it reports Fetched=false and
// the counts from the last fetch — but it has to do so within its timeout.
func TestStatusFetchIsBounded(t *testing.T) {
	repo, git := testRepo(t)
	remote := newSilentRemote(t)
	git("remote", "add", "origin", remote.url())

	const timeout = time.Second
	var info Info
	var err error
	within(t, timeout+killGrace+4*time.Second, "Status", func() { info, err = repo.Status(true, timeout) })
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if info.Fetched {
		t.Error("Fetched = true against a remote that never answers")
	}
	if info.Branch != "main" {
		t.Errorf("Branch = %q, want main", info.Branch)
	}
}

// A repo with no commit yet — what `cfgsync init` leaves — still has a
// status: its branch name, its untracked files, and no upstream. Before
// this, rev-parse's "unknown revision HEAD" made Status fail, and with it
// `cfgsync status` and the first `cfgsync sync`.
func TestStatusOnAnUnbornBranch(t *testing.T) {
	_, git := testRepo(t) // for its isolated git environment and helper
	fresh := filepath.Join(t.TempDir(), "fresh")
	git("init", "-q", "-b", "trunk", fresh)
	if err := os.WriteFile(filepath.Join(fresh, "f"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	info, err := Repo{Dir: fresh}.Status(false, 0)
	if err != nil {
		t.Fatalf("Status on an unborn branch: %v", err)
	}
	if info.Branch != "trunk" || info.Detached() {
		t.Errorf("Branch = %q, want trunk", info.Branch)
	}
	if len(info.Dirty) != 1 || info.HasUpstream {
		t.Errorf("Dirty = %v, HasUpstream = %v; want one untracked file and no upstream", info.Dirty, info.HasUpstream)
	}
}

// Operation names what is stopped half-way, and Unmerged marks the paths
// left in conflict — the two facts sync's preflight is built on.
func TestOperationAndUnmerged(t *testing.T) {
	repo, git := testRepo(t)
	write := func(content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo.Dir, "f"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Two branches change the same line, so combining them must conflict.
	git("checkout", "-q", "-b", "side")
	write("side\n")
	git("commit", "-q", "-am", "side")
	git("checkout", "-q", "main")
	write("main\n")
	git("commit", "-q", "-am", "main")

	if op := repo.Operation(); op != "" {
		t.Fatalf("Operation = %q on a quiet repo", op)
	}

	// conflicted runs a git command that is expected to stop at a conflict.
	conflicted := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo.Dir
		if out, err := cmd.CombinedOutput(); err == nil {
			t.Fatalf("git %v did not conflict:\n%s", args, out)
		}
	}
	unmerged := func() []string {
		t.Helper()
		info, err := repo.Status(false, 0)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, c := range ParsePorcelain(info.Dirty) {
			if c.Unmerged() {
				out = append(out, c.Path)
			}
		}
		return out
	}

	conflicted("merge", "side")
	if op := repo.Operation(); op != "merge" {
		t.Errorf("Operation = %q during a conflicted merge", op)
	}
	if got := unmerged(); len(got) != 1 || got[0] != "f" {
		t.Errorf("unmerged during merge = %v, want [f]", got)
	}
	git("merge", "--abort")

	conflicted("rebase", "side")
	if op := repo.Operation(); op != "rebase" {
		t.Errorf("Operation = %q during a conflicted rebase", op)
	}
	if !repo.RebaseInProgress() {
		t.Error("RebaseInProgress = false during a conflicted rebase")
	}
	if info, _ := repo.Status(false, 0); !info.Detached() {
		t.Errorf("Detached = false during a rebase (branch %q)", info.Branch)
	}
	git("rebase", "--abort")

	if op := repo.Operation(); op != "" {
		t.Errorf("Operation = %q after aborting", op)
	}
	if info, _ := repo.Status(false, 0); info.Detached() {
		t.Error("Detached = true back on main")
	}
}
