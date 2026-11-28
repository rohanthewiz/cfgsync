package web

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/rohanthewiz/element"
	"github.com/rohanthewiz/serr"
)

// Showing repo files and diffs. These helpers are shared by the Item page,
// the Git page's lazily loaded diffs and the editor's review step. The
// containment and escaping rules here are the security-relevant part of
// the read side, and web_test.go checks them.

// Limits for showing file contents. A config file is small; anything past
// these is an archive or a cache, and rendering it would only stall the tab.
const (
	maxShowBytes = 256 << 10
	maxListFiles = 400
)

// insideDir resolves a user-supplied relative path against a directory item
// and refuses anything that would land outside it. The ?file= parameter is
// the one place a request names a path, so this is where traversal
// ("../../.ssh/id_ed25519") has to be stopped. Rel-after-Clean is the check:
// if the cleaned join is not below the base, Rel starts with "..".
func insideDir(baseRel, userRel string) (string, error) {
	joined := filepath.Join(baseRel, userRel) // Join cleans, collapsing any ../
	rel, err := filepath.Rel(baseRel, joined)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(userRel) {
		return "", httpError{400, serr.New("file is outside this item", "file", userRel)}
	}
	return joined, nil
}

// listFiles returns the regular files under dir, relative to it, sorted.
// Symlinks are listed but not followed, so a link pointing out of the repo
// cannot be used to walk the rest of the disk.
func listFiles(dir string) []string {
	var out []string
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() == ".DS_Store" {
			return nil
		}
		if len(out) >= maxListFiles {
			return fs.SkipAll
		}
		if rel, err := filepath.Rel(dir, p); err == nil {
			out = append(out, rel)
		}
		return nil
	})
	sort.Strings(out)
	return out
}

func renderFile(b *element.Builder, abs string) {
	// Lstat first: a symlink inside the repo is shown as what it is rather
	// than read through, for the same reason listFiles does not follow them.
	fi, err := os.Lstat(abs)
	switch {
	case err != nil:
		b.DivClass("banner bad").TE(err.Error())
		return
	case fi.Mode()&os.ModeSymlink != 0:
		target, _ := os.Readlink(abs)
		b.PClass("muted").R(b.T("A symlink to "), b.Code().TE(target), b.T("; not followed."))
		return
	case !fi.Mode().IsRegular():
		b.PClass("muted").T("Not a regular file.")
		return
	case fi.Size() > maxShowBytes:
		b.PClass("muted").F("%d KB — too large to show here.", fi.Size()>>10)
		return
	}
	raw, err := os.ReadFile(abs)
	if err != nil {
		b.DivClass("banner bad").TE(err.Error())
		return
	}
	// A NUL byte is the conventional "this is not text" signal (git uses it).
	if bytes.IndexByte(raw, 0) >= 0 {
		b.PClass("muted").F("Binary file, %d bytes.", len(raw))
		return
	}
	b.Pre().TE(string(raw))
}

// renderDiff colours a unified diff by line prefix.
func renderDiff(b *element.Builder, diff string) {
	b.Pre().R(b.Wrap(func() {
		for _, ln := range strings.Split(diff, "\n") {
			switch {
			case strings.HasPrefix(ln, "+++"), strings.HasPrefix(ln, "---"), strings.HasPrefix(ln, "diff "), strings.HasPrefix(ln, "index "):
				b.SpanClass("hunk").TE(ln)
			case strings.HasPrefix(ln, "@@"):
				b.SpanClass("hunk").TE(ln)
			case strings.HasPrefix(ln, "+"):
				b.SpanClass("add").TE(ln)
			case strings.HasPrefix(ln, "-"):
				b.SpanClass("del").TE(ln)
			default:
				b.TE(ln, "\n")
			}
		}
	}))
}
