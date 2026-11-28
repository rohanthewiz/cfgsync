package gitx

import "testing"

// A remote URL is shown on the dashboard and the Git page, so a credential
// embedded in it — as this repo once had — must never be.
func TestRedactURL(t *testing.T) {
	cases := map[string]string{
		"https://x-token-auth:SECRET@bitbucket.org/me/repo.git": "https://bitbucket.org/me/repo.git",
		"https://user@github.com/me/repo.git":                   "https://github.com/me/repo.git",
		"https://github.com/me/repo.git":                        "https://github.com/me/repo.git",
		"git@github.com:me/repo.git":                            "git@github.com:me/repo.git",
		"/srv/remote.git":                                       "/srv/remote.git",
	}
	for in, want := range cases {
		if got := RedactURL(in); got != want {
			t.Errorf("RedactURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParsePorcelain(t *testing.T) {
	got := ParsePorcelain([]string{" M shell/aliases", "?? new file", "R  old -> new", `?? "odd name"`, "x"})
	if len(got) != 4 {
		t.Fatalf("got %d changes: %+v", len(got), got)
	}
	if got[0].Path != "shell/aliases" || got[0].Label() != "modified" {
		t.Errorf("modified: %+v", got[0])
	}
	if !got[1].Untracked() || got[1].Path != "new file" || got[1].Label() != "new" {
		t.Errorf("untracked: %+v", got[1])
	}
	if got[2].From != "old" || got[2].Path != "new" || got[2].Label() != "renamed" {
		t.Errorf("rename: %+v", got[2])
	}
	if got[3].Path != "odd name" {
		t.Errorf("quoted: %+v", got[3])
	}
}
