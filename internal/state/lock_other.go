//go:build !(darwin || linux || freebsd || netbsd || openbsd || dragonfly)

package state

import "time"

// lockFile is the cross-process lock described in lock_flock.go. Where there
// is no flock (Windows; Solaris and AIX, whose syscall packages lack it) it
// does nothing, so two cfgsync processes there can still overwrite each
// other's state — the hazard the lock removes elsewhere.
//
// It is a no-op rather than an untested LockFileEx because a lock that
// wrongly refuses is worse than none: state that cannot be read stops apply
// and sync (core.Env.RequireIdentity), so a faulty lock would disable the
// tool on a platform it has never been run on.
func lockFile(path string, wait time.Duration) (unlock func(), err error) {
	return func() {}, nil
}
