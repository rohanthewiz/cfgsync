package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rohanthewiz/cfgsync/internal/gitx"
	"github.com/rohanthewiz/cfgsync/internal/manifest"
	"github.com/rohanthewiz/cfgsync/internal/version"
)

// The change gate: a heartbeat is rewritten when its content changes or
// its timestamp has aged past HeartbeatRefresh, and not otherwise.
func TestHeartbeatChangeGate(t *testing.T) {
	e, _, _ := syncSandbox(t)
	t0 := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)

	if wrote, err := writeHeartbeat(e, t0); err != nil || !wrote {
		t.Fatalf("first write: wrote=%v err=%v", wrote, err)
	}
	// A day later, nothing changed: no rewrite, so no commit noise.
	if wrote, err := writeHeartbeat(e, t0.Add(24*time.Hour)); err != nil || wrote {
		t.Fatalf("unchanged a day later: wrote=%v err=%v", wrote, err)
	}
	// Past the refresh interval: rewritten though nothing else changed.
	if wrote, err := writeHeartbeat(e, t0.Add(HeartbeatRefresh)); err != nil || !wrote {
		t.Fatalf("after the refresh interval: wrote=%v err=%v", wrote, err)
	}
	// A real change — the link apply makes — rewrites at once.
	if _, err := Apply(e, false); err != nil {
		t.Fatal(err)
	}
	if wrote, err := writeHeartbeat(e, t0.Add(HeartbeatRefresh+time.Hour)); err != nil || !wrote {
		t.Fatalf("after apply changed a link: wrote=%v err=%v", wrote, err)
	}

	var h Heartbeat
	data, err := os.ReadFile(filepath.Join(e.Repo, HeartbeatPath("box")))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &h); err != nil {
		t.Fatal(err)
	}
	if h.Machine != "box" || h.InManifest || len(h.Items) != 1 || h.Items[0].State != "ok" || h.Items[0].Dst != "~/.aliases" {
		t.Errorf("heartbeat = %+v", h)
	}
	if !h.Synced.Equal(t0.Add(HeartbeatRefresh + time.Hour)) {
		t.Errorf("synced = %v", h.Synced)
	}
}

// A damaged file counts as changed, so the next sync repairs it rather than
// leaving it broken forever.
func TestHeartbeatRepairsADamagedFile(t *testing.T) {
	e, _, _ := syncSandbox(t)
	p := filepath.Join(e.Repo, HeartbeatPath("box"))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, p, "{not json")
	if wrote, err := writeHeartbeat(e, time.Now()); err != nil || !wrote {
		t.Fatalf("wrote=%v err=%v", wrote, err)
	}
}

// A machine name that would escape the directory is refused.
func TestHeartbeatRefusesAPathAsAName(t *testing.T) {
	e, _, _ := syncSandbox(t)
	for _, name := range []string{"../evil", "a/b", "..", ""} {
		e.Machine = name
		if _, err := writeHeartbeat(e, time.Now()); err == nil {
			t.Errorf("%q: no error", name)
		}
	}
}

// The second sync with nothing changed makes no heartbeat commit, and the
// other machine sees the first one after pulling.
func TestSyncHeartbeatOnlyWhenChanged(t *testing.T) {
	e, other, git := syncSandbox(t)
	if _, err := Sync(e, SyncOptions{GitOut: &strings.Builder{}}, SyncHooks{}); err != nil {
		t.Fatal(err)
	}
	var note string
	res, err := Sync(e, SyncOptions{GitOut: &strings.Builder{}}, SyncHooks{
		Phase: func(p SyncPhase, s PhaseState, n string) {
			if p == PhaseHeartbeat && s != PhaseRunning {
				note = string(s) + ": " + n
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Heartbeat || res.Pushed != 0 {
		t.Errorf("second sync: heartbeat=%v pushed=%d", res.Heartbeat, res.Pushed)
	}
	if !strings.HasPrefix(note, "skipped: unchanged") {
		t.Errorf("heartbeat step: %q", note)
	}

	git(other, "pull", "-q")
	if _, err := os.Stat(filepath.Join(other, HeartbeatPath("box"))); err != nil {
		t.Errorf("other machine does not see the heartbeat: %v", err)
	}
}

// A heartbeat commit carries only the heartbeat, even with other work
// staged.
func TestCommitHeartbeatLeavesStagedWorkAlone(t *testing.T) {
	e, _, git := syncSandbox(t)
	mustWrite(t, filepath.Join(e.Repo, "shell", "aliases"), "half-done\n")
	git(e.Repo, "add", "shell/aliases")

	committed, _, err := commitHeartbeat(e, gitx.Repo{Dir: e.Repo, Out: &strings.Builder{}}, time.Now())
	if err != nil || !committed {
		t.Fatalf("committed=%v err=%v", committed, err)
	}
	if files := git(e.Repo, "show", "--name-only", "--format=", "HEAD"); files != HeartbeatPath("box") {
		t.Errorf("heartbeat commit holds %q", files)
	}
	if staged := git(e.Repo, "diff", "--cached", "--name-only"); staged != "shell/aliases" {
		t.Errorf("staged work after the commit: %q", staged)
	}
}

// Fleet matches heartbeats to manifest entries, calls a build behind when a
// newer one runs anywhere in the fleet, never calls an unversioned build
// behind, and keeps an unreadable file to its own row.
func TestFleet(t *testing.T) {
	e, _, git := syncSandbox(t)
	mustWrite(t, filepath.Join(e.Repo, manifest.FileName),
		"[machines.box]\ntags = []\n[machines.workmac]\ntags = [\"work\"]\n[machines.devbox]\ntags = []\n"+
			"[[item]]\nsrc = \"shell/aliases\"\ndst = \"~/.aliases\"\n")
	git(e.Repo, "commit", "-qam", "machines")
	var err error
	if e.Man, err = manifest.Load(e.Repo); err != nil {
		t.Fatal(err)
	}

	dir := filepath.Join(e.Repo, HeartbeatDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	beat := func(name, ver string, at time.Time) {
		data, _ := json.Marshal(Heartbeat{Format: heartbeatFormat, Machine: name, Hostname: name + "-host", Synced: at,
			Build: version.Build{Version: ver}})
		mustWrite(t, filepath.Join(dir, name+".json"), string(data))
	}
	now := time.Now()
	beat("workmac", "v0.2.0", now.Add(-FleetStaleAfter-time.Hour))
	beat("laptop", "v0.3.0", now) // the newest in the fleet; ordering itself is tested in internal/version
	beat("devbox", "(devel)", now)
	mustWrite(t, filepath.Join(dir, "broken.json"), "{")

	got := map[string]FleetMachine{}
	for _, f := range Fleet(e) {
		got[f.Name] = f
	}
	if len(got) != 5 {
		t.Fatalf("fleet = %+v", got)
	}
	if f := got["box"]; !f.This || !f.InManifest || f.Beat != nil {
		t.Errorf("box = %+v", f)
	}
	if f := got["workmac"]; !f.Behind || f.Newest.Version != "v0.3.0" || !f.Stale(now) {
		t.Errorf("workmac = %+v (want behind v0.3.0, stale)", f)
	}
	if note := got["workmac"].BuildNote(); note != "v0.2.0, behind v0.3.0" {
		t.Errorf("workmac note = %q", note)
	}
	if f := got["laptop"]; f.InManifest || f.Behind || f.Stale(now) {
		t.Errorf("laptop = %+v", f)
	}
	if f := got["devbox"]; f.Behind || !strings.HasPrefix(f.BuildNote(), "unknown version") {
		t.Errorf("devbox = %+v, note %q (an unversioned build must read as unknown, not behind)", f, f.BuildNote())
	}
	if f := got["broken"]; f.Err == "" || f.Beat != nil {
		t.Errorf("broken = %+v", f)
	}

	// Doctor turns those into fleet checks.
	names := map[string]CheckLevel{}
	for _, c := range fleetChecks(e, now) {
		names[c.Name] = c.Level
	}
	for name, level := range map[string]CheckLevel{
		"Every heartbeat file can be read":           CheckWarn,
		"Every machine has synced recently":          CheckWarn,
		"Every machine runs a current cfgsync":       CheckWarn,
		"Every reporting machine is in the manifest": CheckInfo,
	} {
		if got, ok := names[name]; !ok || got != level {
			t.Errorf("check %q: level %v, present %v", name, got, ok)
		}
	}
}
