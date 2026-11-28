package manifest

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rohanthewiz/cfgsync/internal/version"
	"github.com/rohanthewiz/serr"
)

// fixture mirrors the shapes used in the real manifest: an untagged item, a
// tagged one, and a per-machine override sharing a dst with a tagged item.
func fixture() *Manifest {
	return &Manifest{
		Machines: map[string]Machine{
			"home": {Tags: []string{"personal", "micro"}},
			"work": {Tags: []string{"work", "micro"}},
		},
		Items: []Item{
			{Src: "git/.gitconfig", Dst: "~/.gitconfig"},
			{Src: "shell/layers/work", Dst: "~/l/work", Tags: []string{"work"}},
			{Src: "micro/settings.json", Dst: "~/.config/micro/settings.json", Tags: []string{"micro"}},
			{Src: "micro/work/settings.json", Dst: "~/.config/micro/settings.json", Only: []string{"work"}},
		},
	}
}

func applied(t *testing.T, m *Manifest, machine string) []string {
	t.Helper()
	ds, err := m.Select(machine)
	if err != nil {
		t.Fatalf("Select(%q): %v", machine, err)
	}
	var srcs []string
	for _, d := range ds {
		if d.Applies {
			srcs = append(srcs, d.Item.Src)
		}
	}
	return srcs
}

func TestSelect(t *testing.T) {
	cases := map[string]string{
		"home": "git/.gitconfig micro/settings.json",
		// The `only` item must displace the tagged one on the same dst.
		"work": "git/.gitconfig shell/layers/work micro/work/settings.json",
		// An undescribed machine gets the untagged base and nothing else.
		"stranger": "git/.gitconfig",
	}
	for machine, want := range cases {
		if got := strings.Join(applied(t, fixture(), machine), " "); got != want {
			t.Errorf("%s: got %q, want %q", machine, got, want)
		}
	}
}

func TestSelectReasons(t *testing.T) {
	ds, _ := fixture().Select("work")
	if got := ds[2].Reason; got != "overridden by micro/work/settings.json" {
		t.Errorf("override reason = %q", got)
	}
	ds, _ = fixture().Select("home")
	if got := ds[1].Reason; got != `needs tag "work"` {
		t.Errorf("tag reason = %q", got)
	}
}

func TestSelectTieIsAnError(t *testing.T) {
	m := fixture()
	m.Items = append(m.Items, Item{Src: "other/gitconfig", Dst: "~/.gitconfig"})
	if _, err := m.Select("home"); err == nil {
		t.Fatal("two untagged items on one dst should be rejected")
	}
}

func TestExcept(t *testing.T) {
	m := fixture()
	m.Items[0].Except = []string{"home"}
	if got := applied(t, m, "home"); len(got) != 1 || got[0] != "micro/settings.json" {
		t.Errorf("except not honoured: %v", got)
	}
}

func TestLoadRejectsUnknownKeys(t *testing.T) {
	dir := t.TempDir()
	// "tag" (singular) is the realistic typo; silently ignoring it would
	// turn a restricted item into a universal one.
	body := "[[item]]\nsrc = \"a\"\ndst = \"~/a\"\ntag = [\"work\"]\n"
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Load(dir)
	if err == nil {
		t.Fatal("unknown key should fail the load")
	}
	// The other cause — a key from a newer cfgsync — must be named with its
	// fix, since that is the likelier one right after a pull.
	var se *serr.SErr
	if !errors.As(err, &se) || se.FieldsMap()["update"] != version.InstallCmd || se.FieldsMap()["keys"] != "item.tag" {
		t.Errorf("error lacks the key or the update hint: %v", err)
	}
}

func TestAppendItemRoundTrips(t *testing.T) {
	dir := t.TempDir()
	head := "# a comment that must survive\n[[item]]\nsrc = \"a\"\ndst = \"~/a\"\n"
	path := filepath.Join(dir, FileName)
	if err := os.WriteFile(path, []byte(head), 0o644); err != nil {
		t.Fatal(err)
	}
	add := Item{Src: "foo/bar.toml", Dst: "~/.config/foo/bar.toml", Tags: []string{"mac", "work"}}
	if err := AppendItem(dir, add); err != nil {
		t.Fatal(err)
	}
	m, err := Load(dir)
	if err != nil {
		t.Fatalf("appended manifest no longer parses: %v", err)
	}
	got := m.Items[len(m.Items)-1]
	if got.Src != add.Src || got.Dst != add.Dst || strings.Join(got.Tags, ",") != "mac,work" {
		t.Errorf("round trip mismatch: %+v", got)
	}
	raw, _ := os.ReadFile(path)
	if !strings.HasPrefix(string(raw), head) {
		t.Error("existing manifest text was not preserved")
	}
}
