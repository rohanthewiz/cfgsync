// Package state is cfgsync's per-machine memory: the facts that belong to
// this machine rather than to the shared repo, kept in an embedded bytdb
// database outside the checkout.
//
// What lives here, and why not in cfgsync.toml:
//
//	settings.machine  a name override for this machine. The manifest says
//	                  what "workmac" consumes; only the machine itself can
//	                  say "I am workmac".
//	settings.repo     where the checkout is, so the CLI works from any
//	                  directory after its first run inside the repo.
//	events            a log of applies/adopts/syncs, so status can answer
//	                  "when did this machine last sync?".
//	jobs              transcripts of syncs run from the web app, so a run
//	                  that failed can still be read after the tab is closed.
//	links             the links apply has put in place here (dst → src), so
//	                  a link whose item has since left the manifest can
//	                  still be recognised as cfgsync's and removed.
//	settings.ui.*     the web app's preferences (theme, auto-fetch, …).
//
// # When state is unavailable
//
// The log, the job transcripts and the preferences are aids: a caller that
// cannot read them carries on without. settings.machine is not. It decides
// which manifest entry this machine is, and therefore which links apply
// creates and which it removes — so a caller that cannot read it must not
// substitute the hostname and proceed as if nothing were set (core.Env's
// RequireIdentity is where that is enforced). Open failing and a later read
// failing are the same condition from that point of view.
//
// # More than one cfgsync at a time
//
// bytdb is one-process-per-file: opening loads the log into memory and
// remembers where the file ended, and it takes no lock of its own. Two
// processes with the file open therefore each believe they own it:
//
//	cfgsync serve  : open (sees name = A)  ..............  write ──▶ lands at
//	cfgsync machine:      open ─▶ set name = B ─▶ close             its own
//	                                                               stale offset
//
// The later write goes where the first process thinks the file ends, over
// the other's record: name = B is gone, or the log is left with a record
// cut in half, which bytdb then refuses to open at all.
//
// So the file is never held open. Every Store method is one session:
//
//	lock sidecar ─▶ open bytdb ─▶ one read or write ─▶ close ─▶ unlock
//
// and each session starts from the file as the last one left it. The lock
// (lock_flock.go) is held for milliseconds and never across anything else a
// command does — a pull, a fetch, a y/N prompt — which is the reason for
// opening per operation rather than per command: a lock held for the life of
// a `cfgsync sync` waiting at its prompt would make state "unavailable" to
// the web app for as long as the prompt sat there. The price is replaying
// the log on each operation: measured on a file the size of a real one
// (15 KB), about 0.4 ms for a read and 3 ms for a write, most of the latter
// being the fsync a write costs anyway. A page of the web app makes a
// handful of reads.
package state

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	_ "github.com/rohanthewiz/bytdb/stdlib" // registers the "bytdb" database/sql driver
	"github.com/rohanthewiz/serr"
)

// Setting keys.
const (
	KeyMachine = "machine"
	KeyRepo    = "repo"
	// KeyMachineID is this machine's random ID, for platforms that offer no
	// stable identifier of their own (see core.MachineID).
	KeyMachineID = "machine_id"
	// KeyUIToken is the access token for `cfgsync serve`. Persisted so the
	// browser's cookie (and a bookmark) keeps working across restarts.
	KeyUIToken = "ui_token"
)

// ErrBusy means the state database stayed locked by another cfgsync for the
// whole of lockWait. It is a temporary condition, unlike a file that cannot
// be read, and callers word their advice accordingly ("try again" rather
// than "repair it").
//
// A plain error, not a serr one, so that errors.Is finds it however many
// times it is wrapped on the way up: serr.Wrap flattens a wrapped SErr into
// a new value, which loses the identity of a serr sentinel but keeps the
// plain error at the bottom of the chain.
var ErrBusy = errors.New("another cfgsync is using the state database")

// lockWait is how long a session waits for another process's session to
// end. Sessions last milliseconds, so in practice the wait is over almost
// at once; the bound is for the case that should not happen (a process
// stopped in a debugger mid-session, say), where reporting "busy" beats
// hanging. A variable so tests can shorten it.
var lockWait = 3 * time.Second

// Store is a handle on the state database. It holds no open file and no
// lock between calls — see the package doc — so it costs nothing to keep
// for the length of a command, and it always reads what is on disk now,
// including what another cfgsync wrote a moment ago.
type Store struct {
	path string

	// mu serialises this Store's own sessions. The file lock would do it
	// too (each session locks a fresh descriptor), but only by polling;
	// the mutex also guards ready.
	mu sync.Mutex
	// ready records that this Store has seen the schema in place, so only
	// its first session runs the DDL. Tables are never dropped, so once
	// true it stays true whatever other processes do.
	ready bool
}

// schema is the whole of the migration machinery three small tables need:
// IF NOT EXISTS makes each statement idempotent.
var schema = []string{
	`CREATE TABLE IF NOT EXISTS settings (key text PRIMARY KEY, value text NOT NULL)`,
	`CREATE TABLE IF NOT EXISTS events (
		id     serial PRIMARY KEY,
		at     timestamp NOT NULL,
		action text NOT NULL,
		detail text NOT NULL)`,
	// jobs: one row per long-running operation started from the web app
	// (a sync), with its whole transcript. See jobs.go.
	`CREATE TABLE IF NOT EXISTS jobs (
		key      text PRIMARY KEY,
		kind     text NOT NULL,
		started  timestamp NOT NULL,
		finished timestamp NOT NULL,
		status   text NOT NULL,
		summary  text NOT NULL,
		output   text NOT NULL)`,
	// links: one row per link cfgsync has in place on this machine, keyed
	// by the absolute destination; src is repo-relative. See links.go.
	`CREATE TABLE IF NOT EXISTS links (dst text PRIMARY KEY, src text NOT NULL)`,
}

// Dir is cfgsync's own per-machine directory. Everything cfgsync keeps on a
// machine — the state database, the editor's backups, the Monaco cache —
// lives under it, and nothing else does:
//
//	~/.config/cfgsync/
//	    cfgsync.bytdb        state (this package), plus its .lock sidecar
//	    backups/<stamp>/…    the file editor's previous versions
//	    monaco/<version>/…   the editor's locally served Monaco
//
// A directory of its own matters because bytdb's file is a write-ahead log
// that gets compacted and replaced: it should not share a directory with
// symlinked config, which is what most of ~/.config holds. $XDG_CONFIG_HOME
// is deliberately not consulted: the location is printed in help text and
// docs, and one fixed answer is easier to find than one that depends on the
// environment of whichever shell started cfgsync.
func Dir(home string) string {
	return filepath.Join(home, ".config", "cfgsync")
}

// DefaultPath is the state database's location under Dir.
func DefaultPath(home string) string {
	return filepath.Join(Dir(home), "cfgsync.bytdb")
}

// BackupsDir is where the file editor keeps the versions it replaces.
func BackupsDir(home string) string {
	return filepath.Join(Dir(home), "backups")
}

// Open readies the state database at path, creating it and its schema if
// needed, and returns a handle on it.
//
// It runs one session before returning, for two reasons. The schema must
// exist before the first real operation. And a database that cannot be used
// — unreadable, corrupt, locked for the whole wait — should be reported
// here, where callers handle "state unavailable" once, rather than by
// whichever operation happens to come first.
func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, serr.Wrap(err, "could not create state directory", "path", path)
	}
	s := &Store{path: path}
	if err := s.session(func(*sql.DB) error { return nil }); err != nil {
		return nil, err
	}
	return s, nil
}

// session runs fn against the database with the cross-process lock held:
//
//	lock ─▶ sql.Open ─▶ (schema, first time) ─▶ fn ─▶ db.Close ─▶ unlock
//
// The order of the two releases matters. Close is what flushes bytdb's log,
// so it must finish before the lock is given up; the defers below are
// registered unlock-first so that they run close-first.
//
// Closing really does close the file: bytdb's driver shares one engine per
// path among the handles open in a process and closes it when the last one
// goes, and since sessions never overlap this handle is always the last.
// That is what guarantees the next session — here or in another process —
// replays the file instead of trusting memory.
//
// A failure to close is reported when fn itself succeeded, since for a
// write it may mean the write did not reach the disk.
func (s *Store) session(fn func(db *sql.DB) error) (err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	unlock, err := lockFile(s.path+".lock", lockWait)
	if err != nil {
		return err
	}
	defer unlock()

	db, err := sql.Open("bytdb", s.path)
	if err != nil {
		return serr.Wrap(err, "could not open state database", "path", s.path)
	}
	defer func() {
		if cerr := db.Close(); cerr != nil && err == nil {
			err = serr.Wrap(cerr, "could not close state database", "path", s.path)
		}
	}()

	// sql.Open is lazy; the first statement is what opens the file, so an
	// unreadable or corrupt database surfaces from the DDL on a new Store
	// and from fn afterwards.
	if !s.ready {
		for _, ddl := range schema {
			if _, err := db.Exec(ddl); err != nil {
				return serr.Wrap(err, "could not prepare state schema", "path", s.path)
			}
		}
		s.ready = true
	}
	return fn(db)
}

// wrap is serr.Wrap for the "return the Exec error, if any" shape. serr.Wrap
// prints a diagnostic when handed a nil error, so the nil case is filtered
// here instead of at every call site.
func wrap(err error, fields ...string) error {
	if err == nil {
		return nil
	}
	return serr.Wrap(err, fields...)
}

// Close is kept so callers can go on treating a Store as something they
// release. There is nothing to release: every operation closed the file and
// dropped the lock before it returned.
func (s *Store) Close() error { return nil }

// Get returns a setting, or "" when it has never been set.
func (s *Store) Get(key string) (string, error) {
	var v string
	err := s.session(func(db *sql.DB) error {
		err := db.QueryRow(`SELECT value FROM settings WHERE key = $1`, key).Scan(&v)
		if errors.Is(err, sql.ErrNoRows) {
			return nil // unset is an answer, not a failure
		}
		return err
	})
	if err != nil {
		return "", serr.Wrap(err, "could not read setting", "key", key)
	}
	return v, nil
}

// Set stores a setting, replacing any previous value.
func (s *Store) Set(key, value string) error {
	err := s.session(func(db *sql.DB) error {
		_, err := db.Exec(`INSERT INTO settings (key, value) VALUES ($1, $2)
			ON CONFLICT (key) DO UPDATE SET value = excluded.value`, key, value)
		return err
	})
	return wrap(err, "could not store setting", "key", key)
}

// Delete removes a setting.
func (s *Store) Delete(key string) error {
	err := s.session(func(db *sql.DB) error {
		_, err := db.Exec(`DELETE FROM settings WHERE key = $1`, key)
		return err
	})
	return wrap(err, "could not delete setting", "key", key)
}

// Event is one row of the activity log.
type Event struct {
	At     time.Time
	Action string // "apply", "adopt", "sync"
	Detail string
}

// Log appends an event.
func (s *Store) Log(action, detail string) error {
	err := s.session(func(db *sql.DB) error {
		_, err := db.Exec(`INSERT INTO events (at, action, detail) VALUES ($1, $2, $3)`,
			time.Now().UTC(), action, detail)
		return err
	})
	return wrap(err, "could not record event", "action", action)
}

// Last returns the most recent event for an action, or nil if there is none.
func (s *Store) Last(action string) (*Event, error) {
	ev := Event{Action: action}
	found := true
	err := s.session(func(db *sql.DB) error {
		err := db.QueryRow(`SELECT at, detail FROM events WHERE action = $1 ORDER BY id DESC LIMIT 1`,
			action).Scan(&ev.At, &ev.Detail)
		if errors.Is(err, sql.ErrNoRows) {
			found = false
			return nil
		}
		return err
	})
	if err != nil {
		return nil, serr.Wrap(err, "could not read event log", "action", action)
	}
	if !found {
		return nil, nil
	}
	return &ev, nil
}

// Events returns the most recent events, newest first.
func (s *Store) Events(limit int) ([]Event, error) {
	var out []Event
	// The rows are read to the end inside the session: a cursor cannot
	// outlive the database handle it came from.
	err := s.session(func(db *sql.DB) error {
		rows, err := db.Query(`SELECT at, action, detail FROM events ORDER BY id DESC LIMIT $1`, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var ev Event
			if err := rows.Scan(&ev.At, &ev.Action, &ev.Detail); err != nil {
				return err
			}
			out = append(out, ev)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, serr.Wrap(err, "could not read event log")
	}
	return out, nil
}
