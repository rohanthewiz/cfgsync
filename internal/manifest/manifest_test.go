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
	_, err := m.Select("home")
	if err == nil {
		t.Fatal("two untagged items on one dst should be rejected")
	}
	// Every tied item is named — the error used to name one "and others",
	// leaving the reader to find the rest.
	if msg := err.Error(); !strings.Contains(msg, `items "git/.gitconfig" and "other/gitconfig" claim`) {
		t.Errorf("tie error = %q; want both items named", msg)
	}

	// Three-way, with a less specific item on the same dst that is not part
	// of the tie and so is not named.
	m = fixture()
	m.Items = append(m.Items,
		Item{Src: "a", Dst: "~/x", Tags: []string{"micro"}},
		Item{Src: "b", Dst: "~/x", Tags: []string{"personal"}},
		Item{Src: "c", Dst: "~/x", Tags: []string{"micro", "personal"}},
		Item{Src: "untagged", Dst: "~/x"},
	)
	_, err = m.Select("home")
	if err == nil || !strings.Contains(err.Error(), `items "a", "b" and "c" claim`) || strings.Contains(err.Error(), "untagged") {
		t.Errorf("three-way tie error = %v", err)
	}
}

// A relative dst would be resolved against the working directory, so it is
// refused at parse time; every form the linker anchors is accepted.
func TestParseRequiresAnAnchoredDst(t *testing.T) {
	item := func(dst string) []byte { return []byte("[[item]]\nsrc = \"a\"\ndst = \"" + dst + "\"\n") }
	for _, bad := range []string{"relative/place", "./x", "~user/x", "$HOME/x"} {
		if _, err := Parse(item(bad)); err == nil || !strings.Contains(err.Error(), "must start with ~/ or be an absolute path") {
			t.Errorf("dst %q: got %v, want it refused", bad, err)
		}
	}
	for _, good := range []string{"~/x", "~", "/etc/x"} {
		if _, err := Parse(item(good)); err != nil {
			t.Errorf("dst %q refused: %v", good, err)
		}
	}
}

// Lint reports selectors that match nothing known; a machine known only by
// its heartbeat (or as the machine running the check) is known.
func TestLint(t *testing.T) {
	m := fixture()
	m.Items = append(m.Items,
		Item{Src: "t", Dst: "~/t", Tags: []string{"wrok"}},          // typo for work
		Item{Src: "o", Dst: "~/o", Only: []string{"hom", "laptop"}}, // typo; laptop reports
		Item{Src: "e", Dst: "~/e", Except: []string{"work", "ghost"}, Tags: []string{"micro"}},
	)
	got := m.Lint([]string{"laptop"})
	var lines []string
	for _, is := range got {
		lines = append(lines, is.Src+" "+is.Key+"="+is.Value)
	}
	want := "t tags=wrok, o only=hom, e except=ghost"
	if strings.Join(lines, ", ") != want {
		t.Errorf("Lint = %q, want %q", strings.Join(lines, ", "), want)
	}
	if n := len(fixture().Lint(nil)); n != 0 {
		t.Errorf("the fixture has %d lint issues, want none", n)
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
