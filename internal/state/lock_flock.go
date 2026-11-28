//go:build darwin || linux || freebsd || netbsd || openbsd || dragonfly

package state

import (
	"errors"
	"os"
	"syscall"
	"time"

	"github.com/rohanthewiz/serr"
)

// lockPoll is how often a waiting process retries the lock. A holder keeps
// it for the length of one database operation — milliseconds — so a short
// interval gets a waiter in soon after the holder leaves without spinning.
const lockPoll = 15 * time.Millisecond

// lockFile takes an exclusive, advisory, cross-process lock on path, waiting
// up to wait for a holder to let go. It returns the function that releases
// it, or an error wrapping ErrBusy when the wait ran out.
//
// Why flock, and why on a sidecar file:
//
//   - flock belongs to the open file description, and the kernel drops it
//     when the holder exits for any reason. A lock *file* (create-exclusive,
//     delete when done) survives a crash and then locks everyone out until
//     somebody works out which file to remove; flock cannot go stale.
//   - The lock is not taken on the database itself because bytdb replaces
//     that file when it compacts (write a new log, rename it over the old
//     one). A lock on the old inode would then guard nothing, with one
//     process holding the old inode's lock and the next taking the new
//     one's. The sidecar is never replaced, so every process locks the same
//     inode.
//   - Each call opens its own descriptor, so flock also excludes two callers
//     inside one process — fcntl (POSIX) locks are per process and would let
//     them both in.
//
// The wait is a poll of LOCK_NB rather than a blocking LOCK_EX because a
// blocking flock cannot be given a deadline without signals, and a state
// operation that waits for ever is worse than one that reports "busy".
func lockFile(path string, wait time.Duration) (unlock func(), err error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, serr.Wrap(err, "could not open the state lock file", "path", path)
	}
	deadline := time.Now().Add(wait)
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			// Closing the descriptor releases the lock; LOCK_UN first only
			// makes the order explicit. The file is left in place: removing
			// it would let a waiter that already opened it lock an unlinked
			// inode while a newcomer locks a fresh one.
			return func() {
				_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
				_ = f.Close()
			}, nil
		}
		switch {
		case errors.Is(err, syscall.EINTR):
			continue // interrupted by a signal, not refused; ask again at once
		case !errors.Is(err, syscall.EWOULDBLOCK):
			f.Close()
			return nil, serr.Wrap(err, "could not lock the state database", "path", path)
		case !time.Now().Before(deadline):
			f.Close()
			return nil, serr.Wrap(ErrBusy, "waited", wait.String(), "path", path)
		}
		time.Sleep(lockPoll)
	}
}
