package core

import (
	"strings"
	"testing"

	"github.com/rohanthewiz/cfgsync/internal/manifest"
)

// manifestChecks warns about a tag no machine carries and a machine name
// nothing goes by, and passes when every selector matches something —
// including this machine's own name, registered or not.
func TestManifestChecks(t *testing.T) {
	e := sandboxEnv(t) // machine "box", tags ["x"]
	byName := func() map[string]Check {
		out := map[string]Check{}
		for _, c := range manifestChecks(e) {
			out[c.Name] = c
		}
		return out
	}
	for _, c := range byName() {
		if c.Level != CheckOK {
			t.Errorf("sandbox manifest: %s = %v (%s)", c.Name, c.Level, c.Detail)
		}
	}

	e.Man.Items = append(e.Man.Items,
		manifest.Item{Src: "cmds", Dst: "~/typo", Tags: []string{"xx"}},
		manifest.Item{Src: "cmds", Dst: "~/only", Only: []string{"bx", "box"}},
	)
	got := byName()
	tags, names := got["Every tag an item needs is on some machine"], got["Every machine an item names exists"]
	if tags.Level != CheckWarn || !strings.Contains(tags.Detail, `cmds needs tag "xx"; no machine carries it`) {
		t.Errorf("tag check = %v: %s", tags.Level, tags.Detail)
	}
	if names.Level != CheckWarn || !strings.Contains(names.Detail, `cmds: only "bx"`) || strings.Contains(names.Detail, `"box"`) {
		t.Errorf("machine check = %v: %s", names.Level, names.Detail)
	}

	// This machine is known by its name even without a [machines] entry.
	e.Machine = "unregistered"
	e.Man.Items[len(e.Man.Items)-1].Only = []string{"unregistered"}
	if c := byName()["Every machine an item names exists"]; c.Level != CheckOK {
		t.Errorf("this machine's own name was reported: %s", c.Detail)
	}
}
