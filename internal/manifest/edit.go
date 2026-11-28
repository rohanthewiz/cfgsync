package manifest

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/rohanthewiz/serr"
)

// This file edits cfgsync.toml without disturbing what a person wrote in it.
//
// The obvious way to change a TOML file — decode, mutate, encode — throws
// away every comment and the hand-made grouping, and the manifest is a
// document people read and edit first and a data file second. So Doc keeps
// the file as text and splits it only as far as needed to find the tables:
//
//	preamble   lines before the first table header
//	segment    header   "[machines.x]" or "[[item]]"
//	           body     the table's lines, up to the first blank line
//	           tail     everything after that until the next header:
//	                    blank lines and the *next* table's leading comments
//
//	# ── Machines ──            ┐ preamble
//	                            ┘
//	[machines.MacBook-Air]      ─ header  ┐
//	tags = ["personal"]         ─ body    │ segment 0
//	                            ┐ tail    │
//	# git — shared config       ┘         ┘
//	[[item]]                    ─ header  ┐ segment 1
//	src = "git/.gitconfig"      ─ body    ...
//
// An edit regenerates one segment's header or body and nothing else, so
// String() of an unedited Doc is byte-for-byte the file it was parsed from.
// That property is the contract, and edit_test.go checks it against the real
// manifest.
//
// Comments belong to the tail of the segment *before* the table they
// describe. The consequence is deliberate: deleting a table never deletes a
// comment. A stray comment is a small mess a person can see and remove; a
// silently deleted explanation is not recoverable by looking.

type segKind int

const (
	segOther   segKind = iota // a table this editor does not manage; passed through
	segMachine                // [machines.<name>]
	segItem                   // [[item]]
)

type segment struct {
	kind   segKind
	name   string // machine name, for segMachine
	header string
	body   []string
	tail   []string
}

// Doc is an editable manifest.
type Doc struct {
	preamble []string
	segs     []segment
	// finalNewline records whether the file ended in "\n", so writing back
	// does not add or drop one.
	finalNewline bool
}

var (
	// A table header alone on its line, optionally followed by a comment.
	// The name must start with a letter or underscore, which is what stops
	// a line of a multi-line array — `["a", "b"]` — being taken for one.
	reHeader  = regexp.MustCompile(`^\s*(\[\[?)\s*([A-Za-z_][^\]]*?)\s*\]\]?\s*(#.*)?$`)
	reBareKey = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
)

// ParseDoc splits manifest text into a Doc.
func ParseDoc(raw []byte) *Doc {
	text := string(raw)
	d := &Doc{finalNewline: strings.HasSuffix(text, "\n")}
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	if text == "" {
		lines = nil
	}

	inBody := false // between a header and the first blank line after it
	for _, ln := range lines {
		if m := reHeader.FindStringSubmatch(ln); m != nil {
			seg := segment{header: ln}
			switch {
			case m[1] == "[[" && m[2] == "item":
				seg.kind = segItem
			case m[1] == "[" && strings.HasPrefix(m[2], "machines."):
				seg.kind = segMachine
				seg.name = strings.Trim(strings.TrimPrefix(m[2], "machines."), `"`)
			}
			d.segs = append(d.segs, seg)
			inBody = true
			continue
		}
		if len(d.segs) == 0 {
			d.preamble = append(d.preamble, ln)
			continue
		}
		cur := &d.segs[len(d.segs)-1]
		if inBody && strings.TrimSpace(ln) == "" {
			inBody = false
		}
		if inBody {
			cur.body = append(cur.body, ln)
		} else {
			cur.tail = append(cur.tail, ln)
		}
	}
	return d
}

// LoadDoc reads the manifest at repoRoot for editing.
func LoadDoc(repoRoot string) (*Doc, error) {
	path := filepath.Join(repoRoot, FileName)
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, serr.Wrap(err, "could not read manifest", "path", path)
	}
	return ParseDoc(raw), nil
}

// String reassembles the file.
func (d *Doc) String() string {
	var lines []string
	lines = append(lines, d.preamble...)
	for _, s := range d.segs {
		lines = append(lines, s.header)
		lines = append(lines, s.body...)
		lines = append(lines, s.tail...)
	}
	out := strings.Join(lines, "\n")
	if d.finalNewline && len(lines) > 0 {
		out += "\n"
	}
	return out
}

// Save validates the edited text and only then replaces the file.
//
// Validation is the full load path plus a Select for every machine, because
// the mistakes an edit can introduce are of both kinds: text that no longer
// parses, and a manifest that parses but is inconsistent (two items tied on
// one dst). Either way the file on disk is left exactly as it was.
//
// The write goes to a temp file in the same directory and is renamed into
// place, so a crash mid-write cannot leave a truncated manifest — which
// would stop every cfgsync command, including the one needed to fix it.
func (d *Doc) Save(repoRoot string) error {
	text := d.String()
	m, err := Parse([]byte(text))
	if err != nil {
		return serr.Wrap(err, "edit would produce an invalid manifest; nothing written")
	}
	for name := range m.Machines {
		if _, err := m.Select(name); err != nil {
			return serr.Wrap(err, "edit would make the manifest inconsistent; nothing written", "machine", name)
		}
	}
	if _, err := m.Select(""); err != nil { // the undescribed-machine case
		return serr.Wrap(err, "edit would make the manifest inconsistent; nothing written")
	}

	path := filepath.Join(repoRoot, FileName)
	mode := os.FileMode(0o644)
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}
	tmp, err := os.CreateTemp(repoRoot, ".cfgsync.toml.*")
	if err != nil {
		return serr.Wrap(err, "could not create temp file for manifest")
	}
	defer os.Remove(tmp.Name()) // no-op once renamed
	if _, err := tmp.WriteString(text); err != nil {
		tmp.Close()
		return serr.Wrap(err, "could not write manifest")
	}
	if err := tmp.Close(); err != nil {
		return serr.Wrap(err, "could not write manifest")
	}
	if err := os.Chmod(tmp.Name(), mode); err != nil {
		return serr.Wrap(err, "could not set manifest permissions")
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return serr.Wrap(err, "could not replace manifest", "path", path)
	}
	return nil
}

// ── rendering ────────────────────────────────────────────────────────────

func tomlList(vals []string) string {
	q := make([]string, len(vals))
	for i, v := range vals {
		q[i] = tomlString(v)
	}
	return "[" + strings.Join(q, ", ") + "]"
}

// tomlString renders a TOML basic string. %q is Go's quoting, which agrees
// with TOML's for printable text and for the \t \n \" \\ escapes; the two
// differ on other control characters, which have no business in a path or a
// tag, and Save's re-parse would catch the result if one ever got here.
func tomlString(s string) string { return fmt.Sprintf("%q", s) }

func itemBody(it Item) []string {
	body := []string{"src = " + tomlString(it.Src), "dst = " + tomlString(it.Dst)}
	for _, kv := range []struct {
		key  string
		vals []string
	}{{"tags", it.Tags}, {"only", it.Only}, {"except", it.Except}} {
		if len(kv.vals) > 0 {
			body = append(body, kv.key+" = "+tomlList(kv.vals))
		}
	}
	return body
}

func machineHeader(name string) string {
	if reBareKey.MatchString(name) {
		return "[machines." + name + "]"
	}
	return "[machines." + tomlString(name) + "]"
}

// keepComments returns the comment lines of a body. When a body is
// regenerated its key lines are replaced wholesale, but a note someone left
// between them is carried over (after the keys) rather than dropped.
func keepComments(body []string) []string {
	var out []string
	for _, ln := range body {
		if strings.HasPrefix(strings.TrimSpace(ln), "#") {
			out = append(out, ln)
		}
	}
	return out
}

// ── lookups ──────────────────────────────────────────────────────────────

// itemSeg maps an item index (its position among [[item]] tables, which is
// also its index in Manifest.Items) to a segment index.
func (d *Doc) itemSeg(index int) (int, error) {
	n := 0
	for i, s := range d.segs {
		if s.kind == segItem {
			if n == index {
				return i, nil
			}
			n++
		}
	}
	return 0, serr.NewF("no item %d in the manifest (it has %d)", index, n)
}

func (d *Doc) machineSeg(name string) (int, bool) {
	for i, s := range d.segs {
		if s.kind == segMachine && s.name == name {
			return i, true
		}
	}
	return 0, false
}

// ── edits ────────────────────────────────────────────────────────────────

// UpdateItem replaces the fields of item index.
func (d *Doc) UpdateItem(index int, it Item) error {
	i, err := d.itemSeg(index)
	if err != nil {
		return err
	}
	d.segs[i].body = append(itemBody(it), keepComments(d.segs[i].body)...)
	return nil
}

// DeleteItem removes item index. Its tail (blank lines, the next table's
// comments) is handed to the previous segment so nothing else moves.
func (d *Doc) DeleteItem(index int) error {
	i, err := d.itemSeg(index)
	if err != nil {
		return err
	}
	d.removeSeg(i)
	return nil
}

// AddItem appends an [[item]] at the end of the file.
func (d *Doc) AddItem(it Item) {
	d.ensureBlankLineAtEnd()
	d.segs = append(d.segs, segment{kind: segItem, header: "[[item]]", body: itemBody(it)})
	d.finalNewline = true
}

// SetMachineTags replaces a machine's tags.
func (d *Doc) SetMachineTags(name string, tags []string) error {
	i, ok := d.machineSeg(name)
	if !ok {
		return serr.New("no such machine in the manifest", "machine", name)
	}
	d.segs[i].body = append([]string{"tags = " + tomlList(tags)}, keepComments(d.segs[i].body)...)
	return nil
}

// AddMachine inserts a machine after the last existing one, so the
// machines stay together at the top of the file as the layout intends.
func (d *Doc) AddMachine(name string, tags []string) error {
	if name == "" {
		return serr.New("machine name is required")
	}
	if _, exists := d.machineSeg(name); exists {
		return serr.New("machine already exists", "machine", name)
	}
	seg := segment{kind: segMachine, name: name, header: machineHeader(name),
		body: []string{"tags = " + tomlList(tags)}}

	last := -1
	for i, s := range d.segs {
		if s.kind == segMachine {
			last = i
		}
	}
	if last < 0 {
		// No machines yet: go before the first table, after the preamble.
		seg.tail = []string{""}
		d.segs = slices.Insert(d.segs, 0, seg)
		return nil
	}
	// The previous machine's tail holds the blank line(s) and whatever
	// comments introduce the next section. The new table takes that tail
	// over, and the previous one is left with a single separating blank.
	seg.tail = d.segs[last].tail
	d.segs[last].tail = []string{""}
	if len(seg.tail) == 0 {
		seg.tail = nil
	}
	d.segs = slices.Insert(d.segs, last+1, seg)
	return nil
}

// RenameMachine renames a machine and every `only`/`except` reference to
// it. Updating the references is what makes this a rename rather than a
// delete-and-add that would silently detach the machine's overrides.
func (d *Doc) RenameMachine(oldName, newName string) error {
	i, ok := d.machineSeg(oldName)
	if !ok {
		return serr.New("no such machine in the manifest", "machine", oldName)
	}
	if newName == "" {
		return serr.New("machine name is required")
	}
	if _, exists := d.machineSeg(newName); exists {
		return serr.New("machine already exists", "machine", newName)
	}
	m, err := Parse([]byte(d.String()))
	if err != nil {
		return err
	}
	d.segs[i].name, d.segs[i].header = newName, machineHeader(newName)

	swap := func(list []string) ([]string, bool) {
		j := slices.Index(list, oldName)
		if j < 0 {
			return list, false
		}
		out := slices.Clone(list)
		out[j] = newName
		return out, true
	}
	for idx, it := range m.Items {
		var a, b bool
		it.Only, a = swap(it.Only)
		it.Except, b = swap(it.Except)
		if a || b {
			if err := d.UpdateItem(idx, it); err != nil {
				return err
			}
		}
	}
	return nil
}

// DeleteMachine removes a machine's table. References to it in `only` or
// `except` are left alone: they are harmless (they match nothing), and they
// are the record of intent if the machine comes back.
func (d *Doc) DeleteMachine(name string) error {
	i, ok := d.machineSeg(name)
	if !ok {
		return serr.New("no such machine in the manifest", "machine", name)
	}
	d.removeSeg(i)
	return nil
}

// removeSeg drops segment i, giving its tail to whatever precedes it. Where
// that leaves two blank lines touching, one is dropped, so a delete does not
// leave a widening gap behind.
func (d *Doc) removeSeg(i int) {
	tail := d.segs[i].tail
	prev := &d.preamble
	if i > 0 {
		prev = &d.segs[i-1].tail
	}
	if n := len(*prev); n > 0 && len(tail) > 0 &&
		strings.TrimSpace((*prev)[n-1]) == "" && strings.TrimSpace(tail[0]) == "" {
		tail = tail[1:]
	}
	*prev = append(*prev, tail...)
	d.segs = slices.Delete(d.segs, i, i+1)
}

// ensureBlankLineAtEnd makes sure an appended table is separated from
// whatever currently ends the file.
func (d *Doc) ensureBlankLineAtEnd() {
	endsBlank := func(lines []string) bool {
		return len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == ""
	}
	if len(d.segs) == 0 {
		if len(d.preamble) > 0 && !endsBlank(d.preamble) {
			d.preamble = append(d.preamble, "")
		}
		return
	}
	if s := &d.segs[len(d.segs)-1]; !endsBlank(s.tail) {
		s.tail = append(s.tail, "")
	}
}
