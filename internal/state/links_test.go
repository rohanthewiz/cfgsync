package state

import (
	"path/filepath"
	"reflect"
	"testing"
)

// Recorded links round-trip through the file: set adds or replaces, forget
// removes, and both are seen by a Store opened afterwards (the next command).
func TestLinksRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.bytdb")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.Links(); err != nil || len(got) != 0 || got == nil {
		t.Fatalf("new store: links = %#v, %v; want an empty map", got, err)
	}

	if err := s.UpdateLinks(map[string]string{"/h/.a": "a", "/h/.b": "b"}, nil); err != nil {
		t.Fatal(err)
	}
	// Replace one src, forget the other, add a third, all in one call.
	if err := s.UpdateLinks(map[string]string{"/h/.a": "moved/a", "/h/.c": "c"}, []string{"/h/.b"}); err != nil {
		t.Fatal(err)
	}

	again, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := again.Links()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"/h/.a": "moved/a", "/h/.c": "c"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("links = %v, want %v", got, want)
	}

	// Forgetting a dst that was never recorded is not an error: apply
	// forgets records it has decided are stale without checking first.
	if err := again.UpdateLinks(nil, []string{"/never/recorded"}); err != nil {
		t.Errorf("forgetting an unknown dst: %v", err)
	}
}
