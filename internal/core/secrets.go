package core

import (
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/rohanthewiz/cfgsync/internal/gitx"
)

// The secrets check: look at what is about to leave this machine and stop if
// any of it looks like a credential.
//
// Why here. `cfgsync sync` stages with `git add --all`, so anything that
// landed in the tree goes out — and a dotfiles repo is where credentials land:
// a token pasted into a shell layer, a key dropped beside certs/, a remote URL
// with a password in it. It lives in core rather than in the CLI so a future
// browser sync gets the same gate without a second implementation.
//
// What is scanned. Only *added* lines of *outgoing* patches:
//
//	index vs HEAD            what the commit being made will add
//	@{upstream}..HEAD        commits made by hand and not yet pushed,
//	                         including what a merge's conflict resolution
//	                         added (see gitx.UnpushedPatches)
//
// Not the whole tree. Content already on the remote is already exposed, and
// re-reporting it on every sync would teach the user to ignore the check.
//
// What it is not. A pattern match, not proof either way: it misses a secret
// that looks like nothing in particular, and it will sometimes flag an
// example. Hence the two overrides — a marker on the line for a permanent
// false positive, and a flag on the command for a one-off (see AllowMarker).

// AllowMarker, anywhere on a line, exempts that line. It is for the false
// positive that would otherwise come back every time the line is touched: an
// example URL in documentation, a test fixture. Being in the file, it is
// reviewed and versioned along with the thing it excuses. It cannot excuse a
// file flagged by name, which has no line to carry it.
const AllowMarker = "cfgsync:allow-secret"

// SecretHit is one suspicious line (or file). It never carries the matched
// text in full: hits are printed to terminals and may be pasted into session
// logs, which is how this repo's one real leak happened.
type SecretHit struct {
	Source  string // "staged", or "commit <hash>" for an unpushed commit
	File    string // repo-relative
	Line    int    // line number in the new version of the file; 0 for a file flagged by name
	Rule    string // which rule matched, in words
	Excerpt string // the line with the match redacted; empty for a file flagged by name
}

// lineRule matches secret content. When group > 0 that capture group is the
// secret and is the span that gets redacted and vetted; otherwise the whole
// match is.
type lineRule struct {
	name  string
	re    *regexp.Regexp
	group int
	// vet, when set, sees the secret span and can reject the match. It is
	// where the generic rules shed placeholders and code.
	vet func(secret string) bool
}

// The rules run from specific to generic, and the first to match a line
// wins: one hit per line is enough to stop the commit, and the specific name
// ("GitHub token") is more use to the reader than the generic one.
var lineRules = []lineRule{
	{name: "private key", re: regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY( BLOCK)?-----`)},

	// Provider tokens. Each has a fixed prefix and a long fixed-alphabet
	// tail, so these are close to free of false positives.
	{name: "GitHub token", re: regexp.MustCompile(`\b(gh[pousr]_[A-Za-z0-9]{36,}|github_pat_[A-Za-z0-9_]{22,})`)},
	{name: "Bitbucket/Atlassian token", re: regexp.MustCompile(`\b(ATBB|ATCTT3|ATATT3)[A-Za-z0-9_=-]{20,}`)},
	{name: "AWS access key id", re: regexp.MustCompile(`\b(AKIA|ASIA)[0-9A-Z]{16}\b`)},
	{name: "Slack token", re: regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9-]{10,}`)},
	{name: "Anthropic/OpenAI API key", re: regexp.MustCompile(`\bsk-(ant-|proj-)?[A-Za-z0-9_-]{32,}`)},
	{name: "Google API key", re: regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`)},
	{name: "npm token", re: regexp.MustCompile(`\bnpm_[A-Za-z0-9]{36}\b`)},

	// scheme://user:password@host — the usual way an access token ends up
	// in a remote URL, and from there in a copied config. The password is
	// the secret; vetting drops the forms that are plainly not one ($TOKEN,
	// <password>, "pass").
	{
		name:  "credentials in a URL",
		re:    regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*://[^/\s:@]+:([^/\s@]+)@`),
		group: 1,
		vet:   func(s string) bool { return !isPlaceholder(s) },
	},

	// key = value, where the key's name says the value is secret. By far the
	// noisiest shape — it is also what ordinary code looks like
	// (`token = strings.TrimSpace(x)`) — so the value has to look like a
	// literal credential: an unbroken run of 12+ token characters that mixes
	// letters with digits, and is not a call or a variable reference. That
	// gives up weak passwords ("hunter2") to stay quiet on code; the specific
	// rules above do not depend on it.
	{
		name:  "secret assigned to a key",
		re:    regexp.MustCompile(`(?i)(?:password|passwd|secret|token|api[_-]?key|access[_-]?key|auth[_-]?token)\w*["']?\s*[:=]\s*["']?([A-Za-z0-9+/_.=-]{12,})(.?)`),
		group: 1,
		vet:   func(s string) bool { return !isPlaceholder(s) && mixesLettersAndDigits(s) },
	},
}

// secretFileRules flag a file by name. These are the containers whose content
// the line rules cannot read (binary keystores) or whose whole purpose is to
// hold credentials. A PEM or .key file is deliberately absent: config repos
// often keep public certificates (a CA bundle) under those names, and a
// private key inside one is caught by its BEGIN line.
var secretFileRules = []struct {
	name string
	re   *regexp.Regexp
}{
	{"key store", regexp.MustCompile(`(?i)\.(p12|pfx|jks|keystore)$`)},
	{"SSH private key", regexp.MustCompile(`^id_(rsa|dsa|ecdsa|ed25519)$`)},
	{"credentials file", regexp.MustCompile(`^(\.env|\.env\..+|\.netrc|\.pgpass)$`)},
}

// Patch structure, as produced with gitx's patchArgs (-U0, no renames):
//
//	commit 1a2b3c4                      only in `git log -p` output
//	diff --git a/f b/f
//	--- a/f
//	+++ b/f                             the file the following hunks add to
//	@@ -12,0 +13,2 @@ context           "+13,2": added lines start at line 13
//	+added line                         line 13
//	+added line                         line 14
//	Binary files /dev/null and b/k.p12 differ
//
// Inside a hunk every line starts with '+', '-' or '\', which is what makes
// the header lines unambiguous: none of them can be mistaken for content.
var (
	hunkRe   = regexp.MustCompile(`^@@ -\d+(?:,\d+)? \+(\d+)(?:,\d+)? @@`)
	binaryRe = regexp.MustCompile(`^Binary files .* and (.+) differ$`)
)

// ScanPatch finds secrets among the lines a patch adds. defaultSource labels
// hits until a "commit <hash>" line takes over, so the same function serves a
// plain diff and `git log -p` output. It is pure — text in, hits out — which
// is what lets the rules be tested without a repo.
func ScanPatch(defaultSource, patch string) []SecretHit {
	var (
		hits    []SecretHit
		source  = defaultSource
		file    string
		lineNo  int  // line number, in the new file, of the next '+' line
		inHunk  bool // true from an @@ line until the first non-content line
		flagged = map[string]bool{}
	)

	// enterFile runs once per file the patch adds to or modifies (never for
	// a deletion: removing a key store is not a leak). It applies the
	// by-name rules, once per source+file.
	enterFile := func(raw string) {
		file = cleanPatchPath(raw)
		if file == "" || flagged[source+"\x00"+file] {
			return
		}
		for _, fr := range secretFileRules {
			if fr.re.MatchString(path.Base(file)) {
				flagged[source+"\x00"+file] = true
				hits = append(hits, SecretHit{Source: source, File: file, Rule: fr.name + " (by file name)"})
				return
			}
		}
	}

	for _, line := range strings.Split(patch, "\n") {
		// Content first. Inside a hunk a line is content exactly when it
		// starts with '+', '-' or '\'; with -U0 there are no context lines,
		// so anything else is a header and the hunk is over. Deciding this
		// before looking at headers is what stops an added line such as
		// "+++ b/x" or "commit 123" from being read as one.
		if inHunk && line != "" && strings.ContainsRune(`+-\`, rune(line[0])) {
			if line[0] == '+' {
				if hit, ok := scanLine(line[1:]); ok {
					hit.Source, hit.File, hit.Line = source, file, lineNo
					hits = append(hits, hit)
				}
				lineNo++
			}
			// '-' is a removed line and '\' is "No newline at end of file";
			// neither advances the new file's line count.
			continue
		}
		inHunk = false

		switch {
		case strings.HasPrefix(line, "commit "):
			source, file = line, ""

		case strings.HasPrefix(line, "diff --git "):
			file = ""

		case strings.HasPrefix(line, "+++ "):
			enterFile(strings.TrimPrefix(line, "+++ "))

		case binaryRe.MatchString(line):
			enterFile(binaryRe.FindStringSubmatch(line)[1])

		case strings.HasPrefix(line, "@@ "):
			// file is "" only for a deletion, whose hunks add nothing.
			if m := hunkRe.FindStringSubmatch(line); m != nil && file != "" {
				lineNo, _ = strconv.Atoi(m[1])
				inHunk = true
			}
		}
	}
	return hits
}

// scanLine applies the line rules to one added line.
func scanLine(text string) (SecretHit, bool) {
	if strings.Contains(text, AllowMarker) {
		return SecretHit{}, false
	}
	for _, r := range lineRules {
		for _, m := range r.re.FindAllStringSubmatchIndex(text, -1) {
			start, end := m[2*r.group], m[2*r.group+1]
			if r.vet != nil && !r.vet(text[start:end]) {
				continue
			}
			// The generic assignment rule captures the character after the
			// value: a '(' there means the "value" was a function name.
			if r.name == "secret assigned to a key" && m[4] >= 0 && text[m[4]:m[5]] == "(" {
				continue
			}
			return SecretHit{Rule: r.name, Excerpt: redact(text, start, end)}, true
		}
	}
	return SecretHit{}, false
}

// redact replaces text[start:end] with its first four characters and its
// length — enough to find the line and recognise the token's kind, not enough
// to use it — and trims the result to a terminal-friendly width around it.
func redact(text string, start, end int) string {
	secret := text[start:end]
	keep := min(4, len(secret)/3) // a short secret shows less of itself
	masked := secret[:keep] + "…[" + strconv.Itoa(len(secret)) + " chars]"

	const margin = 40
	before, after := text[:start], text[end:]
	if len(before) > margin {
		before = "…" + before[len(before)-margin:]
	}
	if len(after) > margin {
		after = after[:margin] + "…"
	}
	return strings.TrimSpace(before + masked + after)
}

// isPlaceholder reports values that stand in for a secret rather than being
// one: shell and template references, and the words people write in examples.
func isPlaceholder(s string) bool {
	if strings.ContainsAny(s[:1], "$<{%*") || strings.Contains(s, "...") || strings.Contains(s, "…") {
		return true
	}
	switch strings.ToLower(strings.Trim(s, "xX*")) {
	case "", "pass", "password", "passwd", "pw", "secret", "token", "changeme", "redacted", "example":
		return true
	}
	return false
}

func mixesLettersAndDigits(s string) bool {
	return strings.ContainsAny(s, "0123456789") &&
		strings.ContainsAny(strings.ToLower(s), "abcdefghijklmnopqrstuvwxyz")
}

// cleanPatchPath turns the path of a "+++" or "Binary files" line into a
// repo-relative one: "" for /dev/null (the file is being deleted), otherwise
// without git's "b/" prefix and the quotes it puts around unusual names.
func cleanPatchPath(p string) string {
	p = strings.Trim(strings.TrimSpace(p), `"`)
	if p == "/dev/null" {
		return ""
	}
	return strings.TrimPrefix(p, "b/")
}

// The two halves of "what a sync is about to publish". They read; they do not
// stage or commit, so a front end can also run them as a preview.

// StagedSecrets scans the index against HEAD — what the next commit adds. The
// caller stages first (gitx.Repo.StageAll), so that new files are included.
func StagedSecrets(e *Env) ([]SecretHit, error) {
	patch, err := gitx.Repo{Dir: e.Repo}.StagedPatch()
	if err != nil {
		return nil, err
	}
	return ScanPatch("staged", patch), nil
}

// UnpushedSecrets scans the local commits the upstream does not have yet,
// each hit labelled with its commit. Call it only when the branch has an
// upstream; without one there is no "unpushed", and nothing gets pushed.
func UnpushedSecrets(e *Env) ([]SecretHit, error) {
	patches, err := gitx.Repo{Dir: e.Repo}.UnpushedPatches()
	if err != nil {
		return nil, err
	}
	return ScanPatch("unpushed", patches), nil
}
