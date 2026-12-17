// Package manifest reads cfgsync.toml and decides which of its items a given
// machine should consume.
//
// The manifest is the only place the machine/item relationship is recorded.
// Everything else in the tool (linking, status, adopt) works from the list
// of Decisions this package produces, so the selection rules live in exactly
// one function (Select) and are unit-testable without touching a filesystem.
package manifest

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/rohanthewiz/cfgsync/internal/version"
	"github.com/rohanthewiz/serr"
)

// FileName is the manifest's name at the repo root. It doubles as the marker
// used to recognise a config repo when walking up from the working directory.
const FileName = "cfgsync.toml"

// Machine is one entry under [machines.<name>].
type Machine struct {
	Tags []string `toml:"tags"`
}

// Item is one [[item]] block: a repo path and where it is linked.
type Item struct {
	Src    string   `toml:"src"`    // path relative to the repo root
	Dst    string   `toml:"dst"`    // destination; a leading ~ means $HOME
	Tags   []string `toml:"tags"`   // machine must carry ALL of these
	Only   []string `toml:"only"`   // if set, machine name must be listed
	Except []string `toml:"except"` // machine name must not be listed
}

// Manifest is the parsed file.
type Manifest struct {
	Machines map[string]Machine `toml:"machines"`
	Items    []Item             `toml:"item"`
}

// Load parses the manifest at repoRoot and validates the parts that do not
// depend on which machine is asking.
func Load(repoRoot string) (*Manifest, error) {
	path := filepath.Join(repoRoot, FileName)
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, serr.Wrap(err, "could not read manifest", "path", path)
	}
	m, err := Parse(raw)
	if err != nil {
		return nil, serr.Wrap(err, "invalid manifest", "path", path)
	}
	return m, nil
}

// Parse decodes and validates manifest text. It is separate from Load so the
// editor (edit.go) can check a modified manifest in memory and refuse to
// write one that would not load.
func Parse(raw []byte) (*Manifest, error) {
	var m Manifest
	md, err := toml.Decode(string(raw), &m)
	if err != nil {
		return nil, err
	}
	// A misspelt key ("tag" for "tags") would otherwise be dropped silently
	// and turn a restricted item into one that applies everywhere — the
	// worst direction for a typo to fail in. Reject instead.
	if und := md.Undecoded(); len(und) > 0 {
		keys := make([]string, len(und))
		for i, k := range und {
			keys[i] = k.String()
		}
		// The two causes need opposite fixes, so the message names both: a
		// typo is fixed in the manifest, while a key a newer cfgsync wrote
		// (from another machine) is fixed by updating this one — and the
		// second is the likelier when the manifest was just pulled.
		return nil, serr.New("unknown keys in manifest: a typo, or a key from a newer cfgsync than this one",
			"keys", strings.Join(keys, ", "),
			"update", version.InstallCmd)
	}
	for i, it := range m.Items {
		if it.Src == "" || it.Dst == "" {
			return nil, serr.NewF("item %d: src and dst are both required", i+1)
		}
		// Keep src inside the repo. An absolute or ../ path would make
		// "the repo is the sum of things" untrue.
		if filepath.IsAbs(it.Src) || strings.HasPrefix(filepath.Clean(it.Src), "..") {
			return nil, serr.NewF("item %d: src %q must be a path inside the repo", i+1, it.Src)
		}
		// A dst means one place on every machine, so it is anchored at home
		// or at the root. A relative one ("relative/place") would be taken
		// relative to whatever directory cfgsync was run from, and so would
		// put the link somewhere different on every run. "~user/…" is
		// refused with it: the linker expands only "~" and "~/".
		if !dstAnchored(it.Dst) {
			return nil, serr.NewF("item %d: dst %q must start with ~/ or be an absolute path", i+1, it.Dst)
		}
	}
	return &m, nil
}

// dstAnchored reports a dst in one of the forms linker.ExpandDst resolves
// to an absolute path: "~", "~/…", or absolute.
func dstAnchored(dst string) bool {
	return dst == "~" || strings.HasPrefix(dst, "~/") || filepath.IsAbs(dst)
}

// Decision is the outcome of evaluating one item for one machine.
type Decision struct {
	Item    Item
	Applies bool
	// Reason explains a skip in words meant for the status listing,
	// e.g. `needs tag "work"`. Empty when Applies is true.
	Reason string
	// Overridden marks a skip caused by a more specific item winning the
	// same dst. The distinction matters to pruning: the destination of an
	// overridden item is legitimately occupied by the winner's link, while
	// the destination of any other skipped item should be empty.
	Overridden bool
}

// specificity ranks how narrowly an item is targeted. When two applicable
// items want the same destination the higher rank wins, which is what lets
// a per-machine override sit beside the generic item it replaces.
func specificity(it Item) int {
	switch {
	case len(it.Only) > 0:
		return 2
	case len(it.Tags) > 0:
		return 1
	default:
		return 0
	}
}

// Select evaluates every item for the named machine. The result keeps the
// manifest's order and includes skipped items, because status wants to show
// what this machine is *not* consuming as well as what it is.
//
// The flow per item:
//
//	except lists machine? ──yes──▶ skip
//	only set, machine absent? ───▶ skip
//	any required tag missing? ───▶ skip
//	otherwise ───────────────────▶ candidate
//
// then, among candidates sharing a dst, keep the most specific; an equal
// top rank is an error.
func (m *Manifest) Select(machine string) ([]Decision, error) {
	tags := m.Machines[machine].Tags // zero value (no tags) for an unknown machine

	out := make([]Decision, len(m.Items))
	byDst := map[string][]int{} // cleaned dst -> indexes of applicable items

	for i, it := range m.Items {
		d := Decision{Item: it}
		switch {
		case slices.Contains(it.Except, machine):
			d.Reason = "excluded on this machine"
		case len(it.Only) > 0 && !slices.Contains(it.Only, machine):
			d.Reason = "only for " + strings.Join(it.Only, ", ")
		default:
			if missing := missingTags(it.Tags, tags); len(missing) > 0 {
				d.Reason = "needs tag " + quoteJoin(missing)
			} else {
				d.Applies = true
				key := filepath.Clean(it.Dst)
				byDst[key] = append(byDst[key], i)
			}
		}
		out[i] = d
	}

	// Resolve destinations claimed more than once. Iterate in sorted order
	// so that a conflict error is the same one on every run.
	dsts := make([]string, 0, len(byDst))
	for dst := range byDst {
		dsts = append(dsts, dst)
	}
	sort.Strings(dsts)

	for _, dst := range dsts {
		idxs := byDst[dst]
		if len(idxs) < 2 {
			continue
		}
		// The winner is the most specific item. Every item sharing the top
		// rank is collected, not just the first two, so a tie error names
		// all the items that have to be told apart.
		top := -1
		var tied []int
		for _, i := range idxs {
			switch s := specificity(m.Items[i]); {
			case s > top:
				top, tied = s, []int{i}
			case s == top:
				tied = append(tied, i)
			}
		}
		if len(tied) > 1 {
			srcs := make([]string, len(tied))
			for k, i := range tied {
				srcs[k] = fmt.Sprintf("%q", m.Items[i].Src)
			}
			return nil, serr.NewF("items %s claim %s with equal specificity; "+
				"narrow one with `only` or `except`", andJoin(srcs), dst)
		}
		best := tied[0]
		for _, i := range idxs {
			if i != best {
				out[i].Applies = false
				out[i].Overridden = true
				out[i].Reason = "overridden by " + m.Items[best].Src
			}
		}
	}
	return out, nil
}

// andJoin lists words as prose: "a", "a and b", "a, b and c".
func andJoin(ss []string) string {
	if len(ss) < 2 {
		return strings.Join(ss, "")
	}
	return strings.Join(ss[:len(ss)-1], ", ") + " and " + ss[len(ss)-1]
}

// LintIssue is a selector that matches nothing the manifest knows of. It is
// not an error — the manifest loads and applies — but each one is most
// likely a typo, and a typo in a selector fails silently: the item quietly
// applies nowhere, or applies to a machine it was meant to skip.
type LintIssue struct {
	Index int    // the item's position in the manifest
	Src   string // the item's src, to name it
	Key   string // "tags", "only" or "except"
	Value string // the tag or machine name that matches nothing
}

// Lint finds the selectors that cannot be what was meant:
//
//	tags    a tag no [machines] entry carries: the item applies nowhere
//	        (only a machine with an entry has tags at all)
//	only    a machine name that is not known: the item reaches no machine
//	except  …or excludes none
//
// known lists the machine names that exist besides the [machines] entries:
// those that report a heartbeat, and the machine running the check. A
// machine with no entry still matches only/except by its name, so a name is
// unknown only when nothing at all goes by it.
func (m *Manifest) Lint(known []string) []LintIssue {
	machines := map[string]bool{}
	tags := map[string]bool{}
	for name, mach := range m.Machines {
		machines[name] = true
		for _, t := range mach.Tags {
			tags[t] = true
		}
	}
	for _, name := range known {
		machines[name] = true
	}

	var out []LintIssue
	for i, it := range m.Items {
		check := func(key string, values []string, ok map[string]bool) {
			for _, v := range values {
				if !ok[v] {
					out = append(out, LintIssue{Index: i, Src: it.Src, Key: key, Value: v})
				}
			}
		}
		check("tags", it.Tags, tags)
		check("only", it.Only, machines)
		check("except", it.Except, machines)
	}
	return out
}

func missingTags(need, have []string) []string {
	var missing []string
	for _, t := range need {
		if !slices.Contains(have, t) {
			missing = append(missing, t)
		}
	}
	return missing
}

func quoteJoin(ss []string) string {
	q := make([]string, len(ss))
	for i, s := range ss {
		q[i] = fmt.Sprintf("%q", s)
	}
	return strings.Join(q, ", ")
}

// AppendItem adds an [[item]] block to the end of the manifest file,
// leaving every existing byte — comments and grouping included — as it was.
// See edit.go for how.
func AppendItem(repoRoot string, it Item) error {
	doc, err := LoadDoc(repoRoot)
	if err != nil {
		return err
	}
	doc.AddItem(it)
	return doc.Save(repoRoot)
}
