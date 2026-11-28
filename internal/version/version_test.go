package version

import "testing"

// Release tags and pseudo-versions must order together, since a fleet mixes
// them: one machine on @v0.3.0, another on a build of a later commit.
func TestOrdering(t *testing.T) {
	const (
		rel020  = "v0.2.0"
		pseudo  = "v0.2.1-0.20261127101500-abcdef123456" // a commit after v0.2.0
		rel030  = "v0.3.0"
		dirty   = "v0.3.1-0.20261128090000-0123456789ab+dirty"
		unknown = "(devel)"
	)
	b := func(v string) Build { return Build{Version: v} }
	for _, c := range []struct {
		a, b  string
		older bool
	}{
		{rel020, pseudo, true},
		{pseudo, rel030, true},
		{rel030, dirty, true},
		{rel030, rel020, false},
		{rel030, rel030, false},
		// Unknown is never older, and nothing is older than unknown:
		// "cannot tell" must not read as "behind".
		{unknown, rel030, false},
		{rel020, unknown, false},
		{"", rel030, false},
	} {
		if got := Older(b(c.a), b(c.b)); got != c.older {
			t.Errorf("Older(%s, %s) = %v, want %v", c.a, c.b, got, c.older)
		}
	}

	n, ok := Newest(b(rel020), b(unknown), b(dirty), b(pseudo))
	if !ok || n.Version != dirty {
		t.Errorf("Newest = %v %v, want %s", n, ok, dirty)
	}
	if _, ok := Newest(b(unknown), b("")); ok {
		t.Error("Newest of only unknown builds reported one")
	}
}

func TestShort(t *testing.T) {
	for v, want := range map[string]string{
		"v0.3.0":                               "v0.3.0",
		"v0.3.0+dirty":                         "v0.3.0+dirty",
		"v0.2.1-0.20261127101500-abcdef123456": "abcdef1 (2026-11-27)",
		"v0.3.1-0.20261128090000-0123456789ab+dirty": "0123456 (2026-11-28)+dirty",
		"v0.0.0-20261127101500-abcdef123456":         "abcdef1 (2026-11-27)", // no tag yet
		"(devel)":                                    "unknown",
		"":                                           "unknown",
	} {
		if got := (Build{Version: v}).Short(); got != want {
			t.Errorf("Short(%q) = %q, want %q", v, got, want)
		}
	}
	if !(Build{Version: "v0.3.0"}).Release() || (Build{Version: "v0.0.0-20261127101500-abcdef123456"}).Release() {
		t.Error("Release misclassifies a tag or a pseudo-version")
	}
}
