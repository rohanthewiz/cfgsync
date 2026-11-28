// Package monaco fetches the Monaco editor once and keeps it on disk, so
// `cfgsync serve` can offer a real code editor without shipping ~10 MB of
// JavaScript in a dotfiles repo or loading scripts from a CDN at view time.
//
// # Why not a CDN
//
// The page that hosts the editor can read the user's config and post edits
// that land in $HOME. Third-party script in that page would hold the same
// power. Subresource Integrity does not help: Monaco's loader pulls in its
// modules and workers dynamically, and those fetches carry no integrity
// attribute. So the code is fetched once, by an explicit user action,
// checked against a hash compiled into this binary, and served from the
// local disk from then on.
//
//	Install button
//	    │
//	    ▼
//	download npm tarball ──▶ SHA-256 == Pinned?  ──no──▶ refuse, keep nothing
//	                              │ yes
//	                              ▼
//	                    extract package/min/vs/** only
//	                    (no links, no ../, size-capped)
//	                              │
//	                              ▼
//	        ~/.config/cfgsync/monaco/<version>/vs/…  + .complete marker
//
// Until that has happened the editor page falls back to a plain textarea,
// so editing never depends on the network.
package monaco

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/rohanthewiz/cfgsync/internal/state"
	"github.com/rohanthewiz/serr"
)

const (
	// Version is pinned, not "latest": the hash below is of this exact
	// tarball, and the integration depends on its layout — the AMD build at
	// min/vs/loader.js. A bump needs both re-checked.
	Version = "0.52.2"

	TarballURL = "https://registry.npmjs.org/monaco-editor/-/monaco-editor-" + Version + ".tgz"

	// PinnedSHA256 was computed from the tarball above and cross-checked
	// against the integrity value npm publishes for the release
	// (sha512-GEQWEZmfkOGLdd3XK8ryrfWz3AIP8YymVXiPHEdewrUq7mh0qrKrfHLNCXcbB6sTnMLnOZ3ztSiKcciFUkIJwQ==).
	// Bumping Version means recomputing this, deliberately, by hand.
	PinnedSHA256 = "c280cdcf0b0c13d1a2bf01af958d4387ed06d7f6c918401d00c4adcae1bc72b6"

	// keepPrefix is the only part of the package that is extracted: the
	// minified AMD build. The tarball also carries dev and ESM builds and
	// source maps, several times the size, none of which is served.
	keepPrefix = "package/min/vs/"

	maxTarball   = 64 << 20  // the real one is ~18 MB
	maxExtracted = 128 << 20 // total bytes written
	maxFile      = 32 << 20  // any single file
	marker       = ".complete"
)

// Dir is where this version lives. The version is in the path so a future
// bump installs beside the old one rather than half-overwriting it.
func Dir(home string) string {
	return filepath.Join(state.Dir(home), "monaco", Version)
}

// Installed reports whether a complete install is present. The marker is
// written last, so an interrupted install reads as absent, not as broken.
func Installed(home string) bool {
	_, err := os.Stat(filepath.Join(Dir(home), marker))
	return err == nil
}

// Install downloads, verifies and unpacks Monaco. It is safe to call again:
// a finished install returns at once, and a previous partial one is replaced.
func Install(home string) error {
	if Installed(home) {
		return nil
	}
	dest := Dir(home)
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return serr.Wrap(err, "could not create monaco directory")
	}

	// Download to a file rather than streaming into tar: the hash has to be
	// checked over the *whole* archive before a single byte of it is
	// trusted enough to parse.
	tgz, err := os.CreateTemp(filepath.Dir(dest), "download-*.tgz")
	if err != nil {
		return serr.Wrap(err, "could not create temp file")
	}
	defer os.Remove(tgz.Name())
	defer tgz.Close()

	sum, err := download(TarballURL, tgz)
	if err != nil {
		return err
	}
	if sum != PinnedSHA256 {
		return serr.New("downloaded Monaco does not match the pinned hash; nothing was installed",
			"want", PinnedSHA256, "got", sum)
	}
	if _, err := tgz.Seek(0, io.SeekStart); err != nil {
		return serr.Wrap(err, "could not rewind download")
	}

	// Unpack beside the final location and rename, so dest either does not
	// exist or is complete.
	staging := dest + ".partial"
	_ = os.RemoveAll(staging)
	if err := extract(tgz, staging); err != nil {
		_ = os.RemoveAll(staging)
		return err
	}
	if err := os.WriteFile(filepath.Join(staging, marker), []byte(PinnedSHA256+"\n"), 0o644); err != nil {
		_ = os.RemoveAll(staging)
		return serr.Wrap(err, "could not finish install")
	}
	_ = os.RemoveAll(dest)
	if err := os.Rename(staging, dest); err != nil {
		_ = os.RemoveAll(staging)
		return serr.Wrap(err, "could not move install into place")
	}
	return nil
}

// download streams url into w and returns the SHA-256 of what was written.
func download(url string, w io.Writer) (string, error) {
	client := &http.Client{Timeout: 3 * time.Minute}
	resp, err := client.Get(url)
	if err != nil {
		return "", serr.Wrap(err, "could not download Monaco", "url", url)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", serr.New("could not download Monaco", "url", url, "status", resp.Status)
	}
	h := sha256.New()
	// One byte over the cap, so "exactly at the cap" and "too big" differ.
	n, err := io.Copy(io.MultiWriter(w, h), io.LimitReader(resp.Body, maxTarball+1))
	if err != nil {
		return "", serr.Wrap(err, "download interrupted", "url", url)
	}
	if n > maxTarball {
		return "", serr.New("download is larger than expected; refusing it", "url", url)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// extract unpacks the keepPrefix subtree of a gzipped tar into dest/vs.
//
// The hash check already establishes that these are the bytes npm published,
// so the defences here are a second line, in case a future Version bump pins
// an archive nobody inspected: every entry name is cleaned and must stay
// under keepPrefix (no "../", no absolute paths); only regular files are
// written — a symlink or hardlink entry could otherwise point outside dest
// and turn a later write into an arbitrary-file overwrite; and sizes are
// capped so a decompression bomb stops early.
func extract(r io.Reader, dest string) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return serr.Wrap(err, "not a gzip archive")
	}
	defer gz.Close()
	tr := tar.NewReader(gz)

	var total int64
	files := 0
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return serr.Wrap(err, "corrupt archive")
		}
		// path, not filepath: tar names use forward slashes on every OS.
		name := path.Clean(hdr.Name)
		// Clean has already resolved any "../", so a name that still starts
		// with keepPrefix really is inside it; one that climbed out no
		// longer matches and is skipped like any other unwanted entry.
		if !strings.HasPrefix(name, keepPrefix) {
			continue
		}
		rel := strings.TrimPrefix(name, keepPrefix)
		if hdr.Typeflag == tar.TypeDir {
			continue // directories are created as files need them
		}
		if hdr.Typeflag != tar.TypeReg {
			return serr.New("archive contains a non-regular entry; refusing it", "entry", hdr.Name)
		}
		if hdr.Size > maxFile {
			return serr.New("archive entry is larger than expected", "entry", hdr.Name)
		}

		target := filepath.Join(dest, "vs", filepath.FromSlash(rel))
		// Clean removed any ".." above, so this holds; it is asserted
		// anyway because it is the property everything else relies on.
		if back, err := filepath.Rel(filepath.Join(dest, "vs"), target); err != nil || strings.HasPrefix(back, "..") {
			return serr.New("archive entry escapes the install directory", "entry", hdr.Name)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return serr.Wrap(err, "could not create directory", "path", target)
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			return serr.Wrap(err, "could not create file", "path", target)
		}
		n, err := io.Copy(out, io.LimitReader(tr, maxFile+1))
		out.Close()
		if err != nil {
			return serr.Wrap(err, "could not write file", "path", target)
		}
		if total += n; n > maxFile || total > maxExtracted {
			return serr.New("archive expands to more than expected; refusing it")
		}
		files++
	}
	if files == 0 {
		return serr.New("archive did not contain " + keepPrefix)
	}
	return nil
}
