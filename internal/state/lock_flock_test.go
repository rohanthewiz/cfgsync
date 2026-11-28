//go:build darwin || linux || freebsd || netbsd || openbsd || dragonfly

package state

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"
)

// The tests here need more than one process, because that is the fault: two
// Stores in one process share bytdb's engine and never disagreed. The test
// binary re-executes itself as the other processes —
//
//	go test ──▶ TestMain ──▶ m.Run() ──▶ TestConcurrentProcesses…
//	                                         │ exec os.Args[0], helperEnv set
//	                                         ▼
//	                          TestMain ──▶ helperMain() ──▶ exit
//
// — which keeps the helper's code beside the test that needs it and builds
// nothing extra.
const (
	helperEnv   = "CFGSYNC_STATE_HELPER" // the database path; set only for helpers
	helperIDEnv = "CFGSYNC_STATE_HELPER_ID"
	helperNEnv  = "CFGSYNC_STATE_HELPER_N"
)

func TestMain(m *testing.M) {
	if path := os.Getenv(helperEnv); path != "" {
		os.Exit(helperMain(path, os.Getenv(helperIDEnv), os.Getenv(helperNEnv)))
	}
	os.Exit(m.Run())
}

// helperMain is one competing cfgsync: it opens the store and makes n writes
// of each kind, under keys no other writer uses.
func helperMain(path, id, count string) int {
	n, _ := strconv.Atoi(count)
	s, err := Open(path)
	if err == nil {
		err = writeBatch(s, id, n)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "helper "+id+":", err)
		return 1
	}
	return 0
}

func writeBatch(s *Store, id string, n int) error {
	for i := 0; i < n; i++ {
		if err := s.Set(fmt.Sprintf("k-%s-%d", id, i), id); err != nil {
			return err
		}
		if err := s.Log("test", id); err != nil {
			return err
		}
	}
	return nil
}

// Several processes writing at once lose nothing and leave a file that still
// opens. Without the lock this fails in one of the two ways the fault showed
// itself: settings missing (a write landed on top of another's), or the
// database refusing to open (a record cut in half mid-file).
func TestConcurrentProcessesLoseNoWrites(t *testing.T) {
	const helpers, each = 4, 20
	path := filepath.Join(t.TempDir(), "s.bytdb")
	parent, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	fail := make(chan string, helpers+1)
	for h := 0; h < helpers; h++ {
		id := "p" + strconv.Itoa(h)
		cmd := exec.Command(os.Args[0])
		cmd.Env = append(os.Environ(), helperEnv+"="+path, helperIDEnv+"="+id, helperNEnv+"="+strconv.Itoa(each))
		wg.Add(1)
		go func() {
			defer wg.Done()
			if out, err := cmd.CombinedOutput(); err != nil {
				fail <- fmt.Sprintf("%s: %v\n%s", id, err, out)
			}
		}()
	}
	// The parent writes too, through a Store opened before any helper ran:
	// the long-lived holder of the original report.
	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := writeBatch(parent, "parent", each); err != nil {
			fail <- "parent: " + err.Error()
		}
	}()
	wg.Wait()
	close(fail)
	for msg := range fail {
		t.Error(msg)
	}

	check, err := Open(path) // a corrupted log fails here
	if err != nil {
		t.Fatalf("database does not open after concurrent writes: %v", err)
	}
	ids := []string{"parent"}
	for h := 0; h < helpers; h++ {
		ids = append(ids, "p"+strconv.Itoa(h))
	}
	missing := 0
	for _, id := range ids {
		for i := 0; i < each; i++ {
			if v, err := check.Get(fmt.Sprintf("k-%s-%d", id, i)); err != nil || v != id {
				missing++
			}
		}
	}
	if missing > 0 {
		t.Errorf("%d of %d settings lost", missing, len(ids)*each)
	}
	events, err := check.Events(1000)
	if err != nil {
		t.Fatal(err)
	}
	if want := len(ids) * each; len(events) != want {
		t.Errorf("event log has %d rows, want %d", len(events), want)
	}
}

// A lock that never comes free is reported as ErrBusy after lockWait — not
// waited on for ever, and not confused with a damaged database — and the
// store works again as soon as the holder lets go.
func TestHeldLockReportsBusyThenRecovers(t *testing.T) {
	old := lockWait
	lockWait = 150 * time.Millisecond
	t.Cleanup(func() { lockWait = old })

	path := filepath.Join(t.TempDir(), "s.bytdb")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Set(KeyMachine, "box"); err != nil {
		t.Fatal(err)
	}

	// Stand in for another process mid-session. A second descriptor on the
	// lock file excludes like another process would (see lockFile).
	release, err := lockFile(path+".lock", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, err = s.Get(KeyMachine)
	waited := time.Since(start)
	if !errors.Is(err, ErrBusy) {
		t.Errorf("Get under a held lock: err = %v, want ErrBusy", err)
	}
	if waited < lockWait || waited > lockWait+2*time.Second {
		t.Errorf("waited %v for the lock, want about %v", waited, lockWait)
	}
	if _, err := Open(path); !errors.Is(err, ErrBusy) {
		t.Errorf("Open under a held lock: err = %v, want ErrBusy", err)
	}

	release()
	if v, err := s.Get(KeyMachine); err != nil || v != "box" {
		t.Errorf("after release: got %q, %v; want box", v, err)
	}
}
