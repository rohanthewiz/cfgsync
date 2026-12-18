// Command cfgsync keeps this machine's config in step with a config repo.
//
// The config repo is a git repository holding every config file once, plus
// cfgsync.toml, which records which machines consume which parts. This
// command is the engine between the two:
//
//	cfgsync init    [dir] [--tags a,b]     start a new config repo
//	cfgsync status  [-v] [--offline]       what is linked, drifted or skipped
//	cfgsync apply   [--dry-run]            create or repair this machine's links
//	cfgsync adopt   <path> [--as p] ...    move a live file into the repo
//	cfgsync sync    [-m msg] [-y]          commit, pull, apply, push
//	cfgsync machine [name | --clear]       show or set this machine's name
//	cfgsync doctor  [-q] [--offline]       the health checks, as text
//	cfgsync behind  [--offline]            one line when the repo trails its remote, for a startup file
//	cfgsync serve   [--port n] [--open]    the same, as a local web app
//	cfgsync version                        this binary's build
//
// The behaviour lives in internal/core, which returns data; the files here
// only parse flags and render that data as text. internal/web renders the
// same data as HTML, so the two cannot disagree about what an item's state is.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"

	"github.com/rohanthewiz/cfgsync/internal/core"
)

const usage = `cfgsync — keep this machine's config in step with a config repo

  cfgsync init    [dir] [--tags a,b]   start a config repo here (or in dir), registering this machine
  cfgsync status  [-v] [--offline]     what is linked, drifted, missing or skipped
  cfgsync apply   [--dry-run]          create or repair this machine's links
  cfgsync adopt   <path> [--as repo/path] [--tags a,b] [--only m1,m2] [--dry-run]
                                       move a live file into the repo, link it back
  cfgsync sync    [-m message] [-y]    commit local edits, pull, apply, push
                  [--keep-conflict]    leave a conflicted pull's rebase stopped (default: abort it)
  cfgsync machine [name | --clear]     show or set the name this machine goes by
                  [--tags a,b]         register this machine in cfgsync.toml / set its tags
                  [--claim entry]      rename a placeholder entry (e.g. workmac) to this machine
  cfgsync doctor  [-q] [--offline]     the web app's health checks, each with its fix (-q: problems only)
  cfgsync behind  [--offline]          one line if the repo is behind its remote, else nothing (for ~/.zshrc)
                  [--fetch-every 1h]   how stale the last fetch may be before one starts in the background
  cfgsync serve   [--port n] [--open]  browse all of the above at http://127.0.0.1:7420
  cfgsync version                      this binary's build, and how to update it

Every command except init accepts --repo <dir>; otherwise the repo is found
from $CFGSYNC_REPO, the working directory, or where it was last used.
`

func main() {
	if len(os.Args) < 2 {
		fmt.Print(usage)
		os.Exit(2)
	}
	cmds := map[string]func([]string) error{
		"init":    cmdInit,
		"version": cmdVersion,
		"status":  cmdStatus,
		"apply":   cmdApply,
		"adopt":   cmdAdopt,
		"sync":    cmdSync,
		"machine": cmdMachine,
		"doctor":  cmdDoctor,
		"behind":  cmdBehind,
		"serve":   cmdServe,

		// Started by `behind`, detached, never typed: so not in usage.
		backgroundFetchCmd: cmdBackgroundFetch,
	}
	switch name := os.Args[1]; name {
	case "help", "-h", "--help":
		fmt.Print(usage)
	default:
		cmd, ok := cmds[name]
		if !ok {
			fmt.Fprintf(os.Stderr, "cfgsync: unknown command %q\n\n%s", name, usage)
			os.Exit(2)
		}
		if err := cmd(os.Args[2:]); err != nil {
			if !errors.Is(err, flag.ErrHelp) {
				fmt.Fprintln(os.Stderr, "cfgsync: "+core.Describe(err))
			}
			os.Exit(1)
		}
	}
}

// newFlagSet gives every subcommand the shared --repo flag.
func newFlagSet(name string) (*flag.FlagSet, *string) {
	fs := flag.NewFlagSet("cfgsync "+name, flag.ContinueOnError)
	repo := fs.String("repo", "", "path to the config repo `dir` (default: auto-detect)")
	return fs, repo
}

// setup opens the environment and surfaces its warnings on stderr, which is
// the CLI's way of showing them; the web app puts the same list in a banner.
func setup(repoFlag string) (*core.Env, error) {
	e, err := core.Open(repoFlag)
	if err != nil {
		return nil, err
	}
	for _, w := range e.Warnings {
		fmt.Fprintln(os.Stderr, "cfgsync: warning: "+w)
	}
	return e, nil
}
