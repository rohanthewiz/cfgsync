package main

import (
	"fmt"
	"path/filepath"

	"github.com/rohanthewiz/cfgsync/internal/core"
)

func cmdApply(args []string) error {
	fs, repoFlag := newFlagSet("apply")
	dry := fs.Bool("dry-run", false, "report what would change, touch nothing")
	if err := fs.Parse(args); err != nil {
		return err
	}
	e, err := setup(*repoFlag)
	if err != nil {
		return err
	}
	defer e.Close()
	return applyLinks(e, *dry)
}

// applyLinks runs core.Apply and prints its report.
func applyLinks(e *core.Env, dry bool) error {
	r, err := core.Apply(e, dry)
	if err != nil {
		return err
	}
	return printApply(r, dry)
}

// printApply renders an apply report. Shared with sync, whose apply step
// core.Sync runs and hands over through its Applied hook. The error it
// returns is for applyLinks; sync reports failures through core.Sync.
func printApply(r *core.ApplyReport, dry bool) error {
	if dry {
		fmt.Println("dry run — nothing will be written")
	}
	fmt.Printf("machine: %s   repo: %s\n\n", r.Machine, r.RepoShort)

	for _, s := range r.Steps {
		switch s.Action {
		case core.ActSkip:
			// status lists skips with reasons; apply stays terse
		case core.ActNone:
			fmt.Printf("  ok  %s\n", s.Dst)
		case core.ActLink:
			fmt.Printf("  +   %-40s new link\n", s.Dst)
		case core.ActRepoint:
			fmt.Printf("  ~>  %-40s repoint (was: %s)\n", s.Dst, s.Target)
		case core.ActBackup:
			fmt.Printf("  ->  %-40s existing file backed up to %s\n", s.Dst, filepath.Base(s.Backup))
		case core.ActPrune:
			fmt.Printf("  x   %-40s remove link (%s)\n", s.Dst, s.Reason)
		case core.ActFailed:
			fmt.Printf("  !!  %-40s %s\n", s.Dst, core.Describe(s.Err))
		}
	}

	fmt.Println("\n" + r.Summary())
	if dry {
		fmt.Println("(dry run — nothing was written)")
	}
	if r.Failed > 0 {
		return fmt.Errorf("%d item(s) could not be applied", r.Failed)
	}
	return nil
}
