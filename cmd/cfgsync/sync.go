package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/rohanthewiz/cfgsync/internal/core"
	"github.com/rohanthewiz/serr"
)

// cmdSync is the whole round trip in one step:
//
//	local edits ──stage──▶ secrets check ──commit──▶ pull --rebase ──▶ apply ──▶ heartbeat ──▶ push
//
// It refuses to start on a repo stopped mid-rebase (or mid-merge, or with a
// detached HEAD), and a pull that meets a conflict has its rebase aborted
// unless --keep-conflict is given; core.SyncBlockers and core's pullFailed
// say why.
//
// The steps, their order, and the reasons for it live in core.Sync, which
// the web app's sync page runs too. This command only renders its progress
// as text and supplies the one interactive step: the y/N before committing.
func cmdSync(args []string) error {
	fs, repoFlag := newFlagSet("sync")
	msg := fs.String("m", "", "commit `message` for local edits (default: names this machine and date)")
	yes := fs.Bool("y", false, "commit local edits without asking")
	allowSecrets := fs.Bool("allow-secrets", false, "commit and push even if the secrets check finds something")
	keepConflict := fs.Bool("keep-conflict", false, "if the pull meets a conflict, leave the rebase stopped for resolving in place (default: abort it)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	e, err := setup(*repoFlag)
	if err != nil {
		return err
	}
	defer e.Close()

	hooks := core.SyncHooks{
		// Committing and pushing everything in the tree is outward-facing,
		// and this repo has held credentials-adjacent files before. Show
		// the list and ask, unless told not to.
		Confirm: func(dirty []string) bool {
			fmt.Println("uncommitted changes:")
			for _, line := range dirty {
				fmt.Println("  " + line)
			}
			return *yes || confirm("commit all of the above?")
		},
		Phase: func(p core.SyncPhase, s core.PhaseState, note string) {
			switch {
			case p == core.PhasePull && s == core.PhaseSkipped:
				fmt.Println(note)
			case p == core.PhaseApply && s == core.PhaseRunning:
				fmt.Println()
			case p == core.PhaseHeartbeat && (s == core.PhaseDone || s == core.PhaseFailed):
				// Unchanged (skipped) is the usual case and says nothing
				// worth a line; a written or failed heartbeat does.
				fmt.Println("heartbeat: " + note)
			case p == core.PhasePush && s == core.PhaseRunning:
				fmt.Println()
			}
		},
		Secrets: printSecretHits,
		Applied: func(r *core.ApplyReport) { printApply(r, false) },
	}
	res, err := core.Sync(e, core.SyncOptions{Message: *msg, AllowSecrets: *allowSecrets, KeepConflict: *keepConflict}, hooks)
	if errors.Is(err, core.ErrSyncDeclined) {
		return serr.New("stopped; commit or stash by hand, or re-run with -y")
	}
	if err != nil {
		return err
	}
	// "synced" is a claim that this machine and the remote now agree. A
	// branch with no upstream reached no remote, so say what did happen;
	// the exit status stays 0, since nothing failed.
	if res.NoUpstream {
		fmt.Printf("\ndone locally — branch %s has no upstream, so nothing was pulled or pushed\n", res.Branch)
		fmt.Printf("to publish: git push -u origin %s\n", res.Branch)
		return nil
	}
	fmt.Println("\nsynced")
	return nil
}

// printSecretHits reports a secrets-check hit. core.Sync decides whether
// the sync continues (only with --allow-secrets); this says why, and what
// to do about it.
func printSecretHits(unpushed bool, hits []core.SecretHit, allowed bool) {
	fmt.Println("\npossible secrets in what would be published:")
	for _, h := range hits {
		where := h.File
		if h.Line > 0 {
			where += ":" + strconv.Itoa(h.Line)
		}
		fmt.Printf("  %-14s  %s  [%s]\n", h.Source, where, h.Rule)
		if h.Excerpt != "" {
			fmt.Println("                  " + h.Excerpt)
		}
	}
	if allowed {
		fmt.Println("continuing: --allow-secrets")
		return
	}
	fmt.Println()
	if unpushed {
		fmt.Println("These are in commits not pushed yet. Removing the line in a new commit is not")
		fmt.Println("enough — the old commit is still pushed. Amend or rebase it out.")
	} else {
		fmt.Println("Nothing was committed; the changes are staged. Remove the secret (or")
		fmt.Println("`git restore --staged <file>` and ignore the file), then sync again.")
	}
	fmt.Printf("False positive? Put %q on that line, or re-run with --allow-secrets.\n", core.AllowMarker)
}

// confirm asks a yes/no question on the terminal, defaulting to no. A closed
// or non-interactive stdin reads as no, so an unattended run (launchd, cron)
// never commits without the explicit -y.
func confirm(question string) bool {
	fmt.Print(question + " [y/N] ")
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true
	}
	return false
}
