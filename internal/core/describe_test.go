package core

import (
	"errors"
	"strings"
	"testing"

	"github.com/rohanthewiz/serr"
)

// N-032: a field every wrap level repeats is shown once. Distinct values
// for one key all stay, outermost first, and a value that itself contains
// " - " is not taken apart.
func TestDescribeDeduplicatesFields(t *testing.T) {
	root := errors.New("file is locked")
	err := serr.Wrap(
		serr.Wrap(
			serr.Wrap(root, "could not open state database", "path", "/s/db", "k", "inner"),
			"path", "/s/db", "k", "outer", "note", "a - b"),
		"local state unavailable", "path", "/s/db", "note", "a - b")

	got := Describe(err)
	want := "local state unavailable - could not open state database: file is locked (k=outer - inner, note=a - b, path=/s/db)"
	if got != want {
		t.Errorf("Describe =\n  %q\nwant\n  %q", got, want)
	}
	if strings.Count(got, "/s/db") != 1 {
		t.Errorf("path repeated: %q", got)
	}
	// A plain error is passed through untouched.
	if got := Describe(root); got != "file is locked" {
		t.Errorf("plain error: %q", got)
	}
}
