package core

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/rohanthewiz/cfgsync/internal/gitx"
	"github.com/rohanthewiz/cfgsync/internal/linker"
	"github.com/rohanthewiz/cfgsync/internal/manifest"
	"github.com/rohanthewiz/cfgsync/internal/state"
	"github.com/rohanthewiz/serr"
)

// InitResult reports what Init did, for the front end to word.
type InitResult struct {
	Repo    string // absolute path of the new config repo
	Machine string // the name this machine was registered under
	GitInit bool   // a new git repository was created (false: dir already was one)
}

// Init makes dir a config repo: the directory a manifest lives in, under
// git. It is how someone starts from nothing; joining an existing repo is a
// `git clone` followed by `cfgsync machine --tags …` instead.
//
//	dir ── mkdir -p ──▶ git repo? ──no──▶ git init
//	                        │yes: must be its top level
//	                        ▼
//	          write cfgsync.toml (this machine + commented examples)
//	                        ▼
//	          remember dir as the last-used repo
//
// Refusals, each because carrying on would surprise:
//   - dir already holds a manifest: there is nothing to initialise, and
//     writing over it would lose the record of every machine.
//   - dir is inside a git repository but not its top level: sync stages
//     with `git add --all`, which would sweep up the enclosing project.
//   - this machine's name cannot be read from local state: the manifest
//     would be seeded under a guess (the reason RequireIdentity exists).
//
// It neither commits nor adds a remote. Both are one git command the person
// will want to choose for themselves (which host, public or private), and
// the first `cfgsync sync` commits whatever is there.
func Init(dir string, tags []string) (*InitResult, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, serr.Wrap(err, "could not determine home directory")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, serr.Wrap(err, "could not resolve directory", "dir", dir)
	}
	if isRepo(abs) {
		return nil, serr.New("already a config repo: "+manifest.FileName+" exists there", "dir", abs)
	}

	// The name first, before anything is written: a refusal here should
	// leave no half-made repo behind.
	st, stErr := state.Open(state.DefaultPath(home))
	name, _, nameErr := MachineName(st)
	probe := &Env{Home: home, Machine: name, St: st, Link: linker.Linker{Home: home}}
	switch {
	case stErr != nil:
		probe.IdentityErr = stErr
	case nameErr != nil:
		probe.IdentityErr = nameErr
	}
	if err := probe.RequireIdentity(); err != nil {
		return nil, err
	}

	if err := os.MkdirAll(abs, 0o755); err != nil {
		return nil, serr.Wrap(err, "could not create directory", "dir", abs)
	}
	res := &InitResult{Repo: abs, Machine: name}
	if top, ok := gitx.TopLevel(abs); ok {
		// Compare resolved paths: on macOS /tmp is /private/tmp, and git
		// reports the resolved one.
		realTop, _ := filepath.EvalSymlinks(top)
		realAbs, _ := filepath.EvalSymlinks(abs)
		if realTop != realAbs {
			return nil, serr.New("that directory is inside another git repository; "+
				"use its top level, or a directory outside it", "dir", abs, "repository", top)
		}
	} else {
		if err := gitx.Init(abs); err != nil {
			return nil, err
		}
		res.GitInit = true
	}

	text := manifest.Starter(name, cleanList(tags))
	if _, err := manifest.Parse(text); err != nil {
		// Starter's output is meant to always parse; this guards a name or
		// tag that defeats the quoting rather than writing a broken file.
		return nil, serr.Wrap(err, "the starter manifest would not parse", "machine", name)
	}
	// O_EXCL: the isRepo check above could race another init, and losing
	// that race must not overwrite the winner's file.
	path := filepath.Join(abs, manifest.FileName)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return nil, serr.New("already a config repo: "+manifest.FileName+" exists there", "dir", abs)
		}
		return nil, serr.Wrap(err, "could not write manifest", "path", path)
	}
	if _, err := f.Write(text); err != nil {
		f.Close()
		return nil, serr.Wrap(err, "could not write manifest", "path", path)
	}
	if err := f.Close(); err != nil {
		return nil, serr.Wrap(err, "could not write manifest", "path", path)
	}

	rememberRepo(st, abs)
	if st != nil {
		_ = st.Log("init", abs)
	}
	return res, nil
}
