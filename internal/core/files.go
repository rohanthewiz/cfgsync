package core

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/rohanthewiz/cfgsync/internal/linker"
	"github.com/rohanthewiz/cfgsync/internal/manifest"
	"github.com/rohanthewiz/cfgsync/internal/state"
	"github.com/rohanthewiz/serr"
)

// Editing file contents. The files in question are *live*: a managed config
// is a symlink into the repo, so writing the repo file changes what the
// next shell, git command or editor session reads. A save therefore passes
// four gates, in the order that fails cheapest first:
//
//	1. may this path be edited at all?      EditablePath
//	2. is it still what the editor loaded?  hash check (lost-update guard)
//	3. is the new content well-formed?      Validate — zsh -n, JSON, TOML
//	4. keep the old bytes                   backup under the state dir
//	   then write atomically                temp file + rename
//
// Gate 3 matters most for shell files: a syntax error in a file the shell
// sources at startup breaks every new terminal, which is a bad place to
// find it.

// MaxEditBytes bounds what the editor will load or save. Config files are
// small; this mainly stops an archive being pulled into a text editor.
const MaxEditBytes = 512 << 10

func pathExists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// EditablePath decides whether a repo-relative path may be edited, and
// returns it cleaned. Allowed: the manifest itself, an item's src file, or a
// file under an item's src directory. Nothing else — in particular not
// cfgsync's own source, .git, or an unlinked archive.
//
// The path comes from a request, so this is also the traversal check:
// Clean collapses any ../ and the result must still sit under an item.
func (e *Env) EditablePath(repoRel string) (string, error) {
	if repoRel == "" || filepath.IsAbs(repoRel) {
		return "", serr.New("not an editable path", "path", repoRel)
	}
	clean := filepath.ToSlash(filepath.Clean(repoRel))
	if clean == manifest.FileName {
		return clean, nil
	}
	if !linkedByAnyItem(e.Man, clean) {
		return "", serr.New("only the manifest and files belonging to a manifest item can be edited", "path", repoRel)
	}
	return clean, nil
}

// FileForEdit is a file's content plus the hash a later save must present.
type FileForEdit struct {
	Path    string // repo-relative
	Content string
	Hash    string // of Content; see SaveFile
}

// LoadFile reads an editable file.
func LoadFile(e *Env, repoRel string) (*FileForEdit, error) {
	clean, err := e.EditablePath(repoRel)
	if err != nil {
		return nil, err
	}
	abs := filepath.Join(e.Repo, clean)
	// Lstat, not Stat: a symlink inside the repo is not followed, so a link
	// pointing out of the repo cannot be used to read or write elsewhere.
	fi, err := os.Lstat(abs)
	switch {
	case err != nil:
		return nil, serr.Wrap(err, "could not open file", "path", clean)
	case !fi.Mode().IsRegular():
		return nil, serr.New("not a regular file", "path", clean)
	case fi.Size() > MaxEditBytes:
		return nil, serr.NewF("%s is %d KB; too large to edit here", clean, fi.Size()>>10)
	}
	raw, err := os.ReadFile(abs)
	if err != nil {
		return nil, serr.Wrap(err, "could not read file", "path", clean)
	}
	if bytes.IndexByte(raw, 0) >= 0 {
		return nil, serr.New("binary file; not editable here", "path", clean)
	}
	return &FileForEdit{Path: clean, Content: string(raw), Hash: HashContent(string(raw))}, nil
}

// FromForm undoes what HTML form submission does to line endings. Browsers
// are required to send a textarea's value with every newline as CRLF,
// whatever the text held. Saving that verbatim would rewrite a whole LF file
// as CRLF — a one-line edit would show as every line changed, and a CRLF
// shebang line breaks a script outright. So unless the file on disk already
// uses CRLF (in which case the round trip is faithful), CRLF becomes LF.
//
// A file with no carriage returns at all also has any stray lone CR turned
// into LF: browsers never send one, but pasted text can carry them, and a
// bare CR in an LF file is invisible in most editors and fatal in a shell.
func FromForm(submitted, onDisk string) string {
	if strings.Contains(onDisk, "\r\n") {
		return submitted
	}
	out := strings.ReplaceAll(submitted, "\r\n", "\n")
	if !strings.Contains(onDisk, "\r") {
		out = strings.ReplaceAll(out, "\r", "\n")
	}
	return out
}

// HashContent identifies a version of a file's content.
func HashContent(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// ErrStale means the file changed on disk after the editor loaded it.
var ErrStale = serr.New("the file changed on disk since it was opened; reload to see the current version")

// SaveFile writes new content through the gates described at the top of
// this file. baseHash is the Hash from the LoadFile that opened the editor:
// if the file no longer matches it, something else (an editor, a git pull)
// wrote in between, and saving would silently discard that change.
func SaveFile(e *Env, repoRel, content, baseHash string) error {
	cur, err := LoadFile(e, repoRel) // gate 1, and the current bytes for 2 and 4
	if err != nil {
		return err
	}
	if cur.Hash != baseHash {
		return ErrStale
	}
	if len(content) > MaxEditBytes {
		return serr.New("content is too large to save here")
	}
	if content == cur.Content {
		return nil // nothing to do; avoid a pointless backup
	}
	if err := Validate(e, cur.Path, content); err != nil {
		return err
	}

	abs := filepath.Join(e.Repo, cur.Path)
	backup, err := e.backup(cur.Path, cur.Content)
	if err != nil {
		return err
	}
	if err := writeAtomic(abs, content); err != nil {
		return err
	}
	if cur.Path == manifest.FileName {
		if err := e.reloadManifest(); err != nil {
			return err
		}
	}
	e.LogEvent("edit", cur.Path+" (previous version: "+e.Link.ShortDst(backup)+")")
	return nil
}

// backup stores the outgoing content under the state directory, mirroring
// the repo path beneath a per-save timestamp:
//
//	~/.config/cfgsync/backups/20260919-151204/shell/aliases
//
// Beside the file would be the obvious place, but beside the file is inside
// the repo, where every save would add an untracked *.bak to `git status`.
// Git history covers committed versions; this covers the uncommitted edit
// that git never saw.
func (e *Env) backup(repoRel, content string) (string, error) {
	dst := filepath.Join(state.BackupsDir(e.Home),
		linker.Stamp(time.Now()), filepath.FromSlash(repoRel))
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return "", serr.Wrap(err, "could not create backup directory")
	}
	if err := os.WriteFile(dst, []byte(content), 0o600); err != nil {
		return "", serr.Wrap(err, "could not write backup; file left unchanged", "backup", dst)
	}
	return dst, nil
}

// writeAtomic replaces a file's content via a temp file and rename, keeping
// its permissions. A reader — a shell starting up, say — sees the old file
// or the new one, never half of either.
func writeAtomic(abs, content string) error {
	mode := os.FileMode(0o644)
	if fi, err := os.Stat(abs); err == nil {
		mode = fi.Mode().Perm()
	}
	tmp, err := os.CreateTemp(filepath.Dir(abs), ".cfgsync-save-*")
	if err != nil {
		return serr.Wrap(err, "could not create temp file", "path", abs)
	}
	defer os.Remove(tmp.Name()) // no-op once renamed
	if _, err := tmp.WriteString(content); err != nil {
		tmp.Close()
		return serr.Wrap(err, "could not write file", "path", abs)
	}
	if err := tmp.Close(); err != nil {
		return serr.Wrap(err, "could not write file", "path", abs)
	}
	if err := os.Chmod(tmp.Name(), mode); err != nil {
		return serr.Wrap(err, "could not set permissions", "path", abs)
	}
	if err := os.Rename(tmp.Name(), abs); err != nil {
		return serr.Wrap(err, "could not replace file", "path", abs)
	}
	return nil
}

// ── validation ───────────────────────────────────────────────────────────

// Validate checks new content for a path. A failure refuses the save and
// its message is shown to the user, so it should say where the problem is.
// Unknown file types pass: no check is better than a wrong one.
func Validate(e *Env, repoRel, content string) error {
	if repoRel == manifest.FileName {
		return validateManifest(content)
	}
	switch kind := SyntaxKind(e, repoRel, content); kind {
	case "json":
		if !json.Valid([]byte(content)) {
			// Decode again purely for an error with a position in it.
			var v any
			err := json.Unmarshal([]byte(content), &v)
			return serr.Wrap(err, "not valid JSON; nothing saved")
		}
	case "toml":
		var v map[string]any
		if _, err := toml.Decode(content, &v); err != nil {
			return serr.Wrap(err, "not valid TOML; nothing saved")
		}
	case "zsh", "bash", "sh":
		return shellSyntax(kind, content)
	}
	return nil
}

// validateManifest applies the same checks as manifest.Doc.Save, so the raw
// editor cannot write a manifest the structured editor would have refused.
func validateManifest(content string) error {
	m, err := manifest.Parse([]byte(content))
	if err != nil {
		return serr.Wrap(err, "not a valid manifest; nothing saved")
	}
	names := []string{""} // "" stands for a machine with no entry
	for n := range m.Machines {
		names = append(names, n)
	}
	for _, n := range names {
		if _, err := m.Select(n); err != nil {
			return serr.Wrap(err, "manifest would be inconsistent; nothing saved")
		}
	}
	return nil
}

// SyntaxKind classifies a file for validation and for editor highlighting.
// Shell files are recognised several ways because shell fragments in a
// config repo usually have no extension (aliases, functions, env): by
// extension, by shebang, by a startup-file name (.zshrc), and by where they
// are linked — a destination that is a startup file or sits in a directory
// named for a shell (…/shell/aliases, ~/.zsh/functions).
func SyntaxKind(e *Env, repoRel, content string) string {
	base := strings.ToLower(filepath.Base(repoRel))
	switch filepath.Ext(base) {
	case ".json":
		return "json"
	case ".toml":
		return "toml"
	case ".zsh":
		return "zsh"
	case ".bash":
		return "bash"
	case ".md":
		return "markdown"
	case ".yaml", ".yml":
		return "yaml"
	case ".go":
		return "go"
	}
	if first, _, _ := strings.Cut(content, "\n"); strings.HasPrefix(first, "#!") {
		switch {
		case strings.Contains(first, "zsh"):
			return "zsh"
		case strings.Contains(first, "bash"):
			return "bash"
		case strings.Contains(first, "sh"):
			return "sh"
		}
	}
	if filepath.Ext(base) == ".sh" {
		return "sh"
	}
	if strings.HasPrefix(base, ".gitconfig") || base == ".gitignore_global" {
		return "ini"
	}
	if shellStartupNames[base] {
		return shellDialect(base)
	}
	for _, it := range e.Man.Items {
		if repoRel != it.Src && !strings.HasPrefix(repoRel, it.Src+"/") {
			continue
		}
		// The file's own destination: for a directory item, the item's dst
		// plus the file's path inside it.
		dst := strings.ToLower(filepath.ToSlash(it.Dst) + strings.TrimPrefix(repoRel, it.Src))
		if shellStartupNames[path.Base(dst)] || hasShellDir(dst) {
			return shellDialect(dst)
		}
	}
	return ""
}

// shellStartupNames are the files shells read at startup, and the common
// names for files those source. A repo file with one of these names, or
// linked to one, is shell whatever its extension says.
var shellStartupNames = map[string]bool{
	".zshrc": true, ".zshenv": true, ".zprofile": true, ".zlogin": true, ".zlogout": true,
	".bashrc": true, ".bash_profile": true, ".bash_login": true, ".bash_logout": true,
	".bash_aliases": true, ".profile": true, ".aliases": true,
}

// hasShellDir reports a destination inside a directory named for a shell —
// the usual home for fragments a startup file sources in a loop.
func hasShellDir(dst string) bool {
	for _, part := range strings.Split(path.Dir(dst), "/") {
		switch strings.TrimPrefix(part, ".") {
		case "shell", "zsh", "bash", "sh":
			return true
		}
	}
	return false
}

// shellDialect picks the shell whose parser checks a file, from a name or
// destination that says (zsh, bash) or, failing that, the login shell: a
// fragment sourced into the user's shell is written in that shell's
// dialect, and checking zsh syntax with sh would refuse valid files.
func shellDialect(hint string) string {
	switch {
	case strings.Contains(hint, "zsh") || strings.HasPrefix(path.Base(hint), ".z"):
		return "zsh"
	case strings.Contains(hint, "bash"):
		return "bash"
	}
	switch filepath.Base(os.Getenv("SHELL")) {
	case "zsh":
		return "zsh"
	case "bash":
		return "bash"
	}
	return "sh"
}

// shellSyntax runs the shell's own parser in no-execute mode (-n): the
// content is parsed and nothing in it runs. It is fed on stdin rather than
// written to a file, so no temp file with the user's config lingers. If the
// shell is not installed the check is skipped — validation is a safety net,
// and its absence should not make files uneditable.
func shellSyntax(shell, content string) error {
	bin, err := exec.LookPath(shell)
	if err != nil {
		return nil
	}
	cmd := exec.Command(bin, "-n")
	cmd.Stdin = strings.NewReader(content)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return serr.New(shell+" -n found a syntax error; nothing saved", "detail", msg)
	}
	return nil
}

// ── adopt candidates ─────────────────────────────────────────────────────

// Candidate is a file on this machine that looks like config and is not yet
// managed.
type Candidate struct {
	Path string // display form, ~/...
	Size int64
}

// neverOfferNames and neverOfferParts identify files that hold secrets or
// machine-generated state. They can still be adopted by typing the path;
// they are just never *suggested*, because a suggestion is an endorsement
// and these should not be in a repo that gets pushed.
var neverOfferNames = map[string]bool{
	// credentials
	".netrc": true, ".npmrc": true, ".pypirc": true, ".git-credentials": true,
	".docker": true, ".aws": true, ".ssh": true, ".gnupg": true, ".kube": true,
	"gcloud": true, "gh": true, "op": true, "1Password": true, "configstore": true,
	// generated or machine-specific state
	".DS_Store": true, ".CFUserTextEncoding": true, ".lesshst": true, ".viminfo": true,
	".zsh_sessions": true,
	// cfgsync's own per-machine directory (state.Dir)
	"cfgsync": true,
}

var neverOfferParts = []string{"_history", ".bak-", ".zcompdump"}

func offerable(name string) bool {
	if neverOfferNames[name] {
		return false
	}
	for _, part := range neverOfferParts {
		if strings.Contains(name, part) {
			return false
		}
	}
	return true
}

var configExts = map[string]bool{
	".toml": true, ".yaml": true, ".yml": true, ".json": true, ".conf": true, ".ini": true,
	".lua": true, ".vim": true, ".kdl": true, ".fish": true, ".zsh": true, ".sh": true, ".cfg": true,
}

// AdoptCandidates scans the two places config lives — dotfiles directly in
// $HOME, and up to two levels under ~/.config — for small text files that no
// item manages. It is a suggestion list, deliberately conservative; the
// Adopt form accepts any path for whatever this misses.
func AdoptCandidates(e *Env) []Candidate {
	managed := map[string]bool{}
	for _, it := range e.Man.Items {
		managed[filepath.Clean(e.Link.ExpandDst(it.Dst))] = true
	}
	var out []Candidate
	consider := func(abs string, d fs.DirEntry) {
		info, err := d.Info()
		// Regular files only: a symlink is either already managed by
		// something or not ours to move.
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > 256<<10 || managed[abs] {
			return
		}
		out = append(out, Candidate{Path: e.Link.ShortDst(abs), Size: info.Size()})
	}

	if entries, err := os.ReadDir(e.Home); err == nil {
		for _, d := range entries {
			if n := d.Name(); strings.HasPrefix(n, ".") && offerable(n) {
				consider(filepath.Join(e.Home, n), d)
			}
		}
	}

	cfg := filepath.Join(e.Home, ".config")
	_ = filepath.WalkDir(cfg, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(cfg, p)
		depth := strings.Count(rel, string(filepath.Separator))
		if d.IsDir() {
			// A managed directory (or anything under one) is already done,
			// and the config repo itself, wherever it lives, is the
			// destination of adopting rather than a source for it.
			if p != cfg && (!offerable(d.Name()) || managed[p] || p == e.Repo || depth >= 2) {
				return fs.SkipDir
			}
			return nil
		}
		name := d.Name()
		if !offerable(name) {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(name))
		if configExts[ext] || ext == "" || strings.HasSuffix(name, "rc") || name == "config" {
			consider(p, d)
		}
		return nil
	})

	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	if len(out) > 150 {
		out = out[:150]
	}
	return out
}
