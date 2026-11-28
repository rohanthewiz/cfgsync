package core

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"sync"

	"github.com/rohanthewiz/cfgsync/internal/state"
)

// Machine IDs: telling machines apart when their names agree.
//
// A machine is known by its name — the short hostname, or a name set with
// `cfgsync machine`. Hostnames collide more than one would hope: two
// MacBook Airs both answer `MacBook-Air`. Two machines under one name share
// a manifest entry without anyone deciding they should, and both write
// machines/<name>.json, so each sync overwrites the other's heartbeat (or
// conflicts on it). Nothing about the name itself can reveal the collision,
// so each heartbeat also carries an ID that belongs to the machine:
//
//	heartbeat machines/X.json says id A ── this machine is id B ──▶ another
//	                                                                machine
//	                                                                is X too
//
// Where the ID comes from, best first:
//
//	platform identifier (macOS hardware UUID, Linux /etc/machine-id)
//	    hashed, so the repo never holds the identifier itself; stable across
//	    a reset of cfgsync's state, so a machine that lost its state is not
//	    mistaken for a stranger
//	random, kept in local state
//	    where the platform offers nothing; lost with the state, which can
//	    then read as a clash with the machine's own old heartbeat (the
//	    messages say how to tell)
//	none
//	    state unavailable as well; every check below treats "no ID" as
//	    "cannot tell" and stays silent, never as a clash

// platformID is readPlatformID, read once per process. A variable so tests
// can stand in for two machines inside one process.
var platformID = sync.OnceValue(readPlatformID)

// MachineID is this machine's ID as recorded in heartbeats: 16 hex
// characters, or "" when none can be had.
func (e *Env) MachineID() string {
	if raw := platformID(); raw != "" {
		// A fixed prefix keeps this hash specific to cfgsync, so the value
		// in the repo cannot be matched against the same identifier hashed
		// by some other tool.
		sum := sha256.Sum256([]byte("cfgsync machine id\x00" + raw))
		return hex.EncodeToString(sum[:8])
	}
	if e.St == nil {
		return ""
	}
	if id, err := e.St.Get(state.KeyMachineID); err != nil || id != "" {
		return id // the stored ID, or "" when state could not be read
	}
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return ""
	}
	id := hex.EncodeToString(b[:])
	if err := e.St.Set(state.KeyMachineID, id); err != nil {
		return "" // an ID that is not kept would change on every run
	}
	return id
}
