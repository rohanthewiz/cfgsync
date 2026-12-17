package main

import (
	"fmt"
	"strings"

	"github.com/rohanthewiz/cfgsync/internal/core"
)

// cmdDoctor prints the health checks the web app's Health page shows, so a
// terminal-only machine can run them too. The checks, their wording and
// their grouping all come from core (Doctor, CheckAreas); this only lays
// them out as text.
//
// Like status, it asks the remote first (--offline skips that), since the
// remote checks ("nothing waiting to be pulled") are only as fresh as the
// last fetch. Nothing else is changed.
//
// The exit status is 1 when a check fails — a fail is something causing
// trouble now — so `cfgsync doctor --offline -q` can gate a script. Warnings
// and info leave it at 0: they are for a person to weigh.
func cmdDoctor(args []string) error {
	fs, repoFlag := newFlagSet("doctor")
	offline := fs.Bool("offline", false, "do not contact the remote")
	quiet := fs.Bool("q", false, "list only the checks that warn or fail")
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
	checks := core.DoctorCLI(e, r)
	fmt.Print(renderChecks(checks, *quiet))

	if n := countLevel(checks, core.CheckFail); n > 0 {
		return fmt.Errorf("%d check(s) failing", n)
	}
	return nil
}

// checkMarks are the level column, as the Health page marks them, padded to
// one width so the names line up.
var checkMarks = map[core.CheckLevel]string{
	core.CheckOK: "ok  ", core.CheckInfo: "i   ", core.CheckWarn: "WARN", core.CheckFail: "FAIL",
}

// renderChecks lays the checks out by area, worst first within each, as the
// Health page does, and ends with a tally:
//
//	This machine
//	  ok    This machine is described in the manifest
//	        workmac, tags mac
//	  WARN  Every link is in place
//	        2 item(s) need attention (1 leftover)
//	        fix: Apply (cfgsync apply; the plan is on the dashboard)
//
//	17 ok, 1 info, 1 warn, 0 fail
//
// With quiet, OK and info checks are left out, and so is an area left with
// nothing to show; the tally still counts everything.
func renderChecks(checks []core.Check, quiet bool) string {
	var b strings.Builder
	order := []core.CheckLevel{core.CheckFail, core.CheckWarn, core.CheckInfo, core.CheckOK}
	for _, a := range core.CheckAreas {
		var in []core.Check
		for _, lvl := range order {
			for _, c := range checks {
				if c.Area == a.Key && c.Level == lvl && (!quiet || lvl >= core.CheckWarn) {
					in = append(in, c)
				}
			}
		}
		if len(in) == 0 {
			continue
		}
		b.WriteString(a.Title + "\n")
		for _, c := range in {
			fmt.Fprintf(&b, "  %s  %s\n", checkMarks[c.Level], c.Name)
			if c.Detail != "" {
				fmt.Fprintf(&b, "        %s\n", c.Detail)
			}
			if c.Fix != "" && c.Level != core.CheckOK {
				fmt.Fprintf(&b, "        fix: %s\n", c.Fix)
			}
		}
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "%d ok, %d info, %d warn, %d fail\n",
		countLevel(checks, core.CheckOK), countLevel(checks, core.CheckInfo),
		countLevel(checks, core.CheckWarn), countLevel(checks, core.CheckFail))
	return b.String()
}

func countLevel(checks []core.Check, lvl core.CheckLevel) int {
	n := 0
	for _, c := range checks {
		if c.Level == lvl {
			n++
		}
	}
	return n
}
