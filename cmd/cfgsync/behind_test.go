package main

import (
	"testing"

	"github.com/rohanthewiz/cfgsync/internal/core"
)

// Silent unless there is something to pull; one line, naming the upstream
// and the command, when there is.
func TestBehindNotice(t *testing.T) {
	for _, c := range []struct {
		upstream string
		commits  int
		want     string
	}{
		{"origin/main", 0, ""},
		{"", 0, ""}, // no upstream: nothing to compare against
		{"origin/main", 1, "cfgsync: 1 commit behind origin/main — `cfgsync sync` to pull it\n"},
		{"origin/main", 3, "cfgsync: 3 commits behind origin/main — `cfgsync sync` to pull them\n"},
	} {
		if got := behindNotice(&core.BehindReport{Upstream: c.upstream, Commits: c.commits}); got != c.want {
			t.Errorf("%q, %d: got %q, want %q", c.upstream, c.commits, got, c.want)
		}
	}
}
