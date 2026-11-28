package main

import (
	"strings"
	"testing"
)

func TestFlagsFirst(t *testing.T) {
	cases := []struct {
		name  string
		in    []string
		bools []string
		want  string
	}{
		{"flags after the positional", []string{"~/x", "--tags", "a,b"}, nil, "--tags a,b ~/x"},
		{"a boolean must not swallow the positional", []string{"--dry-run", "~/x"}, []string{"dry-run"}, "--dry-run ~/x"},
		{"same flag unnamed as boolean does swallow it", []string{"--dry-run", "~/x"}, nil, "--dry-run ~/x"},
		{"--clear then a name", []string{"--clear", "laptop"}, []string{"clear"}, "--clear laptop"},
		{"key=value form", []string{"laptop", "--tags=a,b"}, nil, "--tags=a,b laptop"},
		{"name between flags", []string{"--claim", "workmac", "laptop", "--tags", "x"}, []string{"clear"}, "--claim workmac --tags x laptop"},
	}
	for _, c := range cases {
		if got := strings.Join(flagsFirst(c.in, c.bools...), " "); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
	// The third case's point is positional: with the boolean named, "~/x" is a
	// positional (last); unnamed, it is consumed as the flag's value (still
	// last in the joined string, so check where it landed instead).
	if got := flagsFirst([]string{"--dry-run", "~/x", "--tags", "t"}, "dry-run"); got[len(got)-1] != "~/x" {
		t.Errorf("named boolean: positional should be last, got %q", got)
	}
	if got := flagsFirst([]string{"--dry-run", "~/x", "--tags", "t"}); got[1] != "~/x" {
		t.Errorf("unnamed boolean: ~/x should be taken as its value, got %q", got)
	}
}
