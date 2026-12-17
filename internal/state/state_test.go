package state

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// A Store reads the file as it is now, not as it was when the Store was
// made. This is the property the per-operation session exists for: the
// original fault was a process holding the database open, answering from
// memory and writing at a stale offset, after another had changed the file.
func TestStoreSeesWhatAnotherStoreWrote(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.bytdb")
	first, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Open(path) // opened while first is still in use
	if err != nil {
		t.Fatal(err)
	}
	if err := second.Set(KeyMachine, "workmac"); err != nil {
		t.Fatal(err)
	}
	// first writes after second did — the step that used to revert the name.
	if err := first.Set(KeyRepo, "/some/repo"); err != nil {
		t.Fatal(err)
	}
	for name, s := range map[string]*Store{"first": first, "second": second} {
		if got, err := s.Get(KeyMachine); err != nil || got != "workmac" {
			t.Errorf("%s: machine = %q, %v; want workmac", name, got, err)
		}
		if got, err := s.Get(KeyRepo); err != nil || got != "/some/repo" {
			t.Errorf("%s: repo = %q, %v; want /some/repo", name, got, err)
		}
	}
}

// Reading must not write. The log is append-only, so a read that wrote would
// grow the file on every command and every page of the web app — and every
// such write was a chance to collide with another process.
func TestReadsDoNotGrowTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.bytdb")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Set(KeyMachine, "box"); err != nil {
		t.Fatal(err)
	}
	if err := s.Log("apply", "1 ok"); err != nil {
		t.Fatal(err)
	}
	before := fileSize(t, path)

	again, err := Open(path) // a second Open runs the schema DDL again
	if err != nil {
		t.Fatal(err)
	}
	if _, err := again.Get(KeyMachine); err != nil {
		t.Fatal(err)
	}
	if _, err := again.Get("never-set"); err != nil {
		t.Fatal(err)
	}
	if _, err := again.Events(10); err != nil {
		t.Fatal(err)
	}
	if _, err := again.Last("apply"); err != nil {
		t.Fatal(err)
	}
	if _, err := again.Jobs(10); err != nil {
		t.Fatal(err)
	}
	if _, err := again.Links(); err != nil {
		t.Fatal(err)
	}
	// An apply that changed no link passes nothing to record; that must not
	// write either.
	if err := again.UpdateLinks(nil, nil); err != nil {
		t.Fatal(err)
	}
	if after := fileSize(t, path); after != before {
		t.Errorf("file grew from %d to %d bytes across reads", before, after)
	}
}

// An unset key and an unreadable database must not look alike: Get returns
// "" for both, and only the error tells them apart. Callers that decide
// something from an empty answer (which machine is this?) depend on it.
func TestGetReportsAnUnreadableDatabase(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read a file with no permission bits")
	}
	path := filepath.Join(t.TempDir(), "s.bytdb")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if v, err := s.Get(KeyMachine); v != "" || err != nil {
		t.Fatalf("unset key: got %q, %v; want \"\" and no error", v, err)
	}
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(path, 0o644) })

	if v, err := s.Get(KeyMachine); err == nil {
		t.Errorf("unreadable database: got %q and no error", v)
	} else if errors.Is(err, ErrBusy) {
		t.Errorf("unreadable database reported as busy: %v", err)
	}
	if _, err := Open(path); err == nil {
		t.Error("Open succeeded on an unreadable database")
	}
}

func fileSize(t *testing.T, path string) int64 {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Size()
}
