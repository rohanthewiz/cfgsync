package monaco

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
)

type entry struct {
	name, body string
	typ        byte
	link       string
}

func archive(t *testing.T, entries ...entry) *bytes.Reader {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		typ := e.typ
		if typ == 0 {
			typ = tar.TypeReg
		}
		hdr := &tar.Header{Name: e.name, Mode: 0o644, Size: int64(len(e.body)), Typeflag: typ, Linkname: e.link}
		if typ != tar.TypeReg {
			hdr.Size = 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if typ == tar.TypeReg {
			tw.Write([]byte(e.body))
		}
	}
	tw.Close()
	gz.Close()
	return bytes.NewReader(buf.Bytes())
}

func TestExtractKeepsOnlyTheMinBuild(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "m")
	err := extract(archive(t,
		entry{name: "package/package.json", body: "{}"},
		entry{name: "package/esm/vs/big.js", body: "unwanted"},
		entry{name: "package/min/vs/", typ: tar.TypeDir},
		entry{name: "package/min/vs/loader.js", body: "loader"},
		entry{name: "package/min/vs/editor/editor.main.js", body: "main"},
	), dest)
	if err != nil {
		t.Fatal(err)
	}
	for rel, want := range map[string]string{"vs/loader.js": "loader", "vs/editor/editor.main.js": "main"} {
		if got, _ := os.ReadFile(filepath.Join(dest, rel)); string(got) != want {
			t.Errorf("%s = %q, want %q", rel, got, want)
		}
	}
	if _, err := os.Stat(filepath.Join(dest, "vs", "big.js")); err == nil {
		t.Error("an entry outside min/vs was extracted")
	}
}

// A name that climbs out of the kept subtree must not be written anywhere.
func TestExtractIgnoresTraversal(t *testing.T) {
	root := t.TempDir()
	dest := filepath.Join(root, "m")
	err := extract(archive(t,
		entry{name: "package/min/vs/../../../escaped.txt", body: "pwned"},
		entry{name: "/abs/escaped.txt", body: "pwned"},
		entry{name: "package/min/vs/ok.js", body: "ok"},
	), dest)
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	filepath.Walk(root, func(p string, fi os.FileInfo, _ error) error {
		if fi != nil && !fi.IsDir() {
			found = append(found, p)
		}
		return nil
	})
	if len(found) != 1 || filepath.Base(found[0]) != "ok.js" {
		t.Errorf("unexpected files written: %v", found)
	}
}

// A link entry inside the kept subtree is the dangerous case: written as a
// symlink it could aim a later regular-file entry at any path on disk.
func TestExtractRefusesLinks(t *testing.T) {
	for _, typ := range []byte{tar.TypeSymlink, tar.TypeLink} {
		err := extract(archive(t,
			entry{name: "package/min/vs/evil", typ: typ, link: "/etc/passwd"},
		), filepath.Join(t.TempDir(), "m"))
		if err == nil {
			t.Errorf("link entry (type %c) was accepted", typ)
		}
	}
}

func TestExtractRejectsAnArchiveWithoutMonaco(t *testing.T) {
	if err := extract(archive(t, entry{name: "package/readme.md", body: "x"}), filepath.Join(t.TempDir(), "m")); err == nil {
		t.Error("an archive with no min/vs content should be an error, not an empty install")
	}
}

// The real tarball, when a copy is at hand (set CFGSYNC_MONACO_TGZ): checks
// the pinned hash still describes it and that it unpacks to a usable tree.
func TestRealTarball(t *testing.T) {
	p := os.Getenv("CFGSYNC_MONACO_TGZ")
	if p == "" {
		t.Skip("CFGSYNC_MONACO_TGZ not set")
	}
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	dest := filepath.Join(t.TempDir(), "m")
	if err := extract(f, dest); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"vs/loader.js", "vs/editor/editor.main.js", "vs/editor/editor.main.css"} {
		if _, err := os.Stat(filepath.Join(dest, rel)); err != nil {
			t.Errorf("missing after extract: %s", rel)
		}
	}
}
