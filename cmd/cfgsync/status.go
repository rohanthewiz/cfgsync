package main

import (
	"fmt"
	"strings"

	"github.com/rohanthewiz/cfgsync/internal/core"
	"github.com/rohanthewiz/cfgsync/internal/gitx"
	"github.com/rohanthewiz/cfgsync/internal/state"
)

// cmdStatus answers three questions in order: who am I, is the repo current,
// and is each item where it should be.
func cmdStatus(args []string) error {
	fs, repoFlag := newFlagSet("status")
	verbose := fs.Bool("v", false, "also list repo files that no item links anywhere")
	offline := fs.Bool("offline", false, "do not contact the remote")
	if err := fs.Parse(args); err != nil {
		return err
	}
	e, err := setup(*repoFlag)
	if err != nil {
		return err
	}
	defer e.Close()

	r, err := core.Status(e, !*offline)
	if err != nil {
		return err
	}

	// ── who am I ──
	tags := "(none)"
	if len(r.Tags) > 0 {
		tags = strings.Join(r.Tags, ", ")
	}
	fmt.Printf("machine  %s  (%s)\n", r.Machine, r.MachineSource)
	fmt.Printf("tags     %s\n", tags)

	// ── is the repo current ──
	fmt.Printf("repo     %s  [%s]  %s\n", r.RepoShort, r.Git.Branch, describeGit(r.Git, r.Offline))
	printEvent := func(ev *state.Event) {
		if ev != nil {
			fmt.Printf("last %-5s %s  %s\n", ev.Action, ev.At.Local().Format("2006-01-02 15:04"), ev.Detail)
		}
	}
	printEvent(r.LastApply)
	printEvent(r.LastSync)
	fmt.Println()

	// ── is each item in place ──
	for _, it := range r.Items {
		note := it.Item.Src
		switch it.Kind {
		case core.KindOK:
		case core.KindSkipped:
			note += "  (skipped: " + it.Reason + ")"
		case core.KindLeftover:
			// Linked here once, not wanted now; apply will remove it.
			note += "  (still linked, but " + it.Reason + ")"
		case core.KindWrongLink:
			note += "  (link points to " + it.Target + ")"
		default:
			note += "  (" + it.State.String() + ")"
		}
		fmt.Printf("  %s  %-40s %s\n", it.Kind.Marker(), it.Dst, note)
	}
	// Orphans have no item to list them under: their [[item]] is gone. Same
	// marker as a leftover, since apply treats them alike.
	for _, o := range r.Orphans {
		fmt.Printf("  %s  %-40s %s  (still linked, but %s)\n", core.KindLeftover.Marker(), o.Dst, o.Src, core.OrphanReason)
	}

	fmt.Println()
	switch {
	case e.IdentityErr != nil:
		// The rows above are under the hostname, a guess, and apply refuses
		// until the name is known; a count and "cfgsync apply" would point
		// at a command that will not run. The warning at the top says why.
		fmt.Println("which links need attention is not known: this machine's name could not be read (see the warning above)")
	case r.Pending > 0:
		// "link(s)", not "item(s)": the count includes orphaned links,
		// which have no item.
		fmt.Printf("%d link(s) need attention — `cfgsync apply --dry-run` to preview, `cfgsync apply` to fix\n", r.Pending)
	default:
		fmt.Println("all links in place")
	}
	if !r.Known {
		// The likeliest reason for a surprising status on a new machine,
		// so spell out the fix rather than just the fact.
		fmt.Printf("\nnote: %q is not in cfgsync.toml, so only untagged items apply. To describe it:\n\n"+
			"  [machines.%s]\n  tags = [\"...\"]\n\n"+
			"or, if it already has an entry under another name: cfgsync machine <name>\n", r.Machine, r.Machine)
	}
	if other := core.NameClash(e, r.Machine); other != nil {
		fmt.Printf("\nnote: %s\n", core.NameTakenError(r.Machine, other))
	}

	if *verbose {
		groups, err := core.Unlinked(e)
		if err != nil {
			return err
		}
		fmt.Println("\nrecorded in the repo but not linked by any item:")
		for _, g := range groups {
			if strings.HasSuffix(g.Name, "/") {
				fmt.Printf("  %-24s %d file(s)\n", g.Name, len(g.Files))
			} else {
				fmt.Printf("  %s\n", g.Name)
			}
		}
	}
	return nil
}

func describeGit(info gitx.Info, offline bool) string {
	s := core.GitSummary(info)
	if info.HasUpstream && !info.Fetched {
		// Be honest that "up to date" is only as fresh as the last fetch.
		if offline {
			s += "  (as of last fetch)"
		} else {
			s += "  (remote unreachable; as of last fetch)"
		}
	}
	if len(info.Dirty) > 0 || info.Ahead > 0 || info.Behind > 0 {
		s += "  — `cfgsync sync`"
	}
	return s
}
