package main

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/rohanthewiz/cfgsync/internal/core"
	"github.com/rohanthewiz/serr"
)

// cmdMachine shows or sets the name this machine uses to find itself in the
// manifest. The override exists because hostnames are not always usable as
// identities: corporate ones get reassigned, and two laptops can both be
// "MacBook-Pro". It is stored locally (not in the repo) since it is a fact
// about this machine alone.
func cmdMachine(args []string) error {
	fs, repoFlag := newFlagSet("machine")
	clear := fs.Bool("clear", false, "forget the override and go back to the hostname")
	tags := fs.String("tags", "", "register this machine in cfgsync.toml with these comma-separated `tags` (or replace its tags)")
	claim := fs.String("claim", "", "rename the manifest `entry` (a placeholder such as workmac) to this machine's name")
	if err := fs.Parse(flagsFirst(args, "clear")); err != nil {
		return err
	}
	e, err := setup(*repoFlag)
	if err != nil {
		return err
	}
	defer e.Close()

	if *clear || fs.NArg() > 0 {
		if err := core.SetMachineName(e, fs.Arg(0)); err != nil { // "" clears
			return err
		}
	}

	// --claim and --tags edit the manifest, which is how a machine gets onto
	// cfgsync without anyone hand-writing TOML on it. They run after a name
	// change above, so `cfgsync machine laptop --tags x` registers "laptop".
	//
	// --claim exists for entries written before the machine's real name was
	// known: [machines.workmac] was added from another machine as a stand-in.
	// Renaming it, rather than adding a second entry, keeps its tags and
	// every only/except that already refers to it.
	//
	// Both write this machine's name into the shared manifest, so both need
	// the name to be known and not the hostname standing in for a stored
	// name that could not be read. (Setting the name, above, needs no such
	// check: it is how the name becomes known.)
	if *claim != "" || *tags != "" {
		if err := e.RequireIdentity(); err != nil {
			return err
		}
	}
	if *claim != "" {
		if *claim == e.Machine {
			return serr.New("this machine already goes by that name; nothing to claim", "entry", *claim)
		}
		if err := core.RenameMachine(e, *claim, e.Machine); err != nil {
			return err
		}
		fmt.Printf("renamed manifest entry %q to %q\n", *claim, e.Machine)
	}
	if *tags != "" {
		list := core.SplitList(*tags)
		if _, exists := e.Man.Machines[e.Machine]; exists {
			err = core.SetMachineTags(e, e.Machine, list)
		} else {
			err = core.AddMachine(e, e.Machine, list)
		}
		if err != nil {
			return err
		}
	}
	if *claim != "" || *tags != "" {
		fmt.Println("cfgsync.toml updated — `cfgsync apply` to link, `cfgsync sync` to publish")
	}

	fmt.Printf("machine  %s  (%s)\n", e.Machine, e.MachineSource)
	if m, ok := e.Man.Machines[e.Machine]; ok {
		fmt.Printf("tags     %s\n", strings.Join(m.Tags, ", "))
	} else {
		fmt.Println("tags     (none — not listed in cfgsync.toml)")
	}

	names := make([]string, 0, len(e.Man.Machines))
	for n := range e.Man.Machines {
		names = append(names, n)
	}
	sort.Strings(names)
	fmt.Printf("known    %s\n", strings.Join(names, ", "))
	printFleet(core.Fleet(e))
	return nil
}

// printFleet lists every machine's last heartbeat, one line each, as this
// clone last pulled them:
//
//	fleet    MacBook-Air   2 h ago      abc1234, current            12 ok
//	         workmac       no heartbeat yet
//
// A machine reporting without a manifest entry is marked, with its
// hostname: that is the name to give `--claim` on it, or to register.
func printFleet(fleet []core.FleetMachine) {
	now := time.Now()
	for i, f := range fleet {
		label := "         "
		if i == 0 {
			label = "fleet    "
		}
		var line string
		switch {
		case f.Err != "":
			line = "heartbeat unreadable: " + f.Err
		case f.Beat == nil:
			line = "no heartbeat yet"
		default:
			ok, attention := f.Beat.Counts()
			when := core.Ago(f.Beat.Synced)
			if f.Stale(now) {
				when += " (stale)"
			}
			line = fmt.Sprintf("%-20s %-50s %d ok", when, f.BuildNote(), ok)
			if attention > 0 {
				line += fmt.Sprintf(", %d need attention", attention)
			}
			if !f.InManifest {
				line += fmt.Sprintf("  [not in manifest; hostname %s]", f.Beat.Hostname)
			}
		}
		name := f.Name
		if f.This {
			name += "*"
		}
		fmt.Printf("%s%-14s %s\n", label, name, line)
	}
	if len(fleet) > 0 {
		fmt.Println("         (* this machine; as of the last pull)")
	}
}
