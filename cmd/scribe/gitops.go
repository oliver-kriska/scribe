package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// gitSHA returns the current HEAD SHA for a git repo.
func gitSHA(repoPath string) string {
	return runCmd(repoPath, "git", "rev-parse", "HEAD")
}

// gitBranch returns the current branch name.
func gitBranch(repoPath string) string {
	return runCmd(repoPath, "git", "branch", "--show-current")
}

// gitRemoteURL returns the origin remote URL, or empty string.
func gitRemoteURL(repoPath string) string {
	return runCmd(repoPath, "git", "remote", "get-url", "origin")
}

// gitSHARE is the only shape a manifest last_sha may take. Abbreviated
// (7+) and full SHA-1/SHA-256 names pass; option-looking strings do not.
var gitSHARE = regexp.MustCompile(`^[0-9a-fA-F]{7,64}$`)

// gitChangedFiles returns files changed between two SHAs (or all files if oldSHA is empty).
func gitChangedFiles(repoPath, oldSHA string, patterns []string) []string {
	if oldSHA == "" {
		// Never synced: list every matching file. Ask git, not the
		// filesystem — findFiles skips only a fixed dir list and knows
		// nothing about .gitignore, so a gitignored dependency tree
		// (`.venv/**/site-packages` is full of *.md and *.txt) inflates
		// the count until it trips sync.max_extract_files and the
		// project is skipped on every run forever. See issue #86.
		// The incremental path below never had this problem: `git diff`
		// only ever reports tracked files.
		if files, ok := gitListFiles(repoPath, patterns); ok {
			return excludeClaudeTooling(repoPath, files)
		}
		return excludeClaudeTooling(repoPath, findFiles(repoPath, patterns))
	}

	// oldSHA comes from scripts/projects.json and is placed BEFORE the
	// `--` separator, so anything that is not a hex object name
	// (`--output=...`, `-c core.pager=...`) would be parsed by git as an
	// option. Refuse the diff and fall back to the full listing instead.
	if !gitSHARE.MatchString(oldSHA) {
		logMsg("git", "ignoring malformed last_sha for %s — listing all files", repoPath)
		return gitChangedFiles(repoPath, "", patterns)
	}
	args := make([]string, 0, 7+len(patterns))
	args = append(args, "-C", repoPath, "diff", "--name-only", oldSHA, "HEAD", "--")
	args = append(args, patterns...)
	out := runCmd("", "git", args...)
	if out == "" {
		return nil
	}
	var files []string
	for line := range strings.SplitSeq(out, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			files = append(files, filepath.Join(repoPath, line))
		}
	}
	return excludeClaudeTooling(repoPath, files)
}

// gitListFiles lists the files git would consider part of repoPath —
// tracked plus untracked-but-not-ignored — filtered by pathspec. It is the
// .gitignore-aware counterpart to findFiles, used for a project's first
// extraction where there is no old SHA to diff against.
//
// Returns ok=false when repoPath is not inside a git work tree, or git
// fails, so the caller can fall back to a plain filesystem walk. An empty
// result with ok=true is meaningful: the repo genuinely has no matching
// files.
func gitListFiles(repoPath string, patterns []string) ([]string, bool) {
	if !insideGitWorkTree(repoPath) {
		return nil, false
	}

	args := make([]string, 0, 8+len(patterns))
	args = append(args, "-C", repoPath, "ls-files",
		"--cached", "--others", "--exclude-standard", "-z", "--")
	args = append(args, patterns...)

	// -z because git quotes unusual filenames on the default line-based
	// output; NUL separation keeps them byte-exact.
	out, err := runCmdRaw("", "git", args...)
	if err != nil {
		// The work-tree probe said yes, so this is a real git failure,
		// not a plain directory — dubious-ownership under cron, a
		// corrupt index. The
		// caller silently falls back to the filesystem walk, which
		// reintroduces the #86 overcount; say so, or it is undiagnosable.
		logMsg("git", "git ls-files failed in %s (%v) — falling back to a filesystem walk, which ignores .gitignore", repoPath, err)
		return nil, false
	}

	var files []string
	for _, name := range strings.Split(string(out), "\x00") {
		if name == "" {
			continue
		}
		files = append(files, filepath.Join(repoPath, name))
	}
	return files, true
}

// gitShowBytes reads a blob by revision spec (`:path` = index,
// `:2:path`/`:3:path` = merge stages, `<sha>:path` = a commit),
// byte-exact.
func gitShowBytes(repoPath, spec string) ([]byte, error) {
	return runCmdRaw(repoPath, "git", "show", spec)
}

// gitIsDirty returns true if the working tree has changes.
func gitIsDirty(repoPath string) bool {
	out := runCmd(repoPath, "git", "status", "--porcelain")
	return out != ""
}

// pullRebase runs `git pull --rebase --autostash` in repoPath. Returns
// (ok, pulled_anything, err). Non-fatal by design for sync's preflight:
// if the KB isn't a git repo, has no remote, or the pull fails (offline,
// auth, conflict), we log and let the caller continue. "pulled_anything"
// is a cheap HEAD-changed check so callers can decide whether a reindex
// is warranted.
func pullRebase(repoPath string) (ok bool, pulled bool, err error) {
	if !hasGit(repoPath) {
		return false, false, nil
	}
	if gitRemoteURL(repoPath) == "" {
		return false, false, nil
	}
	beforeSHA := gitSHA(repoPath)
	cmd := exec.Command("git", "pull", "--rebase", "--autostash") //nolint:noctx // git subprocess, network-bound
	cmd.Dir = repoPath
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if runErr := cmd.Run(); runErr != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = runErr.Error()
		}
		// Conflicts confined to derived/regenerable files (index,
		// backlinks, digest) are resolved without a human — and any
		// other conflict aborts the rebase, so a cron-driven sync never
		// leaves the repo mid-rebase with conflict markers on disk.
		resolved, rErr := autoResolveDerivedConflicts(repoPath)
		if resolved {
			logMsg("git", "pull conflicts auto-resolved (per-file lines above)")
			invalidateRepoTrackedCache()
			afterSHA := gitSHA(repoPath)
			return true, beforeSHA != "" && afterSHA != "" && beforeSHA != afterSHA, nil
		}
		if rErr != nil {
			return false, false, fmt.Errorf("%s; %w", firstLine(msg), rErr)
		}
		return false, false, fmt.Errorf("%s", firstLine(msg))
	}
	invalidateRepoTrackedCache()
	afterSHA := gitSHA(repoPath)
	return true, beforeSHA != "" && afterSHA != "" && beforeSHA != afterSHA, nil
}

// rebaseCommitCount is the number of commits the rebase in progress
// replays, from git's own counter (merge backend: rebase-merge/end; apply
// backend: rebase-apply/last). 0 when unknown.
func rebaseCommitCount(repoPath string) int {
	for _, sub := range []string{"rebase-merge/end", "rebase-apply/last"} {
		p := runCmd(repoPath, "git", "rev-parse", "--git-path", sub)
		if p == "" {
			continue
		}
		if !filepath.IsAbs(p) {
			p = filepath.Join(repoPath, p)
		}
		if data, err := os.ReadFile(p); err == nil {
			if n, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
				return n
			}
		}
	}
	return 0
}

// rebaseInProgress reports whether repoPath has a rebase mid-flight.
func rebaseInProgress(repoPath string) bool {
	for _, sub := range []string{"rebase-merge", "rebase-apply"} {
		p := runCmd(repoPath, "git", "rev-parse", "--git-path", sub)
		if p == "" {
			continue
		}
		if !filepath.IsAbs(p) {
			p = filepath.Join(repoPath, p)
		}
		if dirExists(p) {
			return true
		}
	}
	return false
}

// conflictedFiles returns the repo-relative paths currently unmerged.
func conflictedFiles(repoPath string) []string {
	out := runCmd(repoPath, "git", "diff", "--name-only", "--diff-filter=U")
	if out == "" {
		return nil
	}
	var files []string
	for line := range strings.SplitSeq(out, "\n") {
		if l := strings.TrimSpace(line); l != "" {
			files = append(files, l)
		}
	}
	return files
}

// autoResolveDerivedConflicts finishes a conflicted rebase when every
// conflicted file is derived/regenerable (either side wins) or a team
// coordination file with a semantic merger (sides are merged — see
// gitmerge.go), returning true once the rebase completed. Any other
// conflict — or failure to converge — aborts the rebase so the working
// tree is restored; the error then names the file a human must merge.
func autoResolveDerivedConflicts(repoPath string) (bool, error) {
	if !rebaseInProgress(repoPath) {
		return false, nil
	}
	// Each replayed commit can stop on its own conflict (after a delete
	// wins, every later local edit of that file conflicts again), so the
	// cap grows with the number of commits the rebase replays.
	maxRounds := 20 + rebaseCommitCount(repoPath)
	for round := 0; round < maxRounds && rebaseInProgress(repoPath); round++ {
		conflicted := conflictedFiles(repoPath)
		for _, f := range conflicted {
			if !derivedRegenerable[f] && semanticMergers[f] == nil {
				_, _ = runCmdErr(repoPath, "git", "rebase", "--abort")
				return false, fmt.Errorf("conflict in %s needs manual resolution (rebase aborted, working tree restored)", f)
			}
		}
		for _, f := range conflicted {
			if semanticMergers[f] != nil {
				if !semanticResolve(repoPath, f) {
					_, _ = runCmdErr(repoPath, "git", "rebase", "--abort")
					return false, fmt.Errorf("semantic merge of %s failed (rebase aborted)", f)
				}
				logMsg("git", "pull conflict in %s: merged both sides", f)
				continue
			}
			if deleteWinsConflict(repoPath, f) {
				if _, err := runCmdErr(repoPath, "git", "rm", "-q", "--", f); err != nil {
					_, _ = runCmdErr(repoPath, "git", "rebase", "--abort")
					return false, fmt.Errorf("removing %s during auto-resolve failed: %w (rebase aborted)", f, err)
				}
				continue
			}
			// Either side works — the file regenerates right after the
			// pull (reports: on the next lint scan). --theirs picks the local-commit version during a
			// rebase; a delete/modify conflict has no blob to check out,
			// so fall back to removing (regeneration recreates it).
			if _, err := runCmdErr(repoPath, "git", "checkout", "--theirs", "--", f); err != nil {
				_, _ = runCmdErr(repoPath, "git", "rm", "-q", "--", f)
				logMsg("git", "pull conflict in %s: removed (%s)", f, derivedResolutionNote(f))
				continue
			}
			if _, err := runCmdErr(repoPath, "git", "add", "--", f); err != nil {
				_, _ = runCmdErr(repoPath, "git", "rebase", "--abort")
				return false, fmt.Errorf("staging %s during auto-resolve failed: %w (rebase aborted)", f, err)
			}
			logMsg("git", "pull conflict in %s: kept local side (%s)", f, derivedResolutionNote(f))
		}
		// A resolution identical to the upstream side empties the
		// replayed commit; `rebase --continue` refuses an empty commit,
		// so skip it instead (the remote already has the content).
		if !gitHasStagedChanges(repoPath) && len(conflictedFiles(repoPath)) == 0 {
			if _, err := runCmdErr(repoPath, "git", "rebase", "--skip"); err != nil {
				if rebaseInProgress(repoPath) {
					continue
				}
				return false, fmt.Errorf("rebase --skip failed: %w", err)
			}
			continue
		}
		if _, err := runCmdErr(repoPath, "git", "-c", "core.editor=true", "rebase", "--continue"); err != nil {
			if rebaseInProgress(repoPath) {
				continue // stopped on the next commit's conflicts — next round
			}
			return false, fmt.Errorf("rebase --continue failed: %w", err)
		}
	}
	if rebaseInProgress(repoPath) {
		_, _ = runCmdErr(repoPath, "git", "rebase", "--abort")
		return false, errors.New("rebase did not converge while auto-resolving derived files (aborted)")
	}
	return true, nil
}

// deleteWinsConflict reports a delete/modify conflict (one side has no
// blob) on a path the KB ignores. The delete must win: keeping the
// modified side re-tracks a file a teammate untracked, and a tracked
// file ignores .gitignore from then on. Callers only ask for derived
// files, where either side is acceptable. --no-index because the
// unmerged path is still in the index.
func deleteWinsConflict(repoPath, rel string) bool {
	_, oursErr := runCmdErr(repoPath, "git", "cat-file", "-e", ":2:"+rel)
	_, theirsErr := runCmdErr(repoPath, "git", "cat-file", "-e", ":3:"+rel)
	if (oursErr == nil) == (theirsErr == nil) {
		return false
	}
	_, err := runCmdErr(repoPath, "git", "check-ignore", "-q", "--no-index", "--", rel)
	return err == nil
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i > 0 {
		return strings.TrimSpace(s[:i])
	}
	return strings.TrimSpace(s)
}

// commitDebounced returns true when the configured commit debounce window
// has not yet elapsed since the last commit on HEAD. Callers should skip
// committing (and pushing) in that case; the staged/unstaged changes stay
// in the working tree for the next run to pick up and roll into a single
// larger commit. Zero or negative CommitDebounceMinutes disables the
// check entirely (existing behavior).
func commitDebounced(repoPath string, cfg *ScribeConfig) (bool, time.Duration, time.Duration) {
	minutes := 0
	if cfg != nil {
		minutes = cfg.Sync.CommitDebounceMinutes
	}
	if minutes <= 0 {
		return false, 0, 0
	}
	window := time.Duration(minutes) * time.Minute
	age := gitLastCommitAge(repoPath)
	return age < window, age, window
}

// gitLastCommitAge returns the time elapsed since the last commit on HEAD.
// Returns a very large duration if there is no HEAD yet or git can't be
// queried — so callers comparing with a debounce window treat "unknown"
// as "old enough to commit now".
func gitLastCommitAge(repoPath string) time.Duration {
	out := runCmd(repoPath, "git", "log", "-1", "--format=%ct")
	if out == "" {
		return 365 * 24 * time.Hour
	}
	secs, err := strconv.ParseInt(strings.TrimSpace(out), 10, 64)
	if err != nil {
		return 365 * 24 * time.Hour
	}
	return time.Since(time.Unix(secs, 0))
}

// gitHasStagedChanges returns true if there are staged changes ready to commit.
// Uses `git diff --cached --quiet`: exit 0 = no changes, exit 1 = changes.
func gitHasStagedChanges(repoPath string) bool {
	cmd := exec.Command("git", "diff", "--cached", "--quiet") //nolint:noctx // quick status probe
	cmd.Dir = repoPath
	err := cmd.Run()
	// Exit 1 means there ARE staged changes; any other error means git itself failed.
	exitErr := &exec.ExitError{}
	return errors.As(err, &exitErr)
}

// gitAddWiki stages wiki content directories plus raw/ (see
// stagedContentDirs). Before staging, new articles get a `contributor:`
// frontmatter stamp — this funnel is shared by every commit path, so
// attribution lands regardless of which writer (envelope executor or
// tool-mode model) created the file.
//
// Returns false when the secret gate detected a credential it could
// not hold back — the staged set is then unsafe and callers must skip
// the commit (staged changes roll to the next run).
func gitAddWiki(root string) bool {
	stampContributor(root)
	// A pathspec that matches nothing makes the whole `git add` fatal
	// (nothing gets staged), so only paths that exist on disk join the
	// command — a KB missing a content dir or the extraction ledger
	// (absent until the first post-upgrade extraction) must not block
	// staging everything else.
	dirs := stagedContentDirs()
	args := make([]string, 0, 1+len(dirs)+3)
	args = append(args, "add")
	for _, d := range dirs {
		if dirExists(filepath.Join(root, d)) {
			args = append(args, d)
		}
	}
	for _, f := range autoStagedSpecialFiles() {
		if fileExists(filepath.Join(root, f)) {
			args = append(args, f)
		}
	}
	if len(args) == 1 {
		return true
	}
	cmd := exec.Command("git", args...) //nolint:noctx // git add subprocess
	cmd.Dir = root
	_ = cmd.Run()
	// Commit gate: anything staged above that contains a real-shaped
	// secret (team mode) or a configured held word is unstaged again,
	// loudly; masked words are redacted in place.
	return commitGate(root, loadConfig(root))
}

// gitCommit creates a commit with the given message. Captures stderr so callers
// see the real reason (pre-commit hook failure, signing issue, nothing staged).
func gitCommit(root, message string) error {
	cmd := exec.Command("git", "commit", "-m", message, "-m", versionTrailer(), "--no-gpg-sign") //nolint:noctx // git commit subprocess
	cmd.Dir = root
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			return fmt.Errorf("git commit: %w", err)
		}
		// Collapse multi-line stderr to first non-empty line to keep sync log tidy.
		first := msg
		if idx := strings.Index(msg, "\n"); idx > 0 {
			first = strings.TrimSpace(msg[:idx])
		}
		return fmt.Errorf("git commit: %s", first)
	}
	return nil
}

// gitDiffShortstat returns (files_changed, lines_added, lines_deleted) for a
// commit range — e.g. gitDiffShortstat(root, "HEAD~1", "HEAD"). Returns zeros
// on any git error (never fails the caller — this is used for instrumentation).
func gitDiffShortstat(repoPath, from, to string) (files, added, deleted int) {
	cmd := exec.Command("git", "diff", "--shortstat", from, to) //nolint:noctx // git diff subprocess
	cmd.Dir = repoPath
	out, err := cmd.Output()
	if err != nil {
		return 0, 0, 0
	}
	// Example: " 3 files changed, 45 insertions(+), 2 deletions(-)"
	line := strings.TrimSpace(string(out))
	if line == "" {
		return 0, 0, 0
	}
	for part := range strings.SplitSeq(line, ",") {
		part = strings.TrimSpace(part)
		var n int
		if _, err := fmt.Sscanf(part, "%d ", &n); err != nil {
			continue
		}
		switch {
		case strings.Contains(part, "file"):
			files = n
		case strings.Contains(part, "insertion"):
			added = n
		case strings.Contains(part, "deletion"):
			deleted = n
		}
	}
	return files, added, deleted
}

// gitPush pushes to origin. On a non-fast-forward failure (remote advanced
// while we were committing locally) we try a `pull --rebase` and push again
// once — that handles the common case where an earlier scribe run pushed
// while another was still extracting. A force-push is never attempted: KB
// history is append-only and losing remote commits would be worse than a
// failed push we can reconcile manually.
func gitPush(root string) error {
	out, err := runGitPush(root)
	if err == nil {
		return nil
	}
	// One push, output captured: the old code streamed the first push to
	// the terminal and then ran a SECOND push just to read its message,
	// so every failure hit the remote twice and the reason was only on
	// screen, never in the log doctor reads.
	logMsg("git", "push failed: %s", strings.TrimSpace(tailLines(out, 5)))
	if !isNonFastForward(out) {
		return err
	}
	logMsg("git", "push rejected (non-fast-forward); attempting `git pull --rebase`")
	// Route through pullRebase, not a raw `git pull --rebase`: it
	// auto-resolves derived/coordination-file conflicts and ABORTS any
	// other conflicted rebase. The raw command used to return non-zero
	// and leave the repo mid-rebase with markers on disk for hours —
	// the exact state the conflict machinery exists to prevent.
	if ok, _, rerr := pullRebase(root); !ok || rerr != nil {
		logMsg("git", "pull --rebase failed: %v — resolve manually then push", rerr)
		return err
	}
	out, err = runGitPush(root)
	if err != nil {
		logMsg("git", "push after rebase failed: %s", strings.TrimSpace(tailLines(out, 5)))
	}
	return err
}

// runGitPush runs `git push` and returns its combined output with the
// error, so callers log what git said instead of only that it failed.
func runGitPush(root string) (string, error) {
	cmd := exec.Command("git", "push") //nolint:noctx // git push subprocess
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// isNonFastForward recognizes the two strings git emits for a rejected push
// that needs a rebase/merge first. Keeping the detection string-level means
// we don't need to parse exit codes (exec.ExitError doesn't distinguish
// non-fast-forward from, say, auth failure).
func isNonFastForward(stderr string) bool {
	return strings.Contains(stderr, "non-fast-forward") ||
		strings.Contains(stderr, "rejected") && strings.Contains(stderr, "fetch first") ||
		strings.Contains(stderr, "Updates were rejected because the tip of your current branch is behind")
}

// findFiles finds files matching patterns in a directory, excluding build artifacts.
func findFiles(root string, patterns []string) []string {
	excludeDirs := map[string]bool{
		"_build": true, "deps": true, "node_modules": true,
		".git": true, ".elixir_ls": true, "temp": true,
	}

	var files []string
	_ = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil //nolint:nilerr // skip unreadable, continue walk
		}
		if info.IsDir() {
			if excludeDirs[info.Name()] || nestedCheckout(root, path) || isClaudeToolingDir(root, path) {
				return filepath.SkipDir
			}
			return nil
		}
		for _, pattern := range patterns {
			if matched, _ := filepath.Match(pattern, info.Name()); matched {
				files = append(files, path)
				break
			}
		}
		return nil
	})
	return files
}

// hasGit returns true if path contains a .git directory.
func hasGit(path string) bool {
	return dirExists(filepath.Join(path, ".git"))
}

// insideGitWorkTree reports whether git treats path as part of a work
// tree. Deliberately broader than hasGit, which stats for a .git
// *directory*: a linked worktree's .git is a regular file and a
// subdirectory of a checkout has no .git at all, yet git lists both
// correctly. Worktree paths do reach extraction — discovery folds them
// into the main checkout now, but scripts/projects.json still carries
// entries enrolled before it did — and a false negative there is not
// harmless: it silently reinstates the issue #86 filesystem walk that
// counts gitignored dependency trees.
func insideGitWorkTree(path string) bool {
	return runCmd(path, "git", "rev-parse", "--is-inside-work-tree") == "true"
}
