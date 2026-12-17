// Package linker inspects and creates the symlinks that put repo files into
// place. It began as a Go port of a shell link script and keeps that
// script's two promises: re-running is harmless, and nothing real is ever
// destroyed — a file found where a link belongs is moved aside, not
// overwritten.
//
// Inspect and Apply are separate so that `status` and `apply --dry-run` can
// report exactly what `apply` would do, from the same classification.
package linker

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/rohanthewiz/serr"
)

// State classifies a destination relative to the repo file it should link to.
type State int

const (
	OK         State = iota // symlink already resolves to the repo file
	Missing                 // nothing at dst; a link would be created
	WrongLink               // a symlink pointing elsewhere (or dangling)
	Blocked                 // a real file/dir sits at dst; would be backed up
	SrcMissing              // the manifest names a repo path that does not exist
)

func (s State) String() string {
	return [...]string{"ok", "missing", "wrong link", "real file in the way", "missing in repo"}[s]
}

// Linker carries the two roots every path is resolved against. Home is a
// field rather than a call to os.UserHomeDir so tests can point it at a
// temp directory.
type Linker struct {
	Repo string // absolute repo root
	Home string // absolute home directory, the meaning of ~
}

// ExpandDst turns a manifest dst into an absolute path.
func (l Linker) ExpandDst(dst string) string {
	if dst == "~" {
		return l.Home
	}
	if strings.HasPrefix(dst, "~/") {
		return filepath.Join(l.Home, dst[2:])
	}
	return dst
}

// ShortDst is the inverse, for display: $HOME is folded back to ~.
func (l Linker) ShortDst(abs string) string {
	if rel, err := filepath.Rel(l.Home, abs); err == nil && !strings.HasPrefix(rel, "..") {
		return "~/" + rel
	}
	return abs
}

// SrcPath is the absolute path of a repo-relative src.
func (l Linker) SrcPath(src string) string { return filepath.Join(l.Repo, src) }

// Report is what Inspect found at one destination.
type Report struct {
	State  State
	Dst    string // absolute destination
	Target string // for WrongLink: the link's current raw target
}

// Inspect classifies dst without changing anything.
func (l Linker) Inspect(src, dst string) Report {
	absSrc, absDst := l.SrcPath(src), l.ExpandDst(dst)
	r := Report{Dst: absDst}

	if _, err := os.Stat(absSrc); err != nil {
		r.State = SrcMissing
		return r
	}

	fi, err := os.Lstat(absDst)
	switch {
	case err != nil:
		// Treat any Lstat failure as absent. A permission problem will
		// surface with a precise error when Apply tries to create the link.
		r.State = Missing
	case fi.Mode()&os.ModeSymlink == 0:
		r.State = Blocked
	default:
		r.Target, _ = os.Readlink(absDst)
		// Compare fully resolved paths rather than the raw link text, so a
		// relative link, or one that reaches the repo through another
		// symlink, still counts as correct and is left alone.
		got, errGot := filepath.EvalSymlinks(absDst)
		want, errWant := filepath.EvalSymlinks(absSrc)
		if errGot == nil && errWant == nil && got == want {
			r.State = OK
		} else {
			r.State = WrongLink // includes dangling links (errGot != nil)
		}
	}
	return r
}

// Result describes what Apply did (or, in a dry run, would do).
type Result struct {
	Report
	Changed bool
	Backup  string // path the pre-existing real file was moved to, if any
}

// Apply brings dst into the OK state. stamp is the suffix for backups and is
// passed in so one run uses a single timestamp across all its items, which
// makes the run's backups easy to find (and remove) together.
func (l Linker) Apply(src, dst, stamp string, dryRun bool) (Result, error) {
	rep := l.Inspect(src, dst)
	res := Result{Report: rep}

	switch rep.State {
	case OK:
		return res, nil
	case SrcMissing:
		return res, serr.New("source is missing in the repo", "src", src)
	case WrongLink:
		// Removing a symlink loses nothing but the pointer, which the
		// caller has in Report.Target to print.
		if !dryRun {
			if err := os.Remove(rep.Dst); err != nil {
				return res, serr.Wrap(err, "could not remove stale link", "dst", rep.Dst)
			}
		}
	case Blocked:
		res.Backup = rep.Dst + ".bak-" + stamp
		if !dryRun {
			if err := os.Rename(rep.Dst, res.Backup); err != nil {
				return res, serr.Wrap(err, "could not move existing file aside", "dst", rep.Dst)
			}
		}
	}

	res.Changed = true
	if dryRun {
		return res, nil
	}
	if err := os.MkdirAll(filepath.Dir(rep.Dst), 0o755); err != nil {
		return res, serr.Wrap(err, "could not create parent directory", "dst", rep.Dst)
	}
	// Absolute target, as the shell script made them: the link stays valid if the
	// destination directory is itself reached through a symlink, where a
	// relative target would be resolved from the wrong place.
	if err := os.Symlink(l.SrcPath(src), rep.Dst); err != nil {
		return res, serr.Wrap(err, "could not create link", "dst", rep.Dst)
	}
	return res, nil
}

// IsLeftover reports whether dst is a symlink that resolves to src — that
// is, a link cfgsync made for an item this machine no longer consumes (its
// tag was dropped, or the item was narrowed with only/except).
func (l Linker) IsLeftover(src, dst string) bool {
	return l.Inspect(src, dst).State == OK
}

// Prune removes a leftover link. It re-checks IsLeftover itself rather than
// trusting the caller, because this is the one place cfgsync deletes: the
// guarantee that it only ever removes a symlink pointing at the item's own
// repo file — never a real file, never someone else's link — should hold
// by construction, not by calling convention.
func (l Linker) Prune(src, dst string) error {
	if !l.IsLeftover(src, dst) {
		return nil
	}
	abs := l.ExpandDst(dst)
	if err := os.Remove(abs); err != nil {
		return serr.Wrap(err, "could not remove leftover link", "dst", abs)
	}
	return nil
}

// Owns reports whether dst is a link cfgsync made for src, judged from the
// filesystem alone. It is the test for a recorded link whose item has left
// the manifest (core's orphan pass), where the manifest can no longer vouch
// for it, so it is stricter than IsLeftover in one way and looser in one:
//
//   - Stricter: dst's parent directory must not resolve into the repo. A
//     dst reached through another item's directory link names a path inside
//     the checkout, and a symlink found there is part of the repo's content,
//     not a link of cfgsync's on this machine.
//   - Looser: a dangling link counts when its target is exactly the
//     absolute path Apply writes for src. That is the usual state after an
//     item is deleted and its repo file `git rm`ed in the same commit, and
//     the target text is evidence enough — removing a link to a file that
//     no longer exists loses nothing.
//
// A link pointing anywhere else — repointed by hand since, say — is not
// cfgsync's any more, whatever the record says.
func (l Linker) Owns(src, dst string) bool {
	abs := l.ExpandDst(dst)
	fi, err := os.Lstat(abs)
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		return false // nothing there, or a real file: never ours to remove
	}
	if parent, err := filepath.EvalSymlinks(filepath.Dir(abs)); err != nil || l.inRepo(parent) {
		return false
	}
	if l.Inspect(src, dst).State == OK {
		return true
	}
	target, err := os.Readlink(abs)
	return err == nil && target == l.SrcPath(src)
}

// inRepo reports whether the resolved path p is the repo or lies inside it.
// The repo root is resolved too, so a checkout reached through a symlink
// (/var → /private/var on macOS) compares equal.
func (l Linker) inRepo(p string) bool {
	root, err := filepath.EvalSymlinks(l.Repo)
	if err != nil {
		root = l.Repo
	}
	rel, err := filepath.Rel(root, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// PruneOwned removes dst if Owns says it is cfgsync's link for src, and
// reports whether it did. Like Prune, it decides for itself rather than
// trusting the caller, so the only thing it can ever delete is a symlink.
func (l Linker) PruneOwned(src, dst string) (bool, error) {
	if !l.Owns(src, dst) {
		return false, nil
	}
	abs := l.ExpandDst(dst)
	if err := os.Remove(abs); err != nil {
		return false, serr.Wrap(err, "could not remove link", "dst", abs)
	}
	return true, nil
}

// Stamp formats a backup suffix: <name>.bak-YYYYMMDD-HHMMSS, the shell
// script's format, so backups made by either sort and read alike.
func Stamp(t time.Time) string { return t.Format("20060102-150405") }

// Adopt moves the live file at absLive into the repo at repoRel and leaves
// a symlink behind, so the file's content is unchanged from the machine's
// point of view but now lives under version control.
//
//	before:  ~/.config/foo/bar.toml   (real file)
//	after:   ~/.config/foo/bar.toml -> <repo>/foo/bar.toml
//
// Rename is used rather than copy+delete so a directory moves atomically
// and nothing is ever present in neither place. The cost is that it cannot
// cross filesystems; that case is reported rather than worked around, since
// a half-finished recursive copy is a worse outcome than an error.
func (l Linker) Adopt(absLive, repoRel string, dryRun bool) error {
	fi, err := os.Lstat(absLive)
	if err != nil {
		return serr.Wrap(err, "nothing to adopt", "path", absLive)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		target, _ := os.Readlink(absLive)
		return serr.New("already a symlink; adopt expects the real file", "path", absLive, "target", target)
	}
	absRepo := l.SrcPath(repoRel)
	if _, err := os.Lstat(absRepo); err == nil {
		return serr.New("repo path already exists; choose another with --as", "path", repoRel)
	}
	if dryRun {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(absRepo), 0o755); err != nil {
		return serr.Wrap(err, "could not create repo directory", "path", repoRel)
	}
	if err := os.Rename(absLive, absRepo); err != nil {
		return serr.Wrap(err, "could not move into the repo (different filesystem?)", "from", absLive, "to", absRepo)
	}
	if err := os.Symlink(absRepo, absLive); err != nil {
		// Put the file back so a failed adopt leaves the machine as it was.
		if rbErr := os.Rename(absRepo, absLive); rbErr != nil {
			return serr.Wrap(err, "could not link back, and restoring failed; the file is now at "+absRepo,
				"restoreErr", rbErr.Error())
		}
		return serr.Wrap(err, "could not link back; original restored", "path", absLive)
	}
	return nil
}

// DefaultRepoPath suggests where an adopted file should live in the repo:
// the path relative to home, without the ".config/" prefix and without the
// first segment's leading dot, so the repo's top level stays visible in a
// plain `ls`.
//
//	~/.config/foo/bar.toml -> foo/bar.toml
//	~/.foorc               -> foorc
//
// It is only a default. The existing layout (git/.gitconfig) follows no
// derivable rule, so adopt accepts --as to choose the path explicitly.
func (l Linker) DefaultRepoPath(absLive string) (string, error) {
	rel, err := filepath.Rel(l.Home, absLive)
	if err != nil || strings.HasPrefix(rel, "..") {
		return "", serr.New(fmt.Sprintf("%s is outside the home directory; pass --as to name its repo path", absLive))
	}
	rel = strings.TrimPrefix(rel, ".config"+string(filepath.Separator))
	return strings.TrimPrefix(rel, "."), nil
}

// Restore turns a managed link back into an ordinary file: the symlink at
// dst is replaced by a copy of what it pointed to. It is the inverse of
// Adopt from the machine's point of view, used when an item is deleted from
// the manifest but this machine should keep working as it does now.
//
//	before:  ~/.config/foo/bar.toml -> <repo>/foo/bar.toml
//	after:   ~/.config/foo/bar.toml   (real file, same content)
//
// The repo copy is left in place: removing an item is a statement about
// linking, not about whether the file deserves to exist.
//
// Only a link in the OK state is touched, for the same reason Prune checks:
// anything else at dst is not ours to replace. The copy is made beside dst
// first and renamed over the link, so dst is never absent — a shell starting
// mid-restore still finds its config.
func (l Linker) Restore(src, dst string) error {
	if l.Inspect(src, dst).State != OK {
		return nil
	}
	absSrc, absDst := l.SrcPath(src), l.ExpandDst(dst)
	tmp := absDst + ".cfgsync-restore"
	_ = os.RemoveAll(tmp) // debris from an interrupted earlier attempt
	if err := copyTree(absSrc, tmp); err != nil {
		_ = os.RemoveAll(tmp)
		return serr.Wrap(err, "could not copy repo file to destination", "dst", absDst)
	}
	// Rename replaces a symlink atomically. It cannot replace one with a
	// directory, so that case removes the link first; the window is tiny
	// and the content is safe in both the repo and tmp throughout.
	if fi, err := os.Stat(tmp); err == nil && fi.IsDir() {
		if err := os.Remove(absDst); err != nil {
			_ = os.RemoveAll(tmp)
			return serr.Wrap(err, "could not remove link", "dst", absDst)
		}
	}
	if err := os.Rename(tmp, absDst); err != nil {
		return serr.Wrap(err, "could not put restored copy in place; it is at "+tmp, "dst", absDst)
	}
	return nil
}

// copyTree copies a file or directory. Symlinks inside a tree are recreated
// as symlinks rather than followed, so a link pointing out of the tree does
// not drag outside content in.
func copyTree(from, to string) error {
	fi, err := os.Lstat(from)
	if err != nil {
		return err
	}
	switch {
	case fi.Mode()&os.ModeSymlink != 0:
		target, err := os.Readlink(from)
		if err != nil {
			return err
		}
		return os.Symlink(target, to)
	case fi.IsDir():
		if err := os.MkdirAll(to, fi.Mode().Perm()|0o700); err != nil {
			return err
		}
		entries, err := os.ReadDir(from)
		if err != nil {
			return err
		}
		for _, en := range entries {
			if err := copyTree(filepath.Join(from, en.Name()), filepath.Join(to, en.Name())); err != nil {
				return err
			}
		}
		return nil
	case fi.Mode().IsRegular():
		data, err := os.ReadFile(from)
		if err != nil {
			return err
		}
		return os.WriteFile(to, data, fi.Mode().Perm())
	}
	return nil // sockets, devices: not config; skip
}
