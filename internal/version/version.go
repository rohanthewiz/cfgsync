// Package version identifies cfgsync binaries and orders them.
//
// Why it matters: the manifest loader rejects keys it does not know, so a
// manifest edited by a newer cfgsync can stop an older one on another
// machine. Knowing which build each machine runs — and which is newest —
// is how that is seen coming (heartbeats carry a Build; Health compares
// them).
//
// # Where the answer comes from
//
// Everything is read from what the Go toolchain stamps into the binary, so
// nothing has to be maintained by hand:
//
//	how it was built                       Main.Version                         vcs.*
//	─────────────────────────────────────  ───────────────────────────────────  ─────
//	go install …/cmd/cfgsync@v0.3.0        v0.3.0                               none
//	go install …/cmd/cfgsync@latest        the newest tag, or a pseudo-version  none
//	go build / go install in a checkout    v0.3.1-0.<time>-<rev>[+dirty]        yes
//	go run, go test                        (devel) or empty                     none
//
// Since Go 1.24 a build inside a checkout gets a module version derived from
// the nearest tag and the commit, so every way of installing cfgsync yields
// a comparable semantic version except go run. That is what makes ordering
// possible without the source history: cfgsync's code no longer lives in
// the config repo, so "how many commits behind" cannot be counted there.
package version

import (
	"debug/buildinfo"
	"runtime/debug"
	"strings"

	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"
)

// InstallCmd is the one command that brings a machine to the newest
// release. Every "update cfgsync" hint in the CLI, the web app and error
// messages quotes it, so they cannot drift apart.
const InstallCmd = "go install github.com/rohanthewiz/cfgsync/cmd/cfgsync@latest"

// Build identifies a cfgsync binary. The JSON names are part of the
// heartbeat file's format (see core.Heartbeat).
type Build struct {
	// Version is the main module's version as stamped by the toolchain: a
	// release tag, a pseudo-version, or empty / "(devel)" when unknown.
	Version   string `json:"version,omitempty"`
	Revision  string `json:"revision,omitempty"` // full commit hash; local builds only
	Time      string `json:"time,omitempty"`     // commit time, RFC 3339; local builds only
	Modified  bool   `json:"modified,omitempty"` // built from a tree with uncommitted changes
	GoVersion string `json:"go,omitempty"`
}

// Current is this binary's Build.
func Current() Build {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return Build{}
	}
	return fromInfo(bi)
}

// Read is the Build of another binary on disk — the cfgsync on PATH, say,
// when the one asking is a long-running server that may predate it. It
// reads the same stamp `go version -m` prints, without running the binary.
func Read(path string) (Build, error) {
	bi, err := buildinfo.ReadFile(path)
	if err != nil {
		return Build{}, err
	}
	return fromInfo(bi), nil
}

func fromInfo(bi *debug.BuildInfo) Build {
	b := Build{Version: bi.Main.Version, GoVersion: bi.GoVersion}
	for _, s := range bi.Settings {
		switch s.Key {
		case "vcs.revision":
			b.Revision = s.Value
		case "vcs.time":
			b.Time = s.Value
		case "vcs.modified":
			b.Modified = s.Value == "true"
		}
	}
	// A local build carries "+dirty" in the version as well as in
	// vcs.modified. Older toolchains set only the latter; fold it in so the
	// two always agree.
	if b.Modified && b.Version != "" && !strings.HasSuffix(b.Version, "+dirty") && semver.IsValid(b.Version) {
		b.Version += "+dirty"
	}
	return b
}

// Known reports whether the build has a version that can be ordered.
// "(devel)" — go run, go test, or a build with VCS stamping turned off — is
// not one: such a binary could be anything.
func (b Build) Known() bool { return semver.IsValid(b.Version) }

// Release reports a build of a tagged release (v0.3.0) rather than of an
// arbitrary commit (a pseudo-version).
func (b Build) Release() bool {
	return b.Known() && !module.IsPseudoVersion(strings.TrimSuffix(b.Version, "+dirty"))
}

// Short is the version as shown in one line:
//
//	v0.3.0                       a release
//	abc1234 (2026-11-27)         a build of a commit between releases
//	abc1234 (2026-11-27)+dirty   the same, with uncommitted changes
//	unknown                      no usable stamp
//
// A pseudo-version's own text (v0.3.1-0.20261127101500-abc1234def56) is
// accurate but unreadable at a glance; its commit and date are what a
// person compares.
func (b Build) Short() string {
	if !b.Known() {
		if b.Revision != "" { // stamped commit but no version: very old toolchain
			return shortRev(b.Revision)
		}
		return "unknown"
	}
	v := strings.TrimSuffix(b.Version, "+dirty")
	dirty := strings.HasSuffix(b.Version, "+dirty")
	out := v
	if module.IsPseudoVersion(v) {
		rev, _ := module.PseudoVersionRev(v)
		out = shortRev(rev)
		if t, err := module.PseudoVersionTime(v); err == nil {
			out += " (" + t.UTC().Format("2006-01-02") + ")"
		}
	}
	if dirty {
		out += "+dirty"
	}
	return out
}

func shortRev(rev string) string {
	if len(rev) > 7 {
		return rev[:7]
	}
	return rev
}

// Older reports that a is known to be older than b. Unknown versions are
// never older: "cannot tell" must not be shown as "behind". Build metadata
// (+dirty) is ignored, as semver orders it.
func Older(a, b Build) bool {
	return a.Known() && b.Known() && semver.Compare(a.Version, b.Version) < 0
}

// Newest is the newest known build among bs, and false when none is known.
func Newest(bs ...Build) (Build, bool) {
	var best Build
	found := false
	for _, b := range bs {
		if !b.Known() {
			continue
		}
		if !found || semver.Compare(b.Version, best.Version) > 0 {
			best, found = b, true
		}
	}
	return best, found
}
