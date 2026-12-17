package main

import (
	"strings"
	"testing"

	"github.com/rohanthewiz/cfgsync/internal/core"
)

// The text layout: grouped by area in core.CheckAreas order, worst first
// within an area, a fix shown only for a check that is not OK, and -q
// keeping only warnings and failures while the tally still counts all.
func TestRenderChecks(t *testing.T) {
	checks := []core.Check{
		{Area: "links", Name: "Every link is in place", Level: core.CheckWarn, Detail: "2 need attention", Fix: "Apply"},
		{Area: "machine", Name: "Described in the manifest", Detail: "box, tags x", Fix: "never shown"},
		{Area: "links", Name: "Every repo path exists"},
		{Area: "install", Name: "On PATH", Level: core.CheckInfo, Detail: "not on PATH"},
	}

	full := renderChecks(checks, false)
	for _, want := range []string{
		"This machine\n  ok    Described in the manifest\n        box, tags x\n\n",
		"Links\n  WARN  Every link is in place\n        2 need attention\n        fix: Apply\n  ok    Every repo path exists\n",
		"Installation\n  i     On PATH\n",
		"2 ok, 1 info, 1 warn, 0 fail\n",
	} {
		if !strings.Contains(full, want) {
			t.Errorf("output lacks %q:\n%s", want, full)
		}
	}
	if strings.Contains(full, "never shown") {
		t.Error("a passing check's fix was printed")
	}
	if strings.Index(full, "This machine") > strings.Index(full, "Links") {
		t.Error("areas are not in core.CheckAreas order")
	}

	quiet := renderChecks(checks, true)
	if strings.Contains(quiet, "This machine") || strings.Contains(quiet, "Every repo path exists") || strings.Contains(quiet, "On PATH") {
		t.Errorf("-q kept a passing or info check:\n%s", quiet)
	}
	if !strings.Contains(quiet, "WARN  Every link is in place") || !strings.HasSuffix(quiet, "2 ok, 1 info, 1 warn, 0 fail\n") {
		t.Errorf("-q output:\n%s", quiet)
	}
}
