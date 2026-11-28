package core

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/rohanthewiz/cfgsync/internal/manifest"
	"github.com/rohanthewiz/cfgsync/internal/state"
)

// withPlatformID makes this process look like a machine whose platform
// identifier is raw ("" = a platform without one), for the test's length.
// Two "machines" in one test process would otherwise share the real one.
func withPlatformID(t *testing.T, raw string) {
	t.Helper()
	saved := platformID
	platformID = func() string { return raw }
	t.Cleanup(func() { platformID = saved })
}

// withState gives a sandbox Env a state database of its own, which
// SetMachineName and RenameMachine need.
func withState(t *testing.T, e *Env) {
	t.Helper()
	st, err := state.Open(filepath.Join(t.TempDir(), "state.bytdb"))
	if err != nil {
		t.Fatal(err)
	}
	e.St = st
}

// plantHeartbeat writes machines/<name>.json as a machine with the given ID
// would have left it.
func plantHeartbeat(t *testing.T, dir, name, id, host string, at time.Time) {
	t.Helper()
	data, _ := json.Marshal(Heartbeat{Format: heartbeatFormat, Machine: name, Hostname: host, MachineID: id, Synced: at})
	if err := os.MkdirAll(filepath.Join(dir, HeartbeatDir), 0o755); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(dir, filepath.FromSlash(HeartbeatPath(name))), string(data))
}

var reID = regexp.MustCompile(`^[0-9a-f]{16}$`)

// The ID is derived from the platform identifier when there is one —
// hashed, stable, distinct per machine — and otherwise random, kept in
// state, and the same on the next run.
func TestMachineID(t *testing.T) {
	withPlatformID(t, "1A2B3C4D-PLATFORM-UUID")
	e := &Env{}
	a := e.MachineID()
	if !reID.MatchString(a) || a != e.MachineID() || strings.Contains(strings.ToUpper(a), "1A2B3C4D") {
		t.Errorf("derived ID %q: want 16 stable hex chars that do not reveal the identifier", a)
	}
	withPlatformID(t, "another-machine")
	if b := e.MachineID(); b == a {
		t.Error("two platform identifiers gave one ID")
	}

	withPlatformID(t, "")
	if id := (&Env{}).MachineID(); id != "" {
		t.Errorf("no platform ID and no state gave %q; want none", id)
	}
	path := filepath.Join(t.TempDir(), "state.bytdb")
	st, err := state.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	r := (&Env{St: st}).MachineID()
	if !reID.MatchString(r) {
		t.Fatalf("random ID %q", r)
	}
	again, err := state.Open(path) // the next run on the same machine
	if err != nil {
		t.Fatal(err)
	}
	if got := (&Env{St: again}).MachineID(); got != r {
		t.Errorf("random ID not kept: %q then %q", r, got)
	}
}

// Another machine's heartbeat under this machine's name is a clash; this
// machine's own, one without an ID, or none at all is not.
func TestNameClash(t *testing.T) {
	withPlatformID(t, "this-machine")
	e, _, _ := syncSandbox(t)
	now := time.Now()
	if NameClash(e, "box") != nil {
		t.Error("clash with no heartbeat at all")
	}
	plantHeartbeat(t, e.Repo, "box", "", "old-host", now)
	if NameClash(e, "box") != nil {
		t.Error("a heartbeat without an ID (an older cfgsync) must not count as a clash")
	}
	plantHeartbeat(t, e.Repo, "box", e.MachineID(), "MacBook-Air", now)
	if NameClash(e, "box") != nil {
		t.Error("this machine's own heartbeat counted as a clash")
	}
	plantHeartbeat(t, e.Repo, "box", "00000000deadbeef", "MacBook-Air", now)
	if h := NameClash(e, "box"); h == nil || h.Hostname != "MacBook-Air" {
		t.Errorf("another machine's heartbeat not reported: %+v", h)
	}
	withPlatformID(t, "")
	if NameClash(e, "box") != nil { // no state either, so no ID here
		t.Error("clash reported with no ID to compare against")
	}
}

// The case the guard exists for: two machines with one hostname. The second
// one's sync must not overwrite the first's heartbeat, and must still finish.
func TestSyncKeepsAnotherMachinesHeartbeat(t *testing.T) {
	withPlatformID(t, "this-machine")
	e, other, git := syncSandbox(t)
	plantHeartbeat(t, other, "box", "00000000deadbeef", "MacBook-Air", time.Now().Add(-time.Hour))
	git(other, "add", "--all")
	git(other, "commit", "-q", "-m", "heartbeat: box")
	git(other, "push", "-q")
	theirs := readFile(t, filepath.Join(other, HeartbeatPath("box")))

	var note string
	res, err := Sync(e, SyncOptions{GitOut: &strings.Builder{}}, SyncHooks{
		Phase: func(p SyncPhase, s PhaseState, n string) {
			if p == PhaseHeartbeat && s != PhaseRunning {
				note = string(s) + ": " + n
			}
		},
	})
	if err != nil {
		t.Fatalf("the sync itself must not fail over a heartbeat: %v", err)
	}
	if res.Heartbeat || !strings.HasPrefix(note, "failed:") || !strings.Contains(note, "already reports from another machine") {
		t.Errorf("heartbeat step: committed=%v, %q", res.Heartbeat, note)
	}
	if got := readFile(t, filepath.Join(e.Repo, HeartbeatPath("box"))); got != theirs {
		t.Errorf("the other machine's heartbeat was overwritten:\n%s", got)
	}
}

// Registering, claiming and naming refuse a name another machine reports
// under, and change nothing when they do.
func TestNameGuards(t *testing.T) {
	withPlatformID(t, "this-machine")
	e, _, _ := syncSandbox(t)
	withState(t, e)
	mustWrite(t, filepath.Join(e.Repo, manifest.FileName),
		"[machines.box]\ntags = [\"personal\"]\n[machines.workbox]\ntags = [\"work\"]\n"+
			"[[item]]\nsrc = \"shell/aliases\"\ndst = \"~/.aliases\"\n")
	var err error
	if e.Man, err = manifest.Load(e.Repo); err != nil {
		t.Fatal(err)
	}
	before := readFile(t, filepath.Join(e.Repo, manifest.FileName))
	now := time.Now()
	plantHeartbeat(t, e.Repo, "box", "00000000deadbeef", "MacBook-Air", now)     // a twin that took "box" first
	plantHeartbeat(t, e.Repo, "workbox", "00000000cafef00d", "work-laptop", now) // a real machine, not a placeholder

	for name, err := range map[string]error{
		"register under a taken name": RegisterMachine(e, []string{"mac"}),
		"claim a live machine's entry": func() error {
			if err := SetMachineName(e, "fresh"); err != nil {
				return err
			}
			return ClaimMachine(e, "workbox")
		}(),
		"take a taken name": SetMachineName(e, "workbox"),
	} {
		if !errors.Is(err, ErrNameTaken) {
			t.Errorf("%s: err = %v, want ErrNameTaken", name, err)
		}
	}
	if after := readFile(t, filepath.Join(e.Repo, manifest.FileName)); after != before {
		t.Errorf("a refused operation changed the manifest:\n%s", after)
	}
	if e.Machine != "fresh" {
		t.Errorf("machine = %q; the refused SetMachineName must leave the name alone", e.Machine)
	}

	// A free name works, and so does registering under it.
	if err := RegisterMachine(e, []string{"mac"}); err != nil {
		t.Errorf("register under a free name: %v", err)
	}
}

// Renaming this machine's entry takes its old heartbeat with it — the file
// that would otherwise read as a machine reporting without an entry — and
// leaves a file that is not this machine's alone.
func TestRenameRemovesOwnOldHeartbeat(t *testing.T) {
	withPlatformID(t, "this-machine")
	e, _, _ := syncSandbox(t)
	withState(t, e)
	mustWrite(t, filepath.Join(e.Repo, manifest.FileName),
		"[machines.box]\ntags = []\n[machines.spare]\ntags = []\n[[item]]\nsrc = \"shell/aliases\"\ndst = \"~/.aliases\"\n")
	var err error
	if e.Man, err = manifest.Load(e.Repo); err != nil {
		t.Fatal(err)
	}
	plantHeartbeat(t, e.Repo, "box", e.MachineID(), "MacBook-Air", time.Now())
	plantHeartbeat(t, e.Repo, "spare", "00000000deadbeef", "elsewhere", time.Now())

	if err := RenameMachine(e, "box", "box-m3"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(e.Repo, HeartbeatPath("box"))); !os.IsNotExist(err) {
		t.Errorf("own heartbeat under the old name still there: %v", err)
	}
	if e.Machine != "box-m3" {
		t.Errorf("machine = %q", e.Machine)
	}
	if err := RenameMachine(e, "spare", "spare2"); err != nil { // another machine's entry
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(e.Repo, HeartbeatPath("spare"))); err != nil {
		t.Errorf("another machine's heartbeat was removed: %v", err)
	}
}

// A file left under a machine's old name is reported as such — not as a
// machine reporting without an entry — and Health names a clash.
func TestFleetFindsEarlierNamesAndClashes(t *testing.T) {
	withPlatformID(t, "this-machine")
	e, _, _ := syncSandbox(t)
	withState(t, e)
	mustWrite(t, filepath.Join(e.Repo, manifest.FileName),
		"[machines.box]\ntags = []\n[machines.laptop]\ntags = []\n[[item]]\nsrc = \"shell/aliases\"\ndst = \"~/.aliases\"\n")
	var err error
	if e.Man, err = manifest.Load(e.Repo); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	plantHeartbeat(t, e.Repo, "old-laptop", "00000000deadbeef", "lap", now.Add(-48*time.Hour)) // laptop's earlier name
	plantHeartbeat(t, e.Repo, "laptop", "00000000deadbeef", "lap", now)
	plantHeartbeat(t, e.Repo, "MacBook-Air", e.MachineID(), "MacBook-Air", now) // this machine's earlier name

	checks := map[string]Check{}
	for _, c := range fleetChecks(e, now) {
		checks[c.Name] = c
	}
	c, ok := checks["Every heartbeat is under a machine's current name"]
	if !ok || !strings.Contains(c.Detail, "machines/old-laptop.json (now laptop)") || !strings.Contains(c.Detail, "machines/MacBook-Air.json (now box)") {
		t.Errorf("earlier-name check = %+v", c)
	}
	if c, ok := checks["Every reporting machine is in the manifest"]; ok {
		t.Errorf("an earlier name was reported as an unlisted machine: %+v", c)
	}

	// Doctor's machine area: another machine under this machine's name.
	plantHeartbeat(t, e.Repo, "box", "00000000cafef00d", "MacBook-Air", now)
	r, err := Status(e, false)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range Doctor(e, r) {
		if c.Name == "No other machine goes by this name" {
			found = c.Level == CheckWarn
		}
	}
	if !found {
		t.Error("Doctor did not warn about another machine under this name")
	}
}
