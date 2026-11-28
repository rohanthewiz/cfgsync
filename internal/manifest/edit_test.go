package manifest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// realManifest is a manifest written the way people write them — banner
// comments, a placeholder machine with a trailing comment and a multi-line
// array, a quoted machine name, trailing comments on keys, blank-line runs,
// a closing comment — since that is what the editor exists to not damage.
// It lives in testdata rather than being any one person's real manifest, so
// the tests run the same in every checkout.
func realManifest(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "demanding.toml"))
	if err != nil {
		t.Fatalf("fixture missing: %v", err)
	}
	return raw
}

// The editor's contract: parsing and reassembling changes nothing.
func TestDocRoundTripIsExact(t *testing.T) {
	cases := map[string]string{
		"real":             string(realManifest(t)),
		"empty":            "",
		"no final newline": "[[item]]\nsrc = \"a\"\ndst = \"~/a\"",
		"comments only":    "# nothing here yet\n\n",
		"crlf-free oddities": "# top\n\n\n[machines.a]   # trailing comment\ntags = []\n\n\n\n# about b\n" +
			"[machines.\"b c\"]\ntags = [\n  \"x\",\n  \"y\",\n]\n[[item]]\nsrc=\"s\"\ndst=\"~/d\"\n",
	}
	for name, text := range cases {
		if got := ParseDoc([]byte(text)).String(); got != text {
			t.Errorf("%s: round trip changed the text\n--- want\n%s\n--- got\n%s", name, text, got)
		}
	}
}

// Every table of the real manifest must be found, in order, or item indexes
// would not line up with Manifest.Items.
func TestDocSegmentsMatchParsedManifest(t *testing.T) {
	raw := realManifest(t)
	m, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	d := ParseDoc(raw)
	items, machines := 0, 0
	for _, s := range d.segs {
		switch s.kind {
		case segItem:
			// The body must carry this item's own src, proving the index maps.
			if want := `src = "` + m.Items[items].Src + `"`; !strings.Contains(strings.Join(s.body, "\n"), want) {
				t.Errorf("item %d: body lacks %s", items, want)
			}
			items++
		case segMachine:
			if _, ok := m.Machines[s.name]; !ok {
				t.Errorf("segment names machine %q, which the parser did not find", s.name)
			}
			machines++
		}
	}
	if items != len(m.Items) || machines != len(m.Machines) {
		t.Errorf("found %d items/%d machines, parser has %d/%d", items, machines, len(m.Items), len(m.Machines))
	}
}

// diffLines returns the lines present in one text and not the other, which
// is how these tests assert "only the intended lines changed".
func diffLines(before, after string) (removed, added []string) {
	count := map[string]int{}
	for _, l := range strings.Split(before, "\n") {
		count[l]++
	}
	for _, l := range strings.Split(after, "\n") {
		if count[l] > 0 {
			count[l]--
		} else {
			added = append(added, l)
		}
	}
	for l, n := range count {
		for ; n > 0; n-- {
			removed = append(removed, l)
		}
	}
	return
}

func TestUpdateItemTouchesOnlyThatItem(t *testing.T) {
	raw := realManifest(t)
	m, _ := Parse(raw)
	d := ParseDoc(raw)

	// Find the work layer item and retag it.
	idx := -1
	for i, it := range m.Items {
		if it.Src == "shell/layers/work" {
			idx = i
		}
	}
	if idx < 0 {
		t.Skip("fixture item not in manifest")
	}
	it := m.Items[idx]
	it.Tags = []string{"work", "mac"}
	if err := d.UpdateItem(idx, it); err != nil {
		t.Fatal(err)
	}

	removed, added := diffLines(string(raw), d.String())
	if len(removed) != 1 || len(added) != 1 || added[0] != `tags = ["work", "mac"]` {
		t.Fatalf("expected exactly one line to change\nremoved: %q\nadded:   %q", removed, added)
	}
	m2, err := Parse([]byte(d.String()))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(m2.Items[idx].Tags, ","); got != "work,mac" {
		t.Errorf("tags after edit = %q", got)
	}
}

func TestDeleteItemKeepsComments(t *testing.T) {
	raw := realManifest(t)
	m, _ := Parse(raw)
	d := ParseDoc(raw)
	if err := d.DeleteItem(0); err != nil {
		t.Fatal(err)
	}
	after := d.String()

	// No comment line may disappear, whichever table it sat above.
	for _, l := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "#") && !strings.Contains(after, l) {
			t.Errorf("comment lost by delete: %q", l)
		}
	}
	m2, err := Parse([]byte(after))
	if err != nil {
		t.Fatalf("manifest no longer parses after delete: %v", err)
	}
	if len(m2.Items) != len(m.Items)-1 || m2.Items[0].Src != m.Items[1].Src {
		t.Errorf("wrong item deleted: now %d items, first is %q", len(m2.Items), m2.Items[0].Src)
	}
	if strings.Contains(after, "\n\n\n") && !strings.Contains(string(raw), "\n\n\n") {
		t.Error("delete left a double blank line behind")
	}
}

func TestMachineEdits(t *testing.T) {
	text := "# machines\n[machines.home]\ntags = [\"personal\"]\n\n# items follow\n" +
		"[[item]]\nsrc = \"a\"\ndst = \"~/a\"\nonly = [\"home\"]\n"
	d := ParseDoc([]byte(text))

	if err := d.AddMachine("work mac", []string{"work"}); err != nil {
		t.Fatal(err)
	}
	if err := d.SetMachineTags("home", []string{"personal", "mac"}); err != nil {
		t.Fatal(err)
	}
	if err := d.RenameMachine("home", "air"); err != nil {
		t.Fatal(err)
	}
	out := d.String()
	m, err := Parse([]byte(out))
	if err != nil {
		t.Fatalf("result does not parse: %v\n%s", err, out)
	}

	if got := strings.Join(m.Machines["air"].Tags, ","); got != "personal,mac" {
		t.Errorf("air tags = %q", got)
	}
	// A name with a space has to be written as a quoted key to survive.
	if got := strings.Join(m.Machines["work mac"].Tags, ","); got != "work" {
		t.Errorf("quoted-name machine tags = %q", got)
	}
	// The rename must follow into `only`, or the override silently detaches.
	if got := strings.Join(m.Items[0].Only, ","); got != "air" {
		t.Errorf("item only = %q, want air", got)
	}
	// New machine sits with the machines, before the items' comment.
	if strings.Index(out, "work mac") > strings.Index(out, "# items follow") {
		t.Errorf("new machine was not inserted among the machines:\n%s", out)
	}
	if _, stillThere := m.Machines["home"]; stillThere {
		t.Error("old machine name still present")
	}

	if err := d.DeleteMachine("work mac"); err != nil {
		t.Fatal(err)
	}
	if m, _ := Parse([]byte(d.String())); len(m.Machines) != 1 {
		t.Errorf("after delete: %d machines", len(m.Machines))
	}
}

func TestSaveRefusesInvalidAndLeavesFileAlone(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	orig := "[[item]]\nsrc = \"a\"\ndst = \"~/a\"\n"
	if err := os.WriteFile(path, []byte(orig), 0o600); err != nil {
		t.Fatal(err)
	}

	// A second untagged item on the same dst parses fine but ties in Select.
	d, _ := LoadDoc(dir)
	d.AddItem(Item{Src: "b", Dst: "~/a"})
	if err := d.Save(dir); err == nil {
		t.Fatal("Save accepted a manifest with a dst tie")
	}
	if got, _ := os.ReadFile(path); string(got) != orig {
		t.Error("a refused Save modified the file")
	}

	// A valid edit is written, with the file's permissions kept.
	d, _ = LoadDoc(dir)
	d.AddItem(Item{Src: "b", Dst: "~/b", Tags: []string{"x"}})
	if err := d.Save(dir); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Errorf("permissions changed to %v", fi.Mode().Perm())
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".cfgsync.toml.*")); len(left) > 0 {
		t.Errorf("temp files left behind: %v", left)
	}
}
