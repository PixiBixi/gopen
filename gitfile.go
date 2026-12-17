package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// configEntry is one key/value pair from a git config file. Entries are kept in
// file order because order is significant: `git remote get-url` returns the
// first url value for a remote, while `git config --get` returns the last.
type configEntry struct {
	key   string
	value string
}

// parseGitConfig reads git's INI-like config format and returns every entry in
// file order. Keys are flattened to section.subsection.name; section and name
// are lowercased, a quoted subsection keeps its case.
//
// Malformed input is an error rather than a partial result: the caller falls
// back to the git binary instead of acting on a half-understood file.
func parseGitConfig(r io.Reader) ([]configEntry, error) {
	var (
		entries []configEntry
		section string // already lowercased, subsection appended, "" until the first header
	)

	sc := bufio.NewScanner(r)
	for lineNo := 1; sc.Scan(); lineNo++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}

		if line[0] == '[' {
			s, err := parseSectionHeader(line)
			if err != nil {
				return nil, fmt.Errorf("line %d: %w", lineNo, err)
			}
			section = s
			continue
		}

		if section == "" {
			return nil, fmt.Errorf("line %d: key %q outside of any section", lineNo, line)
		}

		// A value continues on the next line when its trailing backslash run has
		// odd length: the last backslash is the continuation marker and the ones
		// before it pair up into escaped backslashes.
		//
		// The lines are joined verbatim. git's parse_value only trims *trailing*
		// whitespace of the finished value, so leading whitespace on a
		// continuation line is part of the value and must be preserved.
		for continuesOnNextLine(line) {
			if !sc.Scan() {
				return nil, fmt.Errorf("line %d: dangling line continuation", lineNo)
			}
			lineNo++
			line = line[:len(line)-1] + sc.Text()
		}

		e, err := parseKeyValue(line)
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", lineNo, err)
		}
		e.key = section + "." + e.key
		entries = append(entries, e)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("reading git config: %w", err)
	}
	return entries, nil
}

// continuesOnNextLine reports whether line ends in an unescaped backslash that
// git reads as a line continuation. Like git's parse_value, it stops at an
// unquoted '#' or ';': a backslash inside a comment is ignored, so counting the
// trailing backslash run alone would swallow the next line, header included.
func continuesOnNextLine(line string) bool {
	inQuote := false
	for i := 0; i < len(line); i++ {
		switch c := line[i]; {
		case c == '\\':
			if i == len(line)-1 {
				return true
			}
			i++ // the escaped character
		case c == '"':
			inQuote = !inQuote
		case (c == '#' || c == ';') && !inQuote:
			return false
		}
	}
	return false
}

// parseSectionHeader turns "[remote \"origin\"]" or "[branch.Main]" into the
// flattened prefix "remote.origin" / "branch.main".
func parseSectionHeader(line string) (string, error) {
	if !strings.HasSuffix(line, "]") {
		return "", errors.New("unterminated section header")
	}
	inner := strings.TrimSpace(line[1 : len(line)-1])
	if inner == "" {
		return "", errors.New("empty section name")
	}

	// Quoted subsection: [section "SubSection"]: case is preserved.
	if i := strings.IndexByte(inner, '"'); i >= 0 {
		if !strings.HasSuffix(inner, `"`) || i == len(inner)-1 {
			return "", errors.New("unterminated subsection name")
		}
		name := strings.ToLower(strings.TrimSpace(inner[:i]))
		sub := unescapeSubsection(inner[i+1 : len(inner)-1])
		if name == "" {
			return "", errors.New("empty section name")
		}
		return name + "." + sub, nil
	}

	// Dotted short form: [branch.Main]: the subsection is lowercased.
	return strings.ToLower(inner), nil
}

// unescapeSubsection handles the only two escapes git allows in a subsection
// name: \" and \\.
func unescapeSubsection(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// parseKeyValue splits "name = value" into its parts, mirroring git's
// get_value(): the name is a run of key characters, optional blanks may follow,
// and then the line must either end or continue with '='. Anything else is a
// fatal "bad config line" in git (`bad_key = 1` and `key # comment` both are),
// so it is an error here too rather than a value git would never report.
//
// The returned entry carries only the unqualified name; the caller prefixes the
// section.
//
// A bare name with no '=' is refused, even though git parses it happily as a
// NULL value. git records no *string* for such a key, so it dies with "missing
// value for '<key>'" the moment any consumer wants one, and it is git's own
// remote code that wants one, for every remote in scope, not just the one being
// asked about: a stray `[remote "x"]\n url` makes `git remote get-url origin`
// exit 128. Modelling which of git's callbacks demand a string is far more
// surface than the case is worth, so the whole file is refused and the git
// binary answers. Bare keys are a hand-written spelling git itself never emits,
// so the lost optimization is theoretical.
func parseKeyValue(line string) (configEntry, error) {
	end := 0
	for end < len(line) && isKeyChar(line[end]) {
		end++
	}
	// git requires the *first* character to be a letter (isalpha), even though
	// digits and '-' are fine later on.
	if end == 0 || !isASCIILetter(line[0]) {
		return configEntry{}, fmt.Errorf("invalid key name in %q", line)
	}
	name := strings.ToLower(line[:end])

	rest := strings.TrimLeft(line[end:], " \t")
	if rest == "" {
		return configEntry{}, fmt.Errorf("key %q has no value", name)
	}
	if rest[0] != '=' {
		return configEntry{}, fmt.Errorf("unexpected %q after key %q", rest[0], name)
	}

	value, err := parseValue(strings.TrimSpace(rest[1:]))
	if err != nil {
		return configEntry{}, err
	}
	return configEntry{key: name, value: value}, nil
}

// isKeyChar mirrors git's iskeychar(): ASCII alphanumerics plus '-'.
func isKeyChar(c byte) bool {
	return isASCIILetter(c) || (c >= '0' && c <= '9') || c == '-'
}

func isASCIILetter(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// parseValue interprets a config value: quoted spans keep their whitespace and
// comment characters, backslash escapes are expanded, and an unquoted trailing
// comment is dropped.
func parseValue(s string) (string, error) {
	var (
		b       strings.Builder
		inQuote bool
	)
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '"':
			inQuote = !inQuote
		case c == '\\':
			if i+1 >= len(s) {
				return "", errors.New("dangling escape in value")
			}
			i++
			switch s[i] {
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			case 'b':
				b.WriteByte('\b')
			case '"', '\\':
				b.WriteByte(s[i])
			default:
				return "", fmt.Errorf("unknown escape %q in value", s[i])
			}
		case (c == '#' || c == ';') && !inQuote:
			return strings.TrimRight(b.String(), " \t"), nil
		default:
			b.WriteByte(c)
		}
	}
	if inQuote {
		return "", errors.New("unterminated quoted value")
	}
	return strings.TrimRight(b.String(), " \t"), nil
}

// firstConfigValue returns the first value for key in file order. This matches
// `git remote get-url`, which returns a remote's first url, and deliberately
// differs from `git config --get`, which returns the last.
//
// An empty value clears the values before it, as git's remote config does
// (`url =` resets the list), so the first value counts from the last empty one.
func firstConfigValue(entries []configEntry, key string) (string, bool) {
	value, found := "", false
	for _, e := range entries {
		switch {
		case e.key != key:
		case e.value == "":
			value, found = "", false
		case !found:
			value, found = e.value, true
		}
	}
	return value, found
}

const (
	headRefPrefix = "refs/heads/"
	// detachedHEAD is what `git rev-parse --symbolic-full-name HEAD` prints
	// when HEAD is not on a branch. git rejects "HEAD" as a branch name, so
	// it is unambiguous as a sentinel.
	detachedHEAD = "HEAD"
)

// branchIsBorn reports whether refs/heads/<branch> actually resolves. Both the
// loose ref and packed-refs live in the common dir, shared by every linked
// worktree.
//
// A false negative only costs a fallback to the git binary, so every read error
// answers "not born" rather than guessing.
func branchIsBorn(commonDir, branch string) bool {
	ref := headRefPrefix + branch
	if info, err := os.Lstat(filepath.Join(commonDir, filepath.FromSlash(ref))); err == nil && info.Mode().IsRegular() && info.Size() > 0 {
		return true
	}

	f, err := os.Open(filepath.Join(commonDir, "packed-refs"))
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		// "<oid> <refname>", with "# " header lines and "^<oid>" peel lines.
		line := sc.Bytes()
		if len(line) == 0 || line[0] == '#' || line[0] == '^' {
			continue
		}
		if i := bytes.IndexByte(line, ' '); i >= 0 && string(line[i+1:]) == ref {
			return true
		}
	}
	return false
}

// branchFromHEAD reads gitDir/HEAD and returns the short branch name or, for a
// detached HEAD, an empty branch and the commit it sits on, lowercased as
// `git rev-parse HEAD` prints it.
func branchFromHEAD(gitDir string) (branch, commit string, err error) {
	path := filepath.Join(gitDir, "HEAD")

	// core.preferSymlinkRefs makes HEAD a symlink to the loose ref file, and
	// os.ReadFile would follow it and return that file's contents: 40 hex
	// characters, which reads as a detached HEAD and reports the branch as
	// "HEAD" where git reports the real name. validateHeadRef deliberately
	// accepts this layout, so the refusal has to happen here.
	//
	// git 2.54 deprecates the option, so resolving the link properly is not
	// worth the code: refuse and let the git binary answer.
	info, err := os.Lstat(path)
	if err != nil {
		return "", "", fmt.Errorf("failed to stat HEAD: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", "", errors.New("HEAD is a symlink (core.preferSymlinkRefs), which this cannot resolve")
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		return "", "", fmt.Errorf("failed to read HEAD: %w", err)
	}
	head := strings.TrimSpace(string(raw))

	// Real git accepts any amount of whitespace (including none at all)
	// between "ref:" and the path, so trim rather than match a literal
	// "ref: " prefix.
	if ref, ok := strings.CutPrefix(head, "ref:"); ok {
		ref = strings.TrimSpace(ref)
		name, ok := strings.CutPrefix(ref, headRefPrefix)
		// A bare prefix match isn't enough: anything trailing the ref on
		// the same line (extra tokens, embedded whitespace) or spilling
		// onto another line would otherwise be swallowed into what looks
		// like a valid branch name. git itself refuses to treat such a
		// HEAD as a ref at all, so reject it here too rather than risk
		// silently returning a name git would never produce.
		if !ok || !isValidBranchName(name) {
			return "", "", fmt.Errorf("HEAD points at %q, which is not a branch", ref)
		}
		return name, "", nil
	}

	if isHexSHA(head) {
		return "", strings.ToLower(head), nil
	}
	return "", "", fmt.Errorf("unrecognized HEAD content: %q", head)
}

// isValidBranchName reports whether s is a name git itself would accept under
// refs/heads/. It mirrors check_refname_format(): no empty path component, no
// component starting with '.' or ending in ".lock", no "..", no "@{", no
// trailing '.' or '/', and none of the characters git reserves for revision
// syntax: ASCII control characters and space, DEL, and ~ ^ : ? * [ \.
//
// The whole grammar is checked, not just the control characters, because
// failing this test is how the caller learns the HEAD content isn't fully
// understood: it then falls back to the git binary. Being stricter than git
// costs a fork; being looser would risk returning a name git never produces.
func isValidBranchName(s string) bool {
	if s == "" || strings.Contains(s, "..") || strings.Contains(s, "@{") {
		return false
	}
	if strings.HasSuffix(s, ".") || strings.HasSuffix(s, "/") {
		return false
	}
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '~', '^', ':', '?', '*', '[', '\\', 0x7f:
			return false
		default:
			if c <= ' ' {
				return false
			}
		}
	}
	for part := range strings.SplitSeq(s, "/") {
		if part == "" || part[0] == '.' || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

// isHexSHA reports whether s looks like a git object id.
func isHexSHA(s string) bool {
	// 40 hex chars for SHA-1, 64 for SHA-256.
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}

// gitDiscoveryEnvVars are the environment variables that make git skip or bound
// the .git walk entirely. Reproducing each of them is more surface than the
// fast path is worth, so their mere presence disqualifies it: the caller falls
// back to the git binary, which applies them correctly.
//
// GIT_PREFIX is deliberately absent: git sets it for `!alias` commands (which
// is how gopen is usually invoked) and it does not affect discovery.
var gitDiscoveryEnvVars = []string{
	"GIT_DIR",
	"GIT_COMMON_DIR",
	"GIT_WORK_TREE",
	"GIT_OBJECT_DIRECTORY",
	"GIT_CEILING_DIRECTORIES",
}

// gitDiscoveryEnvOverride returns the name of the first variable from
// gitDiscoveryEnvVars that is set, or "" when none is. It is the single home
// for that check: both the walk and needsGitFallback ask it rather than each
// testing its own subset.
func gitDiscoveryEnvOverride() string {
	for _, name := range gitDiscoveryEnvVars {
		if os.Getenv(name) != "" {
			return name
		}
	}
	return ""
}

// safeRepoExtensions lists the extensions.* keys that cannot change how the
// branch, the remote URL or the work tree are resolved. Anything else (most
// importantly extensions.refstorage=reftable, where .git/HEAD is the decoy
// "ref: refs/heads/.invalid") has to be refused. extensions.worktreeConfig is
// handled separately, by reading the per-worktree config it enables.
var safeRepoExtensions = map[string]bool{
	"objectformat":       true, // sha1 or sha256; both are plain hex in HEAD
	"compatobjectformat": true,
	"preciousobjects":    true,
	"partialclone":       true,
	"relativeworktrees":  true,
	"noop":               true,
	"noop-v1":            true,
}

// repoLayout is everything the walk learned about a repository, including the
// shared config it had to parse anyway to vet it. Carrying the entries here is
// what keeps the config file parsed once per run instead of once per consumer.
type repoLayout struct {
	gitDir    string
	commonDir string
	workTree  string
	config    []configEntry // <commonDir>/config, in file order
}

// discoverRepoLayout walks up from start until it finds a .git entry, and
// returns paths only if it is certain they name the same repository
// `git rev-parse` would name.
//
// A .git directory is the normal case. A .git file holds "gitdir: <path>" and
// appears in linked worktrees and submodules; there, HEAD lives in gitDir while
// config lives in the shared commonDir, so the two are returned separately.
//
// workTree is the directory holding the .git entry. The walk resolves no
// symlinks of its own: start is expected to arrive already resolved (see
// resolveTarget), so workTree comes back in the same namespace as the caller's
// target and as `git rev-parse --show-toplevel`.
//
// Known and accepted gap: git stops the walk at a filesystem boundary unless
// GIT_DISCOVERY_ACROSS_FILESYSTEM is set, and this walk does not, because
// st_dev is not portable through the standard library. It only matters when a
// mount point sits between the target and the repository root.
func discoverRepoLayout(start string) (repoLayout, error) {
	if name := gitDiscoveryEnvOverride(); name != "" {
		return repoLayout{}, fmt.Errorf("%s is set, cannot reproduce git's repository discovery", name)
	}

	dir, err := filepath.Abs(start)
	if err != nil {
		return repoLayout{}, fmt.Errorf("failed to resolve %q: %w", start, err)
	}

	for {
		candidate := filepath.Join(dir, ".git")
		info, statErr := os.Stat(candidate)
		switch {
		case statErr != nil:
			// keep walking up, but see the self test below first
		case info.IsDir():
			return describeRepo(candidate, dir)
		default:
			target, readErr := readGitDirFile(candidate)
			if readErr != nil {
				// git treats an unreadable .git *file* as fatal rather than
				// walking past it, so stopping here matches.
				return repoLayout{}, readErr
			}
			return describeRepo(target, dir)
		}

		// git tries, at every level and in this order, <dir>/.git as a file,
		// <dir>/.git as a directory, then <dir> itself as a git directory.
		// That last test is how it finds a bare repository, a submodule gitdir
		// or a linked-worktree gitdir used as the working directory. Skipping
		// it would let the walk sail past a real git directory and latch onto
		// an enclosing repository, which is the one unacceptable outcome, so
		// the walk stops here even though a work tree cannot be derived.
		if isGitDirItself(dir) {
			return repoLayout{}, fmt.Errorf("%s is a git directory, not a work tree", dir)
		}

		parent := filepath.Dir(dir)
		if parent == dir { // reached the filesystem root
			return repoLayout{}, errors.New("not in a git repository")
		}
		dir = parent
	}
}

// isGitDirItself reports whether dir is a git directory rather than a work
// tree, which is git's third test at every level of the walk.
//
// The HEAD pre-check keeps the cost to one Lstat for the overwhelmingly common
// case of an ordinary parent directory, and, more importantly, keeps a stray
// file named "commondir" somewhere up the tree from aborting the whole walk.
func isGitDirItself(dir string) bool {
	if _, err := os.Lstat(filepath.Join(dir, "HEAD")); err != nil {
		return false
	}
	commonDir, err := resolveCommonDir(dir)
	if err != nil {
		// A gitdir whose commondir pointer cannot be read is still a gitdir.
		return true
	}
	return checkGitDirLayout(dir, commonDir) == nil
}

// describeRepo completes and vets a discovery hit.
//
// Every check below refuses rather than guesses. That cuts both ways on
// purpose: git skips a .git directory that fails its own validity test and
// keeps walking, but silently continuing here would risk naming an outer
// repository whenever this check is stricter than git's, which is the one
// unacceptable outcome. An error only costs the caller a fallback to the git
// binary.
func describeRepo(gitDir, workTree string) (repoLayout, error) {
	commonDir, err := resolveCommonDir(gitDir)
	if err != nil {
		return repoLayout{}, err
	}
	if err := checkGitDirLayout(gitDir, commonDir); err != nil {
		return repoLayout{}, fmt.Errorf("%s is not a usable git directory: %w", gitDir, err)
	}
	entries, err := readConfigFile(filepath.Join(commonDir, "config"))
	if err != nil {
		return repoLayout{}, fmt.Errorf("%s: %w", gitDir, err)
	}
	if err := checkRepoConfig(entries, gitDir, commonDir, workTree); err != nil {
		return repoLayout{}, fmt.Errorf("%s: %w", gitDir, err)
	}
	return repoLayout{gitDir: gitDir, commonDir: commonDir, workTree: workTree, config: entries}, nil
}

const (
	gitFilePrefix = "gitdir: "
	// refPrefix is the namespace every ref name lives under; HEAD must point
	// somewhere inside it for a directory to be a repository at all.
	refPrefix = "refs/"
)

// readGitDirFile parses a ".git" file of the form "gitdir: <path>". A relative
// path is resolved against the directory holding the .git file.
//
// The format is matched as strictly as git's read_gitfile_gently(): the prefix
// includes exactly one space, and only trailing newlines are stripped. Trimming
// more would accept files git rejects and, worse, turn a padded pointer into a
// path git never resolves to.
func readGitDirFile(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("failed to read %s: %w", path, err)
	}
	content := strings.TrimRight(string(raw), "\r\n")

	target, ok := strings.CutPrefix(content, gitFilePrefix)
	if !ok || target == "" {
		return "", fmt.Errorf("invalid gitfile format: %s", path)
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(path), target)
	}
	return filepath.Clean(target), nil
}

// resolveCommonDir returns the shared git directory for a linked worktree,
// whose gitdir holds only HEAD and its own refs while config, objects and refs
// stay in the common dir. Absent a commondir file, gitDir is already the
// common dir.
func resolveCommonDir(gitDir string) (string, error) {
	path := filepath.Join(gitDir, "commondir")
	raw, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return gitDir, nil
	case err != nil:
		// git dies on an unreadable commondir; guessing gitDir here would
		// silently point config lookups at the wrong file.
		return "", fmt.Errorf("failed to read %s: %w", path, err)
	}

	common := strings.TrimRight(string(raw), "\r\n")
	if common == "" {
		return "", fmt.Errorf("%s is empty", path)
	}
	if !filepath.IsAbs(common) {
		common = filepath.Join(gitDir, common)
	}
	return filepath.Clean(common), nil
}

// checkGitDirLayout mirrors git's is_git_directory(): a valid HEAD in the
// gitdir, plus objects/ and refs/ in the common dir. Without it, any directory
// that merely happens to be named .git would be taken for a repository.
func checkGitDirLayout(gitDir, commonDir string) error {
	if err := validateHeadRef(filepath.Join(gitDir, "HEAD")); err != nil {
		return err
	}
	for _, name := range []string{"objects", "refs"} {
		path := filepath.Join(commonDir, name)
		info, err := os.Stat(path)
		if err != nil {
			return fmt.Errorf("missing %s: %w", name, err)
		}
		if !info.IsDir() {
			return fmt.Errorf("%s is not a directory", path)
		}
	}
	return nil
}

// validateHeadRef mirrors git's validate_headref(): HEAD must be a symlink into
// refs/, a "ref:" pointing into refs/, or a raw object id. It only decides
// whether the directory is a repository at all: branchFromHEAD is the stricter
// gate on the value actually returned to the caller.
func validateHeadRef(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("missing HEAD: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(path)
		if err != nil {
			return fmt.Errorf("failed to read the HEAD symlink: %w", err)
		}
		if !strings.HasPrefix(target, refPrefix) {
			return fmt.Errorf("HEAD symlinks to %q, which is not a ref", target)
		}
		return nil
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("failed to read HEAD: %w", err)
	}
	head := string(raw)
	if ref, ok := strings.CutPrefix(head, "ref:"); ok {
		if strings.HasPrefix(strings.TrimLeft(ref, " \t\n\v\f\r"), refPrefix) {
			return nil
		}
	}
	if isHexSHA(strings.TrimSpace(head)) {
		return nil
	}
	return fmt.Errorf("HEAD is neither a ref nor an object id: %q", strings.TrimSpace(head))
}

// checkRepoConfig refuses the repository shapes where the paths found by the
// walk would not be the ones git uses: an unknown on-disk format, a bare
// repository (no work tree at all), or a relocated work tree.
func checkRepoConfig(entries []configEntry, gitDir, commonDir, workTree string) error {
	if version, ok := lastConfigValue(entries, "core.repositoryformatversion"); ok && version != "0" && version != "1" {
		return fmt.Errorf("unsupported repository format version %q", version)
	}

	worktreeConfig := false
	for _, e := range entries {
		name, ok := strings.CutPrefix(e.key, "extensions.")
		if !ok {
			continue
		}
		switch {
		case name == "refstorage":
			if !strings.EqualFold(e.value, "files") {
				return fmt.Errorf("unsupported ref storage %q", e.value)
			}
		case name == "worktreeconfig":
			// Rejecting on the key alone would be too blunt: `git
			// sparse-checkout set`, `scalar clone` and `scalar register` all
			// turn this on permanently, so every sparse-checkout and Scalar
			// user would lose the fast path for good. Read the extra config
			// file instead.
			on, known := configBool(e.value)
			if !known {
				return fmt.Errorf("unrecognized extensions.worktreeConfig value %q", e.value)
			}
			worktreeConfig = on
		case !safeRepoExtensions[name]:
			return fmt.Errorf("unsupported repository extension %q", name)
		}
	}

	if worktreeConfig {
		// The per-worktree file lives in the *current* worktree's gitdir, which
		// for the main worktree is the common dir. Checked against git 2.54: a
		// linked worktree honours its own worktrees/<n>/config.worktree for
		// both core.bare and core.worktree, and the main worktree's
		// .git/config.worktree does not leak into it.
		wtEntries, err := readOptionalConfigFile(filepath.Join(gitDir, "config.worktree"))
		if err != nil {
			return err
		}
		if err := checkWorkTreeKeys(wtEntries, gitDir, workTree); err != nil {
			return err
		}
	}

	// With the extension off, the shared config's core.bare and core.worktree
	// are honoured only in the main worktree: inside a linked worktree git
	// ignores them (checked against git 2.54, including a worktree of a
	// submodule, whose shared config always carries core.worktree).
	//
	// This shortcut is coupled to extensions.worktreeConfig and must not be
	// read on its own. Turning the extension on flips the behaviour: git 2.54
	// then honours the *shared* core.bare and core.worktree in a linked
	// worktree too, so a shared core.worktree really does relocate
	// --show-toplevel there. Skipping the check in that state would report a
	// work tree git does not use.
	if !worktreeConfig && gitDir != commonDir {
		return nil
	}
	return checkWorkTreeKeys(entries, gitDir, workTree)
}

// checkWorkTreeKeys refuses the core.bare / core.worktree settings that would
// make git report a work tree other than the one the walk found.
//
// Each config file is vetted on its own rather than merged first. That is
// stricter than git, which lets config.worktree override the shared config, but
// the extra strictness can only cost a fallback, never a wrong answer.
func checkWorkTreeKeys(entries []configEntry, gitDir, workTree string) error {
	if value, ok := lastConfigValue(entries, "core.bare"); ok {
		bare, known := configBool(value)
		if !known {
			return fmt.Errorf("unrecognized core.bare value %q", value)
		}
		if bare {
			return errors.New("repository is bare, it has no work tree")
		}
	}

	// core.worktree relocates the work tree. Submodules set it to the directory
	// that holds the .git file, which is exactly what the walk found; anything
	// else means git would report a different toplevel. A relative value is
	// resolved against the gitdir, including for a linked worktree.
	value, ok := lastConfigValue(entries, "core.worktree")
	if !ok {
		return nil
	}
	configured := value
	if !filepath.IsAbs(configured) {
		configured = filepath.Join(gitDir, configured)
	}
	if filepath.Clean(configured) != workTree {
		return fmt.Errorf("core.worktree points at %q, not at %q", filepath.Clean(configured), workTree)
	}
	return nil
}

// readConfigFile parses a git config file from disk.
func readConfigFile(path string) ([]configEntry, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("failed to open %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	entries, err := parseGitConfig(f)
	if err != nil {
		return nil, fmt.Errorf("failed to parse %s: %w", path, err)
	}
	return entries, nil
}

// readOptionalConfigFile is readConfigFile for a file git tolerates the absence
// of. Only a missing file is benign: an unreadable or malformed one is an error,
// because its contents could have changed the answer.
func readOptionalConfigFile(path string) ([]configEntry, error) {
	entries, err := readConfigFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return entries, err
}

// lastConfigValue returns the last value for key in file order, which is what
// `git config --get` resolves a repeated key to. It is the counterpart of
// firstConfigValue, which matches `git remote get-url` instead.
func lastConfigValue(entries []configEntry, key string) (string, bool) {
	value, found := "", false
	for _, e := range entries {
		if e.key == key {
			value, found = e.value, true
		}
	}
	return value, found
}

// configBool interprets a git boolean. The second result reports whether the
// value was understood at all: git also accepts any non-zero integer, so an
// unrecognized value must not be assumed false.
func configBool(value string) (result, known bool) {
	switch strings.ToLower(value) {
	case "true", "yes", "on", "1":
		return true, true
	case "false", "no", "off", "0", "":
		return false, true
	}
	return false, false
}

// needsGitFallback reports whether the pure-Go path must defer to the git
// binary. It is deliberately conservative: a false positive costs one fork, a
// false negative costs a wrong URL.
//
// The work is delegated to configScanner, which parses every scope git would
// read and follows its include directives, so that an include only disqualifies
// the fast path when the file it pulls in really does define something the
// answer depends on.
//
// remoteURL is the remote's first configured url, the one the fast path would
// report; an insteadOf whose prefix it does not start with cannot change it.
func needsGitFallback(gitDir, commonDir, remoteName, remoteURL string) bool {
	if gitDiscoveryEnvOverride() != "" {
		return true
	}
	// Both of git's environment config channels inject settings (including
	// url.*.insteadOf) that no file scan can see. GIT_CONFIG_COUNT/KEY/VALUE
	// is the documented one; GIT_CONFIG_PARAMETERS is what `git -c ...` exports
	// to its subprocesses, which is exactly how gopen runs when invoked as the
	// documented git alias.
	for _, name := range []string{"GIT_CONFIG_COUNT", "GIT_CONFIG_PARAMETERS"} {
		if os.Getenv(name) != "" {
			return true
		}
	}

	s := configScanner{gitDir: gitDir, remoteURLKey: "remote." + remoteName + ".url", remoteURL: remoteURL}
	for _, p := range outerConfigScopePaths() {
		if s.scanFile(p, false, 0) {
			return true
		}
	}
	for _, p := range repoConfigScopePaths(gitDir, commonDir) {
		if s.scanFile(p, true, 0) {
			return true
		}
	}
	return false
}

// outerConfigScopePaths lists the system and global config files, the scopes
// that sit above the repository. Paths that do not exist are harmless; they
// simply contribute nothing.
//
// Known and accepted gap: the system config path is compiled into the git
// binary (ETC_GITCONFIG), so it can only be guessed. systemConfigPaths covers
// the standard location and the one implied by where git sits on PATH, which
// together cover Homebrew, the usual Linux packages and Git for Windows. A git
// built with an unusual prefix would have its system config missed.
func outerConfigScopePaths() []string {
	var paths []string

	// git_env_bool: only a true-ish value suppresses the system config, and an
	// uninterpretable one is treated as "read it", which is the safe side here.
	if on, known := configBool(os.Getenv("GIT_CONFIG_NOSYSTEM")); !on || !known {
		if p := os.Getenv("GIT_CONFIG_SYSTEM"); p != "" {
			paths = append(paths, p)
		} else {
			paths = append(paths, systemConfigPaths()...)
		}
	}

	if p := os.Getenv("GIT_CONFIG_GLOBAL"); p != "" {
		return append(paths, p)
	}
	// git reads both the XDG file and ~/.gitconfig, and falls back to
	// ~/.config/git/config when XDG_CONFIG_HOME is unset.
	home, hasHome := gitHomeDir()
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		paths = append(paths, filepath.Join(xdg, "git", "config"))
	} else if hasHome {
		paths = append(paths, filepath.Join(home, ".config", "git", "config"))
	}
	if hasHome {
		paths = append(paths, filepath.Join(home, ".gitconfig"))
	}
	return paths
}

// gitHomeDir returns the directory git means by "~" and by $HOME.
//
// $HOME comes first because that is the only variable git interpolates. On
// Windows os.UserHomeDir() reads %USERPROFILE% instead, and the two differ
// under cmd.exe or PowerShell (git's own startup synthesizes HOME there) and
// whenever HOME is overridden; scanning the wrong ~/.gitconfig would miss an
// insteadOf and hand back a URL git does not use. Both the config scan and the
// "~/" expansion go through here so they cannot drift apart again.
func gitHomeDir() (string, bool) {
	if home := os.Getenv("HOME"); home != "" {
		return home, true
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "", false
	}
	return home, true
}

// repoConfigScopePaths lists the repository's own config files: the shared one
// and the per-worktree ones.
func repoConfigScopePaths(gitDir, commonDir string) []string {
	var paths []string
	if commonDir != "" {
		paths = append(paths, filepath.Join(commonDir, "config"))
	}
	// The per-worktree file is read whenever extensions.worktreeConfig is on.
	// Scanning it unconditionally is cheaper than deciding whether it applies,
	// and a stale file that git ignores can only cost a fork.
	if gitDir != "" {
		paths = append(paths, filepath.Join(gitDir, "config.worktree"))
	}
	if commonDir != "" && commonDir != gitDir {
		paths = append(paths, filepath.Join(commonDir, "config.worktree"))
	}
	return paths
}

// systemConfigPaths guesses where git's system-wide config lives.
func systemConfigPaths() []string {
	paths := []string{filepath.Join("/etc", "gitconfig")}

	// A prefixed install keeps it next to the binary: /opt/homebrew/bin/git
	// implies /opt/homebrew/etc/gitconfig, C:\Program Files\Git\cmd\git.exe
	// implies C:\Program Files\Git\etc\gitconfig.
	if bin, err := exec.LookPath("git"); err == nil {
		if abs, err := filepath.Abs(bin); err == nil {
			prefix := filepath.Dir(filepath.Dir(abs))
			paths = append(paths, filepath.Join(prefix, "etc", "gitconfig"))
			paths = append(paths, filepath.Join(prefix, "mingw64", "etc", "gitconfig"))
		}
	}
	// Git for Windows also honours a machine-wide file under ProgramData.
	if pd := os.Getenv("ProgramData"); pd != "" {
		paths = append(paths, filepath.Join(pd, "Git", "config"))
	}
	return paths
}

const (
	// maxIncludeDepth mirrors git's MAX_INCLUDE_DEPTH. Checked against git
	// 2.54: a chain of ten nested includes is read, an eleventh aborts the
	// whole command with "exceeded maximum include depth (10)". Matching the
	// number matters because past it git fails, so the fast path must fail too
	// rather than quietly answer where git would not.
	maxIncludeDepth = 10

	// maxIncludeFiles bounds how many files one scan may open, so a config that
	// fans out at every level cannot make the fast path slower than the fork it
	// replaces. Reaching it means falling back.
	maxIncludeFiles = 128
)

// configScanner decides whether anything in the config scopes could make the
// fast path's answer differ from git's.
//
// It resolves include directives rather than refusing on sight: an include only
// matters when the file it pulls in actually defines something the answer
// depends on, and `includeIf` is common enough in corporate setups that
// refusing on the keyword alone disabled the fast path for entire populations.
//
// The scanner never merges what it finds. It only ever answers "the git binary
// must handle this", so every uncertainty resolves to a fallback.
type configScanner struct {
	gitDir       string // the repository's git directory, for gitdir: conditions
	remoteURLKey string // remote.<name>.url, the one key the fast path reads
	remoteURL    string // its value; "" means unknown, so any URL rewrite disqualifies

	gitDirReal string // symlink-resolved gitDir, computed on first use
	resolved   bool   // whether gitDirReal has been computed
	filesRead  int
	forced     bool // git would abort where the scan could not follow it
}

// scanFile reports whether path, or anything it includes, forces the fallback.
//
// own marks the repository's own config files. Those the fast path reads and
// vets itself, so only a URL rewrite disqualifies them. Every other file
// (system, global, and anything included from anywhere) is judged more strictly
// because its contents are never merged in.
func (s *configScanner) scanFile(path string, own bool, depth int) bool {
	s.filesRead++
	if s.filesRead > maxIncludeFiles {
		return true
	}

	entries, err := readConfigFile(path)
	if err != nil {
		// An absent file contributes nothing. An unreadable or malformed one
		// could hold anything, and git may well parse what this cannot.
		return !errors.Is(err, os.ErrNotExist)
	}

	for _, e := range entries {
		if rewritesRemoteURL(e.key) && s.rewriteMayApply(e.value) {
			return true
		}
		if !own && (e.key == s.remoteURLKey || affectsRepoLayout(e.key)) {
			return true
		}

		cond, isInclude := includeDirective(e.key)
		if !isInclude {
			continue
		}
		if cond != "" {
			mayHold := s.conditionMayHold(cond)
			if s.forced {
				return true
			}
			if !mayHold {
				continue
			}
		}
		if depth+1 > maxIncludeDepth {
			return true // git aborts past this depth
		}
		target, ok := s.includeTarget(e.value, path)
		if !ok {
			return true
		}
		if s.scanFile(target, false, depth+1) {
			return true
		}
	}
	return false
}

// rewritesRemoteURL reports whether key is a url.<base>.insteadOf or
// url.<base>.pushInsteadOf, the directives that rewrite a remote's URL. They
// disqualify the fast path from any scope, including the repository's own
// config, because the fast path reports the raw configured URL.
func rewritesRemoteURL(key string) bool {
	return strings.HasPrefix(key, "url.") &&
		(strings.HasSuffix(key, ".insteadof") || strings.HasSuffix(key, ".pushinsteadof"))
}

// rewriteMayApply reports whether an insteadOf or pushInsteadOf value could
// rewrite the remote URL. git rewrites a URL only when it starts with the value,
// so a rule for another host must not cost the fast path. An empty value
// prefixes everything and an unknown URL matches anything: both fall back.
func (s *configScanner) rewriteMayApply(value string) bool {
	return s.remoteURL == "" || strings.HasPrefix(s.remoteURL, value)
}

// affectsRepoLayout reports whether key could move the work tree or change how
// the repository is read. checkRepoConfig vets these in the repository's own
// config; seeing one anywhere else means the scan is out of its depth.
//
// Checked against git 2.54, these keys are in fact ignored outside the
// repository's own config file, includes included, so this over-matches. That
// only ever costs a fork, and it keeps the rule one sentence long.
func affectsRepoLayout(key string) bool {
	switch key {
	case "core.bare", "core.worktree", "core.repositoryformatversion":
		return true
	}
	return strings.HasPrefix(key, "extensions.")
}

// includeDirective reports whether key is an include directive, and returns the
// includeIf condition it carries. An unconditional include.path yields an empty
// condition.
//
// git honours exactly two spellings: include.path with no subsection, and
// includeIf.<condition>.path, where the condition is everything up to the last
// dot and must not be empty. [include "sub"] path is silently ignored, verified
// against git 2.54.
func includeDirective(key string) (cond string, ok bool) {
	if key == "include.path" {
		return "", true
	}
	rest, isConditional := strings.CutPrefix(key, "includeif.")
	if !isConditional {
		return "", false
	}
	cond, name, ok := strings.CutLast(rest, ".")
	if !ok || cond == "" || name != "path" {
		return "", false
	}
	return cond, true
}

// includeTarget resolves an include path the way git's handle_path_include
// does: "~/" expands, and a relative path is taken against the directory of the
// file carrying the directive. The second result is false when the target
// cannot be named with certainty, which sends the caller to git.
func (s *configScanner) includeTarget(value, from string) (string, bool) {
	// `path =` with nothing after it, and a literal `path = true`, are both
	// indistinguishable from the implicit boolean git dies on ("missing value
	// for include.path"). Refuse rather than resolve the wrong file.
	if value == "" || value == "true" {
		return "", false
	}

	p, ok := expandHome(value)
	if !ok {
		return "", false
	}
	switch {
	case filepath.IsAbs(p):
		return p, true
	case os.IsPathSeparator(p[0]):
		// Rooted but drive-less, which only happens on Windows. git resolves it
		// against the current drive; this cannot, so it refuses.
		return "", false
	default:
		return filepath.Join(filepath.Dir(from), p), true
	}
}

// expandHome applies git's interpolate_path with real_home off: only "~/" is
// expanded, and only from the home directory git itself uses (see gitHomeDir).
// "~other/" needs the password database and "%(prefix)/" needs git's
// compiled-in install prefix, so both are refused.
func expandHome(p string) (string, bool) {
	if strings.HasPrefix(p, "%(prefix)/") {
		return "", false
	}
	rest, isTilde := strings.CutPrefix(p, "~")
	if !isTilde {
		return p, true
	}
	if rest != "" && rest[0] != '/' {
		return "", false
	}
	home, ok := gitHomeDir()
	if !ok {
		return "", false
	}
	return home + rest, true
}

// conditionMayHold reports whether an includeIf condition could be true.
//
// Only the plain gitdir: form is evaluated. gitdir/i: brings ASCII case folding
// into the glob, onbranch: matches the checked-out branch and
// hasconfig:remote.*.url: matches every configured remote URL; none is
// reproduced here, so each reports "maybe", which costs nothing more than
// reading the file it would include and judging that on its contents.
//
// An unrecognized condition is skipped outright because git treats it as false.
func (s *configScanner) conditionMayHold(cond string) bool {
	switch {
	case strings.HasPrefix(cond, "gitdir:"):
		return s.gitDirMayMatch(strings.TrimPrefix(cond, "gitdir:"))
	case strings.HasPrefix(cond, "gitdir/i:"),
		strings.HasPrefix(cond, "onbranch:"),
		strings.HasPrefix(cond, "hasconfig:remote.*.url:"):
		return true
	default:
		return false
	}
}

// gitDirMayMatch evaluates a gitdir: condition against the repository's git
// directory, mirroring git's include_by_gitdir over the subset it can reproduce
// exactly: an absolute pattern with no wildcards. Anything else answers
// "maybe".
//
// git matches the pattern with wildmatch(WM_PATHNAME) against the
// symlink-resolved git directory, after appending "**" to a pattern that ends
// in a separator. Without wildcards that reduces to a prefix test for a
// directory pattern and an equality test otherwise. When the first comparison
// fails git retries against a symlink-resolved pattern, which is the second
// pass below; its realpath tolerates a missing final component and fails on
// anything missing earlier, and a failed retry is a definite non-match.
func (s *configScanner) gitDirMayMatch(pattern string) bool {
	if filepath.Separator != '/' {
		// git normalizes both sides to forward slashes on Windows and this does
		// not, so the comparison would not be git's.
		return true
	}
	if pattern == "" || strings.ContainsAny(pattern, `*?[]\`) {
		return true
	}

	p, ok := s.expandRealHome(pattern)
	if !ok || !strings.HasPrefix(p, "/") {
		// A relative pattern gains a "**/" prefix and a "./" one is taken
		// against the including file; neither is reproduced here.
		return true
	}
	text, ok := s.realGitDir()
	if !ok {
		return true
	}
	if literalGitDirMatch(p, text) {
		return true
	}

	resolved, err := filepath.EvalSymlinks(strings.TrimSuffix(p, "/"))
	switch {
	case err == nil:
		if strings.HasSuffix(p, "/") {
			resolved += "/"
		}
		return literalGitDirMatch(resolved, text)
	case errors.Is(err, os.ErrNotExist):
		// git's realpath fails the same way, leaving the condition false. A
		// path that does not exist also cannot be the git directory, which does.
		return false
	default:
		return true
	}
}

// literalGitDirMatch applies the wildcard-free case of git's gitdir matching: a
// pattern ending in a separator gains an implicit "**" and so matches anything
// beneath it, while any other pattern must equal the git directory exactly.
func literalGitDirMatch(pattern, gitDir string) bool {
	if strings.HasSuffix(pattern, "/") {
		return strings.HasPrefix(gitDir, pattern)
	}
	return gitDir == pattern
}

// realGitDir resolves the git directory's symlinks once per scan, which is the
// text git compares a gitdir: pattern against.
func (s *configScanner) realGitDir() (string, bool) {
	if !s.resolved {
		s.resolved = true
		if real, err := filepath.EvalSymlinks(s.gitDir); err == nil {
			s.gitDirReal = real
		} else {
			// git resolves it with die_on_error set, so it would abort here.
			s.forced = true
		}
	}
	return s.gitDirReal, s.gitDirReal != ""
}

// expandRealHome is expandHome for an includeIf condition, where git resolves
// the home directory's symlinks before splicing it in.
func (s *configScanner) expandRealHome(p string) (string, bool) {
	expanded, ok := expandHome(p)
	if !ok || !strings.HasPrefix(p, "~") {
		return expanded, ok
	}
	rawHome, ok := gitHomeDir()
	if !ok {
		return "", false
	}
	home, err := filepath.EvalSymlinks(rawHome)
	if err != nil {
		// git resolves it with die_on_error set, so it would abort here.
		s.forced = true
		return "", false
	}
	return home + strings.TrimPrefix(p, "~"), true
}

// readRepoContextFromDisk builds a repoContext by reading .git directly, with
// no subprocess. It errors rather than guessing whenever the on-disk state is
// not something it fully understands, so the caller can fall back to git.
func readRepoContextFromDisk(targetPath, remoteName string) (repoContext, error) {
	dir, target, err := resolveTarget(targetPath)
	if err != nil {
		return repoContext{}, err
	}

	layout, err := discoverRepoLayout(dir)
	if err != nil {
		return repoContext{}, err
	}

	// firstConfigValue, not lastConfigValue: `git remote get-url` returns a
	// remote's *first* url line.
	remoteURL, ok := firstConfigValue(layout.config, "remote."+remoteName+".url")
	if !ok {
		return repoContext{}, fmt.Errorf("no URL configured for remote %q", remoteName)
	}

	// The walk only vets the repository's shape. This is the second gate, on
	// the configuration that could rewrite the URL out from under us.
	if needsGitFallback(layout.gitDir, layout.commonDir, remoteName, remoteURL) {
		return repoContext{}, errors.New("configuration in scope can rewrite the remote URL")
	}

	branch, commit, err := branchFromHEAD(layout.gitDir)
	if err != nil {
		return repoContext{}, err
	}

	// Unborn branch: HEAD names a branch that has no commit yet, right after
	// `git init` or `git checkout --orphan`. Deliberate choice, checked against
	// git 2.54: `git branch --show-current` prints the name but
	// `git rev-parse --abbrev-ref HEAD` exits 128, and rev-parse is what the
	// subprocess path runs and what gopen has always matched. Answering here
	// would be a silent divergence *and* a URL for a branch no forge has yet,
	// so refuse and let the fallback produce the same error gopen returned
	// before the fast path existed.
	if commit == "" && !branchIsBorn(layout.commonDir, branch) {
		return repoContext{}, fmt.Errorf("branch %q has no commit yet", branch)
	}

	relPath, err := relativeToRoot(layout.workTree, target)
	if err != nil {
		return repoContext{}, err
	}

	baseURL, err := remoteWebURL(remoteURL)
	if err != nil {
		return repoContext{}, fmt.Errorf("remote %q: %w", remoteName, err)
	}

	return repoContext{
		baseURL: baseURL,
		branch:  branch,
		commit:  commit,
		relPath: relPath,
	}, nil
}

// resolveTarget returns the directory the walk must start from and the target
// path expressed in that same namespace.
//
// Both come back symlink-resolved because that is what git does: it chdirs into
// the directory it was pointed at and calls getcwd(), which always reports the
// physical path. Leaving the directory unresolved would discover the repository
// holding a symlink rather than the one holding its destination: a plausible
// URL for the wrong repository entirely.
//
// The final component is resolved only when it *is* the directory. A symlinked
// target file keeps its own name: git resolves the directory it runs in, never
// the pathspec, so `gopen b/link.txt` reports b/link.txt and not the file it
// points at.
func resolveTarget(targetPath string) (dir, target string, err error) {
	dir, err = containingDir(targetPath)
	if err != nil {
		return "", "", err
	}

	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", "", fmt.Errorf("failed to resolve %q: %w", dir, err)
	}
	if dir == targetPath {
		return resolved, resolved, nil
	}
	return resolved, filepath.Join(resolved, filepath.Base(targetPath)), nil
}

// containingDir returns targetPath itself when it is a directory, otherwise its
// parent.
func containingDir(targetPath string) (string, error) {
	info, err := os.Stat(targetPath)
	if err != nil {
		return "", fmt.Errorf("failed to stat path: %w", err)
	}
	if info.IsDir() {
		return targetPath, nil
	}
	return filepath.Dir(targetPath), nil
}

// relativeToRoot computes the repo-relative path, mapping the root itself to "".
// The result uses forward slashes: it becomes a URL path, and escapeURLPath
// splits on "/" only, so a Windows backslash would be percent-encoded instead.
func relativeToRoot(root, targetPath string) (string, error) {
	rel, err := filepath.Rel(root, targetPath)
	if err != nil {
		return "", fmt.Errorf("failed to compute relative path: %w", err)
	}
	if rel == "." {
		return "", nil
	}
	return filepath.ToSlash(rel), nil
}
