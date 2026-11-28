package manifest

import "strings"

// Starter is the manifest `cfgsync init` writes into a new config repo:
// this machine registered under its name and tags, and the item syntax
// explained in comments, with commented-out examples to copy from. Nothing
// is linked until an item is uncommented or added (by hand or with
// `cfgsync adopt`), so running apply on a fresh repo is harmless.
//
// It is built from the same quoting helpers the editor uses, so a machine
// name that is not a bare TOML key ("Jo's laptop") comes out quoted and the
// result always parses — Init checks that before writing it.
func Starter(machine string, tags []string) []byte {
	if tags == nil {
		tags = []string{}
	}
	var b strings.Builder
	b.WriteString(`# cfgsync manifest — what this repo holds and which machines consume which
# parts. Read by cfgsync (https://github.com/rohanthewiz/cfgsync).
#
#   cfgsync status     what is linked, drifted, missing or skipped here
#   cfgsync apply      create/repair the links this machine should have
#   cfgsync adopt F    move a live file into the repo and link it back
#   cfgsync sync       commit, pull, apply, push
#
# ── Machines ────────────────────────────────────────────────────────────
# A machine is matched by its short hostname (` + "`hostname -s`" + `), or by the
# name set with ` + "`cfgsync machine <name>`" + `. Tags are free-form labels;
# items opt in to them below. A machine that is not listed here has no
# tags, so it receives only the untagged items.
#
# Register another machine by running, on that machine:
#   cfgsync machine --tags work,mac

`)
	b.WriteString(machineHeader(machine) + "\n")
	b.WriteString("tags = " + tomlList(tags) + "\n")
	b.WriteString(`
# ── Items ───────────────────────────────────────────────────────────────
# src     path inside this repo (file or directory)
# dst     where it is linked on the machine; ~ expands to $HOME
# tags    the machine must carry ALL of these (omit = every machine)
# only    restrict to these machine names
# except  never on these machine names
#
# When two applicable items share a dst, the more specific one wins:
# ` + "`only`" + ` beats ` + "`tags`" + ` beats neither. A tie is an error.
#
# The easiest way to add an item is ` + "`cfgsync adopt ~/.zshrc`" + `, which moves
# the file in, links it back and writes the entry. Or by hand:
#
# [[item]]
# src = "zsh/.zshrc"
# dst = "~/.zshrc"
#
# [[item]]
# src = "git/identity-work"
# dst = "~/.config/git/identity"
# tags = ["work"]
`)
	return []byte(b.String())
}
