package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/rohanthewiz/cfgsync/internal/core"
	"github.com/rohanthewiz/serr"
)

// cmdAdopt brings a file that currently lives only on this machine under
// the repo's management. The steps and their ordering are in core.Adopt.
func cmdAdopt(args []string) error {
	fs, repoFlag := newFlagSet("adopt")
	as := fs.String("as", "", "repo-relative `path` to store the file at (default: derived from its location)")
	tags := fs.String("tags", "", "comma-separated `tags` a machine needs to receive this item")
	only := fs.String("only", "", "comma-separated `machines` to restrict this item to")
	dry := fs.Bool("dry-run", false, "show the plan, touch nothing")
	// The stdlib flag package stops at the first positional argument, so
	// `adopt <path> --tags x` would silently ignore --tags. Hoisting the
	// path to the end keeps the natural word order working.
	if err := fs.Parse(flagsFirst(args, "dry-run")); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return serr.New("adopt takes exactly one path; see `cfgsync help`")
	}
	e, err := setup(*repoFlag)
	if err != nil {
		return err
	}
	defer e.Close()

	// All validation happens in PlanAdopt, before anything moves, so the
	// plan printed below is exactly what Adopt will then carry out.
	plan, err := core.PlanAdopt(e, fs.Arg(0), *as, splitList(*tags), splitList(*only))
	if err != nil {
		return err
	}
	fmt.Printf("adopt  %s\n   as  %s\n", plan.Item.Dst, plan.Item.Src)
	if len(plan.Item.Tags) > 0 {
		fmt.Printf(" tags  %s\n", strings.Join(plan.Item.Tags, ", "))
	}
	if len(plan.Item.Only) > 0 {
		fmt.Printf(" only  %s\n", strings.Join(plan.Item.Only, ", "))
	}
	if *dry {
		fmt.Println("(dry run — nothing was written)")
		return nil
	}
	if err := core.Adopt(e, plan); err != nil {
		return err
	}
	fmt.Println("done — review with `git status`, publish with `cfgsync sync`")
	return nil
}

// flagsFirst reorders args so flags precede positionals, because the stdlib
// flag package stops parsing at the first positional. A token after a
// value-taking flag is that flag's value, not a positional, so the caller
// names its boolean flags — the ones that take no value — and every other
// flag is assumed to consume the token that follows it.
func flagsFirst(args []string, boolFlags ...string) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case !strings.HasPrefix(a, "-") || a == "-":
			pos = append(pos, a)
		case strings.Contains(a, "=") || slices.Contains(boolFlags, strings.TrimLeft(a, "-")):
			flags = append(flags, a)
		default:
			flags = append(flags, a)
			if i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
		}
	}
	return append(flags, pos...)
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
