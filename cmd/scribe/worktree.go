package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// worktreeMainRoot returns the main checkout's root when path is a
// LINKED git worktree (created via `git worktree add`), and "" when it
// is a main checkout, not a git repo, or unreadable.
//
// Detection: in a linked worktree `git rev-parse --git-dir` resolves to
// <main>/.git/worktrees/<name> while `--git-common-dir` resolves to
// <main>/.git — they differ. In a main checkout both are ".git". The
// main root is the parent of the common dir.
//
// Why discovery cares: every worktree of a repo shares the repo's
// knowledge; enrolling each as its own project means duplicate
// extraction and a noisy manifest (one entry per ticket branch). The
// worktree paths are still recorded on the main project's entry so
// drop files and .claude/research/ written inside a worktree — which
// can differ per branch and are exactly the high-value handoffs — keep
// being collected.
func worktreeMainRoot(path string) string {
	// One rev-parse answers both: it prints one line per flag, in order.
	// doctor runs this for every manifest entry, so a second git process
	// per project showed up in its budget (#178).
	dirs := strings.Split(runCmd(path, "git", "rev-parse", "--git-dir", "--git-common-dir"), "\n")
	if len(dirs) != 2 {
		return ""
	}
	gitDir, commonDir := dirs[0], dirs[1]
	if gitDir == "" || commonDir == "" || gitDir == commonDir {
		return ""
	}
	if !filepath.IsAbs(commonDir) {
		commonDir = filepath.Join(path, commonDir)
	}
	main := filepath.Dir(filepath.Clean(commonDir))
	// Sanity: the common dir must actually be a .git directory and the
	// derived main root must not be the path itself.
	if filepath.Base(commonDir) != ".git" || main == filepath.Clean(path) {
		return ""
	}
	return main
}

// claudeWorktreeDir is where Claude Code creates worktrees inside a repo.
const claudeWorktreeDir = "/.claude/worktrees/"

// sessionScopePath returns the path a session's scope is judged by. A
// path that exists is its own scope. A removed worktree (usually removed
// once its PR merges) has no git remote left to identify it, so it is
// judged as its main checkout: the manifest entry that recorded it, or
// else <repo> for <repo>/.claude/worktrees/<name>[/...] when <repo>/.git
// still exists. The .git check stops git from searching upward and
// taking the remote of an unrelated repo above <repo>. Any other missing
// path is returned as is, so sources.allowed_remotes rejects it.
// Issue #180.
//
// "Removed" covers two states. The folder is gone, or the folder is
// still there (build output often keeps it alive) but its git metadata
// was pruned: see prunedGitdir.
func sessionScopePath(manifest *Manifest, path string) string {
	if path == "" {
		return path
	}
	_, err := os.Stat(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return path
	}
	gone := err != nil
	if gone {
		if entry := manifest.entryForPath(path); entry != nil && entry.Path != "" {
			return entry.Path
		}
	} else if gitdir := prunedGitdir(path); gitdir != "" {
		if entry := manifest.entryForPath(path); entry != nil && entry.Path != "" {
			// A leftover folder enrolled on its own (discovery enrolls
			// one once git stops calling it a worktree) answers for
			// itself, like a deleted one does: its own pending or
			// approved state decides, not the repo's.
			if samePath(entry.Path, path) {
				return path
			}
			if worktreeGitdirOf(gitdir, entry.Path) {
				return entry.Path
			}
		}
	}
	repo, rest, found := strings.Cut(path, claudeWorktreeDir)
	if !found || repo == "" {
		return path
	}
	if !gone {
		// The session may have run in a subfolder; the .git file sits
		// at the worktree's root. A checkout nested below that root (a
		// clone in third_party/, say) has its own remote and keeps
		// answering for itself.
		name, _, _ := strings.Cut(rest, "/")
		root := repo + claudeWorktreeDir + name
		if !worktreeGitdirOf(prunedGitdir(root), repo) || checkoutBetween(root, path) {
			return path
		}
		if entry := manifest.entryForPath(root); entry != nil && samePath(entry.Path, root) {
			return path // enrolled on its own, see above
		}
	}
	if _, err := os.Lstat(filepath.Join(repo, ".git")); err != nil {
		return path
	}
	return repo
}

// prunedGitdir returns the gitdir a removed linked worktree's .git FILE
// still points at, or "" when dir is anything else: no .git file, or one
// whose gitdir exists. A worktree is in this state after `git worktree
// prune`, or when <repo>/.git/worktrees/<name> is removed while untracked
// files keep the folder. git does not search upward from such a folder.
// It fails ("gitfile does not point to a valid repository"), so the
// folder has no remote, exactly like a deleted one.
func prunedGitdir(dir string) string {
	gitFile := filepath.Join(dir, ".git")
	info, err := os.Lstat(gitFile)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 4096 {
		return ""
	}
	data, err := os.ReadFile(gitFile)
	if err != nil {
		return ""
	}
	line, _, _ := strings.Cut(strings.TrimSpace(string(data)), "\n")
	target, ok := strings.CutPrefix(line, "gitdir:")
	if !ok {
		return ""
	}
	target = strings.TrimSpace(target)
	if target == "" {
		return ""
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(dir, target)
	}
	if _, err := os.Stat(target); !errors.Is(err, fs.ErrNotExist) {
		return ""
	}
	return filepath.Clean(target)
}

// worktreeGitdirOf reports whether gitdir is <repo>/.git/worktrees/<name>,
// the place git keeps a linked worktree's metadata. It ties a pruned
// worktree to the repo it is about to be judged as: the .git file of
// some other repo's worktree, left in the same folder, does not pass.
// git writes physical paths, so the comparison tolerates symlinks.
func worktreeGitdirOf(gitdir, repo string) bool {
	if gitdir == "" || repo == "" {
		return false
	}
	worktrees := filepath.Dir(gitdir)
	return filepath.Base(worktrees) == "worktrees" && samePath(filepath.Dir(worktrees), filepath.Join(repo, ".git"))
}

// checkoutBetween reports whether a folder from path up to root, root
// itself excluded, is a git checkout. path must be at or under root.
func checkoutBetween(root, path string) bool {
	root = filepath.Clean(root)
	for dir := filepath.Clean(path); len(dir) > len(root); dir = filepath.Dir(dir) {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return true
		}
	}
	return false
}

// sessionGitCache memoizes the git lookups the session scope gates make,
// keyed by folder. One `scribe status` or sync pass judges every session
// in ccrider, thousands of rows over a handful of folders, and each
// lookup starts a git process. Process-lifetime caching is safe for the
// same reason evalSymlinksCache is: scribe is a short-lived CLI, and a
// remote added mid-run is picked up by the next one. Discovery and
// `projects add` keep the uncached lookups.
var sessionRemoteKeyCache, sessionCheckoutCache sync.Map

// sessionRemoteKey is repoLedgerKey, memoized for the session gates.
func sessionRemoteKey(path string) string {
	if v, ok := sessionRemoteKeyCache.Load(path); ok {
		s, _ := v.(string)
		return s
	}
	key := repoLedgerKey(path)
	sessionRemoteKeyCache.Store(path, key)
	return key
}

// checkoutRoots names the checkout a folder belongs to. top is the root
// of the work tree the folder is in. main is the root of the MAIN
// checkout: the same as top, except inside a linked worktree, where it is
// the repo the worktree was added from.
type checkoutRoots struct{ top, main string }

// sessionCheckout asks git which checkout path belongs to. Both roots
// are "" when path is not in a git work tree. A submodule, a repo with a
// separate git dir, and a worktree of a bare repo have no <main>/.git
// common dir, so each answers with its own root for both.
func sessionCheckout(path string) checkoutRoots {
	if v, ok := sessionCheckoutCache.Load(path); ok {
		roots, _ := v.(checkoutRoots)
		return roots
	}
	var roots checkoutRoots
	if out := strings.Split(runCmd(path, "git", "rev-parse", "--show-toplevel", "--git-dir", "--git-common-dir"), "\n"); len(out) == 3 && out[0] != "" && out[1] != "" && out[2] != "" {
		// git prints these relative to its PHYSICAL working directory
		// (and the common dir relative even where the git dir is
		// absolute), so a symlinked session path must be resolved
		// before a relative answer is joined to it.
		base := path
		if resolved := evalSymlinksCached(path); resolved != "" {
			base = resolved
		}
		abs := func(p string) string {
			if !filepath.IsAbs(p) {
				p = filepath.Join(base, p)
			}
			return filepath.Clean(p)
		}
		gitDir, common := abs(out[1]), abs(out[2])
		roots = checkoutRoots{top: out[0], main: out[0]}
		// Only a linked worktree has a git dir apart from the common
		// dir, and only then does the common dir name another checkout.
		if gitDir != common && filepath.Base(common) == ".git" {
			roots.main = filepath.Dir(common)
		}
	}
	sessionCheckoutCache.Store(path, roots)
	return roots
}

// nestedCheckout reports whether dir is a git checkout nested inside
// the project being walked: a Claude Code worktree under
// .claude/worktrees/, a Worktrunk worktree under .worktrees/, or a
// submodule. Each is a full copy (or a different repo) whose files
// would otherwise be listed next to the project's own, and because
// dot-dirs sort first they can fill a bounded sample before any real
// directory is reached. A linked worktree's .git is a FILE, so this
// checks for either kind of entry. The project root itself is never
// nested. Issue #131.
func nestedCheckout(projectRoot, dir string) bool {
	if filepath.Clean(dir) == filepath.Clean(projectRoot) {
		return false
	}
	_, err := os.Lstat(filepath.Join(dir, ".git"))
	return err == nil
}

// evalSymlinksCache memoizes EvalSymlinks results ("" = unresolvable).
// samePath runs per session × project × worktree in the mining
// pre-filter, so uncached it costs thousands of syscalls per sync.
// Process-lifetime caching is safe: scribe is a short-lived CLI and
// the compared paths are project roots that exist before comparison.
var evalSymlinksCache sync.Map

func evalSymlinksCached(p string) string {
	if v, ok := evalSymlinksCache.Load(p); ok {
		s, _ := v.(string)
		return s
	}
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		r = ""
	}
	evalSymlinksCache.Store(p, r)
	return r
}

// samePath reports whether two paths refer to the same directory,
// tolerating symlink asymmetry: git emits physical paths while session
// decodes are logical (macOS /var vs /private/var).
func samePath(a, b string) bool {
	if a == b {
		return true
	}
	ra, rb := evalSymlinksCached(a), evalSymlinksCached(b)
	return ra != "" && rb != "" && ra == rb
}

// recordWorktree folds a discovered worktree path into the main
// project's manifest entry. Returns true when the entry changed (caller
// saves). Idempotent; never records the main path itself. Comparisons are
// symlink-tolerant (canonicalizePath) so the same real worktree spelled
// two different ways (macOS /var vs /private/var) doesn't get recorded
// twice; the raw path is what's stored — collectionPaths only needs a
// valid, dirExists-checked directory, not a canonical one.
func (e *ProjectEntry) recordWorktree(path string) bool {
	if e == nil || path == "" {
		return false
	}
	canon := canonicalizePath(path)
	if canon == canonicalizePath(e.Path) {
		return false
	}
	for _, w := range e.Worktrees {
		if canonicalizePath(w) == canon {
			return false
		}
	}
	e.Worktrees = append(e.Worktrees, path)
	return true
}

// collectionPaths returns every path drop-file and research collection
// should scan for this project: the main checkout plus all recorded
// worktrees. Worktree dirs that no longer exist are filtered by the
// callers' dirExists checks.
func (e *ProjectEntry) collectionPaths() []string {
	if e == nil {
		return nil
	}
	out := make([]string, 0, 1+len(e.Worktrees))
	out = append(out, e.Path)
	out = append(out, e.Worktrees...)
	return out
}

// describeWorktreeFold renders the discovery log line.
func describeWorktreeFold(path, main string) string {
	return strings.TrimSpace(path) + " is a worktree of " + main
}
