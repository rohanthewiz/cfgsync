package main

import (
	"flag"
	"fmt"
	"strings"

	"github.com/rohanthewiz/cfgsync/internal/core"
	"github.com/rohanthewiz/cfgsync/internal/version"
	"github.com/rohanthewiz/serr"
)

// cmdInit creates a config repo (see core.Init). It takes no --repo: the
// repo is what it makes, so the shared flag would only be a second way to
// say the positional argument.
func cmdInit(args []string) error {
	fs := flag.NewFlagSet("cfgsync init", flag.ContinueOnError)
	tags := fs.String("tags", "", "register this machine with these comma-separated `tags`")
	if err := fs.Parse(flagsFirst(args)); err != nil {
		return err
	}
	if fs.NArg() > 1 {
		return serr.New("init takes at most one directory; see `cfgsync help`")
	}
	dir := "."
	if fs.NArg() == 1 {
		dir = fs.Arg(0)
	}
	r, err := core.Init(dir, splitList(*tags))
	if err != nil {
		return err
	}
	if r.GitInit {
		fmt.Println("created a git repository in " + r.Repo)
	}
	fmt.Printf("wrote %s/cfgsync.toml, with this machine registered as %q\n\n", r.Repo, r.Machine)
	// The order matters: `git push -u` has nothing to push until a commit
	// exists, and init makes none (see core.Init), so the first sync — which
	// commits locally, after the secrets check, when there is no upstream —
	// comes before the push. The README's *Getting started* follows the same
	// order; keep the two in step.
	fmt.Print(strings.Join([]string{
		"next:",
		"  cfgsync adopt ~/.zshrc               move a config file in and link it back (repeat per file)",
		"  cfgsync sync                         the first commit, checked for secrets (local: no remote yet)",
		"  git remote add origin <url>          a private repository is the usual choice",
		"  git push -u origin HEAD              once, to set the upstream",
		"  cfgsync sync                         from then on: commit, pull, apply, push",
		"",
		"on another machine: git clone <url>, then cfgsync machine --tags …, cfgsync apply",
		"",
	}, "\n"))
	return nil
}

// cmdVersion prints this binary's build, as heartbeats record it and as the
// Health page compares it across machines.
func cmdVersion(args []string) error {
	fs := flag.NewFlagSet("cfgsync version", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	b := version.Current()
	fmt.Printf("cfgsync %s\n", b.Short())
	if b.Known() && b.Version != b.Short() { // a pseudo-version, shown in full
		fmt.Printf("  version   %s\n", b.Version)
	}
	if b.Revision != "" {
		fmt.Printf("  commit    %s (%s)\n", b.Revision, b.Time)
	}
	if b.GoVersion != "" {
		fmt.Printf("  go        %s\n", b.GoVersion)
	}
	if !b.Known() {
		fmt.Println("  (no version stamp: built with go run, or with VCS stamping off)")
	}
	fmt.Println("  update    " + version.InstallCmd)
	return nil
}
