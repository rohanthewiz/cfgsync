package web

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rohanthewiz/cfgsync/internal/state"
	"github.com/rohanthewiz/element"
)

// N-036: with the machine's name unknown, the pending count is a guess and
// there is no plan to link to, so the top bar and the nav badge show "?"
// and point at Health instead of at #plan.
func TestPendingIsUnknownWithoutAName(t *testing.T) {
	p := pulse{Pending: 3, NameUnknown: true}
	if got := p.json(nil)["pending"]; got != "?" {
		t.Errorf("pulse JSON pending = %v, want \"?\"", got)
	}

	b := element.AcquireBuilder()
	defer element.ReleaseBuilder(b)
	topPills(b, p)
	navBadge(b, "/", p, nil)
	out := b.String()
	if strings.Contains(out, "#plan") || !strings.Contains(out, `href="/health"`) {
		t.Errorf("pending pill should link to /health, not #plan:\n%s", out)
	}
	if strings.Contains(out, ">3<") {
		t.Errorf("the guessed count was rendered:\n%s", out)
	}
	if strings.Count(out, ">?<") != 2 {
		t.Errorf("want \"?\" in both the pill and the nav badge:\n%s", out)
	}

	// The ordinary case is unchanged.
	p.NameUnknown = false
	if got := p.json(nil)["pending"]; got != 3 {
		t.Errorf("pulse JSON pending = %v, want 3", got)
	}
}

// The dashboard itself, served with the state database unreadable: its
// headline says there is no plan and links to Health, and it no longer
// offers "N need attention" pointing at a #plan that is not rendered —
// nor does the failing-checks panel or the sync page's apply step repeat
// the guessed count.
func TestDashboardWithoutAName(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read a file with no permission bits")
	}
	s, hdr := testServer(t)
	db := state.DefaultPath(os.Getenv("HOME"))
	if _, err := os.Stat(db); err != nil {
		t.Fatalf("setup: no state database at %s", filepath.Dir(db))
	}
	if err := os.Chmod(db, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(db, 0o644) })

	res := s.Request("GET", "/", hdr, nil)
	if res.Status() != 200 {
		t.Fatalf("GET / = %d\n%.400s", res.Status(), res.Body())
	}
	body := string(res.Body())
	if !strings.Contains(body, "no plan: machine name unknown") {
		t.Error("the dashboard does not say why there is no plan")
	}
	if i := strings.Index(body, `href="#plan"`); i >= 0 {
		t.Errorf("the dashboard still links to the plan: …%.120s…", body[i:])
	}
	// The failing-checks panel used to repeat the guessed count, through
	// Health's "Every link is in place".
	if strings.Contains(body, "need attention") {
		t.Error("a guessed pending count is still shown")
	}

	// The sync page's apply step drew from the same guessed count.
	sp := s.Request("GET", "/sync", hdr, nil)
	if sp.Status() != 200 || strings.Contains(string(sp.Body()), "need attention now") ||
		!strings.Contains(string(sp.Body()), "which could not be read") {
		t.Errorf("GET /sync = %d; want no guessed count in its apply step", sp.Status())
	}
}
