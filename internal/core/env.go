// Package core is cfgsync's behaviour with the presentation removed. Every
// operation here returns a plain data structure describing what it found or
// did; the CLI renders those as text and the web app renders the same values
// as HTML.
//
//	cmd/cfgsync  ──text──┐
//	                     ├──▶ core ──▶ manifest / linker / gitx / state
//	internal/web ──HTML──┘
//
// The rule that keeps the two front ends honest: nothing in this package
// prints, and nothing outside it decides what an item's state is.
package core

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/rohanthewiz/cfgsync/internal/linker"
	"github.com/rohanthewiz/cfgsync/internal/manifest"
	"github.com/rohanthewiz/cfgsync/internal/state"
	"github.com/rohanthewiz/serr"
)

// Env is everything an operation needs to know about where it is running.
type Env struct {
	Home          string
	Repo          string
	Machine       string
	MachineSource string // "hostname" or "set with `cfgsync machine`"
	Link          linker.Linker
	Man           *manifest.Manifest
	St            *state.Store // nil when state is unavailable; callers must check

	// IdentityErr is why Machine cannot be trusted: the state database,
	// which is where a name override lives, could not be read. Machine then
	// holds the hostname so there is something to display, but it is a
	// guess — see RequireIdentity, which every operation that acts on the
	// name must call. Nil in the ordinary case, including "state was read
	// and holds no override".
	IdentityErr error

	// Warnings are non-fatal problems met while opening (state unavailable,
	// say). They are collected rather than printed so each front end can
	// show them in its own way.
	Warnings []string
}

// Open resolves the environment. Order of discovery for the repo:
//
//	repoFlag  >  $CFGSYNC_REPO  >  walk up from cwd  >  last used
//
// "Last used" is what lets `cfgsync status` work from any directory: every
// successful Open records the repo it found in the state database. There is
// no built-in default location: a config repo can live anywhere, and
// guessing one would let a stray checkout at the guessed path be operated on
// by surprise. `cfgsync init` and the first command run inside a repo both
// record it, so after that the last-used entry answers from anywhere.
func Open(repoFlag string) (*Env, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, serr.Wrap(err, "could not determine home directory")
	}
	e := &Env{Home: home}

	// State first, since both the repo and the machine name may come from
	// it. Failure is downgraded to a warning so that reading (status, the
	// web app's pages) still works; what it does to the machine's identity
	// is settled below.
	st, stErr := state.Open(state.DefaultPath(home))
	if stErr != nil {
		e.Warnings = append(e.Warnings, "local state unavailable: "+Describe(stErr))
	} else {
		e.St = st
	}

	if e.Repo, err = findRepo(repoFlag, e.St); err != nil {
		e.Close()
		return nil, err
	}
	rememberRepo(e.St, e.Repo)

	// The name. Three outcomes, and the third is the reason IdentityErr
	// exists:
	//
	//	state read, override set    ─▶ the override
	//	state read, nothing set     ─▶ the hostname, and that is the answer
	//	state not read              ─▶ the hostname, as a guess
	//
	// The last two used to be indistinguishable, and apply acted on both
	// alike. On a machine that goes by an override, the guessed name matches
	// no manifest entry (or, worse, another machine's), so every tagged item
	// stops applying and apply removes its link as a leftover.
	e.Machine, e.MachineSource, err = MachineName(e.St)
	switch {
	case stErr != nil:
		e.IdentityErr = stErr
	case err != nil:
		// State opened but the read failed — another process took the lock
		// for the whole wait, or the file went bad in between.
		e.IdentityErr = err
		e.Warnings = append(e.Warnings, "this machine's name could not be read from local state: "+Describe(err))
	}
	if e.IdentityErr != nil {
		e.MachineSource = "hostname; a stored name, if there is one, could not be read"
	}

	e.Link = linker.Linker{Repo: e.Repo, Home: home}
	if e.Man, err = manifest.Load(e.Repo); err != nil {
		e.Close()
		return nil, err
	}
	return e, nil
}

// rememberRepo records the repo for "last used" discovery, and only when it
// differs from what is recorded.
//
// bytdb's file is an append-only log, so storing a value that has not
// changed still appends a record. Open used to do that unconditionally:
// every command, every page of the web app and every refresh of its top bar
// grew the file and — before state took a lock — was a write that could
// land on top of another process's. Reading first costs a session that
// writes nothing, and turns nearly every Open into a pure read.
//
// Best effort throughout: this is a convenience, and a failure here must not
// stop a command that already found its repo.
func rememberRepo(st *state.Store, repo string) {
	if st == nil {
		return
	}
	if last, err := st.Get(state.KeyRepo); err != nil || last == repo {
		return // unreadable just now, or already recorded
	}
	_ = st.Set(state.KeyRepo, repo)
}

// ErrIdentityUnknown is wrapped by the error RequireIdentity returns.
var ErrIdentityUnknown = serr.New("this machine's name is not known")

// RequireIdentity is the gate for everything that acts on which machine
// this is: apply (whose plan is "the items this machine takes"), sync (which
// applies), and registering or claiming a manifest entry under this
// machine's name. It returns nil when the name is known, and otherwise an
// error wrapping ErrIdentityUnknown that says what to do.
//
// Refusing is the whole point. The alternative — carry on under the
// hostname — is right only if the unreadable state held no override, which
// is exactly what cannot be known. Getting it wrong is not a cosmetic
// error: apply would take down the links of every item the guessed name
// does not qualify for, and repoint the ones another item claims instead
// (the git identity is the usual one).
//
// Reading stays allowed. Status and the web app's pages still render, under
// the guessed name and with the warning; they change nothing.
func (e *Env) RequireIdentity() error {
	if e.IdentityErr == nil {
		return nil
	}
	// The cause is given as the root error's own text, not Describe's full
	// rendering: every front end already shows that in full as a warning
	// (Env.Warnings) right beside this message, and it is long.
	return fmt.Errorf("%w: it may be stored in local state, which could not be read (%s), so %q is only its hostname. %s",
		ErrIdentityUnknown, e.IdentityErr.Error(), e.Machine, e.IdentityAdvice())
}

// IdentityAdvice says how to get out of the state RequireIdentity refuses
// in. The two causes need opposite advice — wait, or repair — so they are
// told apart here rather than left to a message that covers both.
func (e *Env) IdentityAdvice() string {
	if errors.Is(e.IdentityErr, state.ErrBusy) {
		return "Another cfgsync was using it; run this again when that one has finished."
	}
	db := e.Link.ShortDst(state.DefaultPath(e.Home))
	return "If the file is damaged, move it aside (" + db + " → " + db + ".broken) and, if this machine goes by a name " +
		"other than its hostname, set that again with `cfgsync machine <name>` before applying. The activity log and " +
		"the web app's preferences start afresh."
}

// Close releases the state database. Safe on a partially opened Env. (The
// store holds nothing open between operations any more, so this is a
// formality kept for the callers that defer it.)
func (e *Env) Close() {
	if e.St != nil {
		e.St.Close()
	}
}

// LogEvent records activity when state is available and is silent otherwise.
func (e *Env) LogEvent(action, detail string) {
	if e.St != nil {
		_ = e.St.Log(action, detail)
	}
}

// ShortDst is an item's destination as displayed: absolute, with $HOME as ~.
func (e *Env) ShortDst(dst string) string {
	return e.Link.ShortDst(e.Link.ExpandDst(dst))
}

func isRepo(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, manifest.FileName))
	return err == nil
}

func findRepo(flagVal string, st *state.Store) (string, error) {
	// Explicit choices must be right; a wrong one is an error, not a cue to
	// fall through and silently operate on some other checkout.
	for _, explicit := range []string{flagVal, os.Getenv("CFGSYNC_REPO")} {
		if explicit == "" {
			continue
		}
		abs, err := filepath.Abs(explicit)
		if err != nil || !isRepo(abs) {
			return "", serr.New("no "+manifest.FileName+" found there", "repo", explicit)
		}
		return abs, nil
	}

	if cwd, err := os.Getwd(); err == nil {
		for dir := cwd; ; dir = filepath.Dir(dir) {
			if isRepo(dir) {
				return dir, nil
			}
			if dir == filepath.Dir(dir) { // reached the filesystem root
				break
			}
		}
	}
	if st != nil {
		if last, _ := st.Get(state.KeyRepo); last != "" && isRepo(last) {
			return last, nil
		}
	}
	return "", serr.New("could not find a config repo (a directory holding " + manifest.FileName + "); " +
		"run from inside one, pass --repo, or create one with `cfgsync init`")
}

// MachineName is the stored override if there is one, else the short
// hostname. The part after the first dot is dropped because it changes with
// the network ("MacBook-Air.local" vs "MacBook-Air.lan"), while the manifest
// needs a name that stays put.
//
// err is non-nil when the override could not be read. The hostname is still
// returned, for display, but the caller must not treat it as the answer:
// "no override" and "could not find out" are different, and only the first
// makes the hostname this machine's name (see Env.IdentityErr). A nil st
// returns no error — the caller already holds the reason there is no store.
func MachineName(st *state.Store) (name, source string, err error) {
	if st != nil {
		var n string
		if n, err = st.Get(state.KeyMachine); n != "" {
			return n, "set with `cfgsync machine`", nil
		}
	}
	host, hostErr := os.Hostname()
	if hostErr != nil || host == "" {
		return "unknown", "hostname unavailable", err
	}
	short, _, _ := strings.Cut(host, ".")
	return short, "hostname", err
}
