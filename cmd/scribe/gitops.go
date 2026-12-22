package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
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

// projectChangedFiles lists a project's files changed since its last
// extraction. Unlike a bare gitChangedFiles it does not read "nothing
// changed" out of a failed diff: after a rebase or a force-push last_sha
// may be gone, git then errors, and an empty list would let sync skip real
// commits. Those repos, and projects without git, go by the date of the
// last extraction instead. Files that no longer exist are left out.
func projectChangedFiles(entry *ProjectEntry, patterns []string) []string {
	since, dateErr := time.Parse(time.RFC3339, entry.LastExtracted)
	var files []string
	switch {
	case entry.LastSHA == "":
		files = gitChangedFiles(entry.Path, "", patterns)
	case hasGit(entry.Path) && gitCommitExists(entry.Path, entry.LastSHA):
		files = gitChangedFiles(entry.Path, entry.LastSHA, patterns)
	case dateErr != nil:
		files = gitChangedFiles(entry.Path, "", patterns)
	case hasGit(entry.Path):
		logMsg("git", "last extracted commit %.8s is not in %s any more: using commits since %s", sanitizeLogLine(entry.LastSHA), sanitizeLogLine(entry.Path), entry.LastExtracted)
		files = gitFilesSince(entry.Path, since, patterns)
	default:
		for _, f := range gitChangedFiles(entry.Path, "", patterns) {
			if info, err := os.Stat(f); err == nil && info.ModTime().After(since) {
				files = append(files, f)
			}
		}
	}
	var kept []string
	for _, f := range files {
		if fileExists(f) {
			kept = append(kept, f)
		}
	}
	return kept
}

// gitFilesSince lists the files touched by commits made after since.
func gitFilesSince(repoPath string, since time.Time, patterns []string) []string {
	args := make([]string, 0, 7+len(patterns))
	args = append(args, "-C", repoPath, "log", "--since="+since.Format(time.RFC3339), "--name-only", "--format=", "--")
	args = append(args, patterns...)
	seen := map[string]bool{}
	var files []string
	for line := range strings.SplitSeq(runCmd("", "git", args...), "\n") {
		if line = strings.TrimSpace(line); line != "" && !seen[line] {
			seen[line] = true
			files = append(files, filepath.Join(repoPath, line))
		}
	}
	return excludeClaudeTooling(repoPath, files)
}

// gitCommitExists reports whether sha names a commit the repo still has.
func gitCommitExists(repoPath, sha string) bool {
	if !gitSHARE.MatchString(sha) {
		return false
	}
	_, err := runCmdRaw(repoPath, "git", "cat-file", "-e", sha+"^{commit}")
	return err == nil
}

// gitFileDiff returns what changed in one file since sha, or "" when git
// cannot say. The repo's own diff drivers and text converters stay off:
// they are commands taken from the scanned project's config.
func gitFileDiff(repoPath, sha, path string) string {
	if !gitSHARE.MatchString(sha) {
		return ""
	}
	return runCmd(repoPath, "git", "diff", "--no-color", "--no-ext-diff", "--no-textconv", "-U2", sha, "HEAD", "--", path)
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
		logMsg("git", "git ls-files failed in %s (%s) — falling back to a filesystem walk, which ignores .gitignore", sanitizeLogLine(repoPath), gitErrReason(err))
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
// if the KB isn't a git repo, has no remote, is on a detached HEAD, or the
// pull fails (offline, auth, conflict), we log and let the caller
// continue. "pulled_anything"
// is a cheap HEAD-changed check so callers can decide whether a reindex
// is warranted.
func pullRebase(repoPath string) (ok bool, pulled bool, err error) {
	if !isGitRepoRoot(repoPath) {
		return false, false, nil
	}
	if gitRemoteURL(repoPath) == "" {
		return false, false, nil
	}
	// Registered first so it runs last: a signal that stopped the pull is
	// raised again only after the sentinel and the flock are dealt with.
	var net *gitNet
	defer func() {
		if net != nil {
			net.finish()
		}
	}()
	// One pull at a time per repo: sync, the dream lease and gitPush can
	// all get here from different processes, and two pulls would race on
	// one rebase and one sentinel. The flock dies with its process.
	release, lErr := lockScribePull(repoPath)
	if lErr != nil {
		return false, false, lErr
	}
	defer release()
	sentinel := scribePullSentinel(repoPath)
	// A rebase the user started by hand is theirs to --continue or
	// --abort: never resolve, finish or abort it from here. One that a
	// scribe pull left behind when it was killed (Ctrl-C, power loss) is
	// scribe's own: abort it, or every later pull would refuse forever.
	switch {
	case !rebaseInProgress(repoPath):
		// A sentinel with no rebase is left from a pull killed before its
		// rebase began (during the fetch, say). It must not later vouch
		// for a rebase the user starts.
		if sentinel != "" {
			_ = os.Remove(sentinel)
		}
	case !scribePullInterrupted(repoPath):
		if !headReflogAvailable(repoPath) {
			return false, false, errors.New("a rebase is already in progress and " + rebaseOwnerUnknown + "; finish it with git rebase --continue or --abort; not pulling")
		}
		return false, false, errors.New("a rebase is already in progress (finish it with git rebase --continue or --abort); not pulling")
	default:
		logMsg("git", "an interrupted scribe pull left a rebase in progress; aborting it")
		if out, aErr := runCmdErr(repoPath, "git", "rebase", "--abort"); aErr != nil {
			return false, false, fmt.Errorf("aborting the rebase an interrupted scribe pull left failed: %s", redactGitOutput(out))
		}
	}
	// A detached HEAD (a submodule after git submodule update, say) has
	// no branch to pull into: git pull would fail on every run, marking
	// each sync degraded after a pointless fetch. Not pulling is the
	// answer; sync's checkDetachedHead and doctor's unmerged-paths row
	// already say why. Checked after the rebase cases, since a rebase
	// detaches HEAD too. The merge driver is still set (a local config
	// write), or doctor's merge-driver row would warn forever on a KB
	// that stays detached, with a fix (run scribe sync) that never fixes it.
	if detached, dErr := headDetached(repoPath); dErr == nil && detached {
		if mErr := ensureMergeDriver(repoPath); mErr != nil {
			logMsg("git", "merge driver not configured (git falls back to its built-in merge): %v", mErr)
		}
		return false, false, nil
	}
	// The sentinel stays when scribe dies mid-pull: interactively, a
	// Ctrl-C reaches git and scribe alike (same process group), and git
	// can stop mid-rebase, which is exactly when the sentinel must stay.
	// A scheduled run catches the signal instead, kills git's process
	// group and cleans up like a timeout (gitnet.go); a pull killed
	// mid-rebase whose rebase cannot be aborted keeps the sentinel too.
	// The sentinel records the timeout, so a later run with another
	// SCRIBE_GIT_TIMEOUT judges the rebase start window the same way.
	net = startGitNet()
	keepSentinel := false
	if sentinel != "" {
		_ = os.WriteFile(sentinel, fmt.Appendf(nil, "%d %d %d\n", os.Getpid(), time.Now().Unix(), int64(net.timeout/time.Second)), 0o644)
		defer func() {
			if !keepSentinel {
				_ = os.Remove(sentinel)
			}
		}()
	}
	if dErr := ensureMergeDriver(repoPath); dErr != nil {
		logMsg("git", "merge driver not configured (git falls back to its built-in merge): %v", dErr)
	}
	// The stash top before the pull: an autostash whose re-apply
	// conflicts stays in the stash, and is dropped once resolved.
	stashBefore := runCmd(repoPath, "git", "rev-parse", "-q", "--verify", "refs/stash")
	// One resolver round per replayed commit: count local commits before
	// the pull rewrites HEAD.
	maxRounds := max(minRebaseRounds, localAheadCount(repoPath)+1)
	beforeSHA := gitSHA(repoPath)
	// commit.gpgsign=false: the rebase re-commits every replayed commit,
	// and a scheduled job cannot reach a signing agent (2026-11-07).
	cmd := scribePullCommand(net, repoPath)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	pullStart := time.Now()
	runErr := gitCmdErr(cmd, cmd.Run())
	killedAt := time.Now()
	net.stop()
	if net.killed() {
		invalidateRepoTrackedCache()
		err := abortKilledPull(repoPath, net, pullStart, killedAt)
		keepSentinel = err != nil && rebaseInProgress(repoPath)
		return false, false, err
	}
	gitMessage := relayMergeDriverLines(stderr.String())
	// Conflicts the merge driver did not settle — derived files, team
	// coordination files, delete/modify, autostash leftovers — are
	// resolved here without a human. Any other conflict aborts the
	// rebase, so a cron-driven sync never leaves the repo mid-rebase with
	// conflict markers on disk. This also runs after a successful pull:
	// --autostash re-applies local edits after the rebase and can
	// conflict with no rebase in progress.
	// A failed pull with no rebase running did not create these
	// conflicts (a manual merge or cherry-pick may be in progress), so
	// the resolver leaves them alone.
	var res pullResolution
	var rErr error
	if runErr == nil || rebaseInProgress(repoPath) {
		res, rErr = autoResolve(repoPath, maxRounds)
	}
	invalidateRepoTrackedCache()
	resolved := res.resolved
	// The pull itself went through; only re-applying the autostash needs
	// a person. Report success so push and reindex still run: the local
	// edits stay in the stash and the conflict stays on disk (doctor
	// shows it, and nothing stages or commits an unmerged path).
	if errors.Is(rErr, errAutostashNeedsHuman) && !rebaseInProgress(repoPath) {
		logMsg("git", "warning: %s", sanitizeLogLine(rErr.Error()))
		afterSHA := gitSHA(repoPath)
		return true, beforeSHA != "" && afterSHA != "" && beforeSHA != afterSHA, nil
	}
	if runErr != nil && !resolved {
		msg := redactGitOutput(meaningfulGitLine(gitMessage))
		if msg == "" {
			msg = runErr.Error()
		}
		if rErr != nil {
			return false, false, fmt.Errorf("%s; %w", msg, rErr)
		}
		return false, false, fmt.Errorf("%s", msg)
	}
	if rErr != nil {
		return false, false, rErr
	}
	if resolved {
		logMsg("git", "pull conflicts auto-resolved (per-file lines above)")
	}
	if res.stashResolved {
		dropResolvedAutostash(repoPath, stashBefore)
	}
	afterSHA := gitSHA(repoPath)
	return true, beforeSHA != "" && afterSHA != "" && beforeSHA != afterSHA, nil
}

// dropResolvedAutostash drops the autostash entry git kept because
// re-applying it conflicted, once scribe has resolved those conflicts:
// the edits are in the working tree, and each sync would otherwise leave
// one more entry behind. Only a new top entry named "autostash" goes.
func dropResolvedAutostash(repoPath, stashBefore string) {
	top := runCmd(repoPath, "git", "rev-parse", "-q", "--verify", "refs/stash")
	if top == "" || top == stashBefore {
		return
	}
	if runCmd(repoPath, "git", "log", "-g", "-1", "--format=%gs", "refs/stash") != "autostash" {
		return
	}
	if out, err := runCmdErr(repoPath, "git", "stash", "drop", "-q", "stash@{0}"); err != nil {
		logMsg("git", "could not drop the resolved autostash entry: %s", redactGitOutput(out))
	}
}

// scribePullSentinel is the path of the file pullRebase holds while it
// runs ("" outside a repo): "<pid> <unix start>". A rebase in progress
// with a sentinel whose process is gone was started by a scribe pull that
// was killed, not by a person.
func scribePullSentinel(repoPath string) string {
	p := runCmd(repoPath, "git", "rev-parse", "--git-path", "scribe-pull")
	if p == "" {
		return ""
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(repoPath, p)
	}
	return p
}

// scribeRebaseWindow is how long after a pull's start its rebase can
// begin (the fetch comes first).
const scribeRebaseWindow = 5 * time.Minute

// scribePullInterrupted reports whether the rebase in progress was
// started by a scribe pull that is no longer running. The caller holds
// the pull lock (or, in doctor, reads only), so no scribe pull is live.
// All of these must hold, or the rebase is the user's:
//   - the sentinel exists and its pid is gone;
//   - the rebase began (its "onto" file was written) at or after that
//     start and within scribeRebaseWindow of it;
//   - the latest "(start)" entry in the HEAD reflog is "pull --rebase".
func scribePullInterrupted(repoPath string) bool {
	p := scribePullSentinel(repoPath)
	if p == "" {
		return false
	}
	data, err := readRegularFile(p)
	if err != nil {
		return false
	}
	// "<pid> <start> <timeout seconds>"; sentinels from before the
	// timeout field have two fields and use this run's timeout.
	var pid, startUnix, timeoutSecs int64
	if n, _ := fmt.Sscanf(string(data), "%d %d %d", &pid, &startUnix, &timeoutSecs); n < 2 {
		return false
	}
	timeout := time.Duration(timeoutSecs) * time.Second
	if timeout <= 0 {
		timeout = gitNetworkTimeout()
	}
	if processAlive(int(pid)) {
		return false
	}
	started := time.Unix(startUnix, 0)
	began, ok := rebaseStartTime(repoPath)
	// The fetch before the rebase can take up to the pull's timeout.
	window := max(scribeRebaseWindow, timeout)
	if !ok || began.Before(started.Add(-time.Second)) || began.After(started.Add(window)) {
		return false
	}
	start, _ := lastRebaseStartReflog(repoPath)
	return strings.HasPrefix(start, scribePullReflogAction+" (start)")
}

// rebaseOwnerUnknown: a rebase is in progress and the HEAD reflog,
// which names who started it, is not there (core.logAllRefUpdates off).
const rebaseOwnerUnknown = "scribe cannot tell whether a killed scribe pull started it: the HEAD reflog is unavailable (core.logAllRefUpdates=false?)"

// scribePullReflogAction names scribe's pull in the reflog: git writes
// "scribe-pull (start): checkout <sha>" when its rebase begins.
// Without it git records the whole argv ("pull --rebase --autostash").
const scribePullReflogAction = "scribe-pull"

// scribePullCommand is the git pull pullRebase runs, bounded by net
// (gitnet.go). Tests run the same command with a nil net to stage an
// interrupted scribe pull.
func scribePullCommand(net *gitNet, repoPath string) *exec.Cmd {
	// The last value of a key wins, so an inherited GIT_REFLOG_ACTION
	// cannot rename the entry.
	return net.command(repoPath, []string{"GIT_REFLOG_ACTION=" + scribePullReflogAction},
		"-c", "commit.gpgsign=false", "pull", "--rebase", "--autostash")
}

// abortTimedOutRebase undoes the rebase a timed-out pull left. A seam
// for tests of the fallback when the abort fails.
var abortTimedOutRebase = func(repoPath string) error {
	if out, err := runCmdErr(repoPath, "git", "rebase", "--abort"); err != nil {
		return errors.New(redactGitOutput(firstLine(out)))
	}
	return nil
}

// removeKilledIndexLock removes the index.lock a killed pull left, and
// reports whether it did. Only a lock from the pull's own lifetime goes:
// created at or after the pull started and no later than the kill
// returned. The kill took git's whole process group and was waited for,
// so such a lock belongs to a dead git; left in place, it fails every
// later git command until a person deletes it. A lock from before the
// pull, or one a live git took after the kill, is left alone.
func removeKilledIndexLock(repoPath string, pullStart, killedAt time.Time) bool {
	p := runCmd(repoPath, "git", "rev-parse", "--git-path", "index.lock")
	if p == "" {
		return false
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(repoPath, p)
	}
	fi, err := os.Lstat(p)
	if err != nil || !fi.Mode().IsRegular() {
		return false
	}
	// Whole-second slack: some filesystems store coarse mtimes.
	if mt := fi.ModTime(); mt.Before(pullStart.Add(-time.Second)) || mt.After(killedAt) {
		return false
	}
	if err := os.Remove(p); err != nil {
		return false
	}
	logMsg("git", "removed the index.lock the killed pull left")
	return true
}

// abortKilledPull cleans up after a pull stopped by its timeout or, in a
// scheduled run, a signal. Killed during the fetch, there is nothing to
// undo. Killed mid-rebase, the rebase is aborted now (scribe started it,
// and nothing else may touch the repo while it stays half-done). A git
// killed while holding the index lock leaves index.lock, which fails the
// abort: in a scheduled run (whole process group killed) that lock is
// removed and the abort retried once. Interactively only git itself was
// killed and a child may still hold the lock, so it stays. If the abort
// still fails, the caller keeps the sentinel: once this process is gone,
// the next pull recognizes the rebase as an interrupted scribe pull and
// aborts it.
func abortKilledPull(repoPath string, net *gitNet, pullStart, killedAt time.Time) error {
	killed := net.killedErr("git pull")
	if !rebaseInProgress(repoPath) {
		return killed
	}
	err := abortTimedOutRebase(repoPath)
	if err != nil && net.scheduled && strings.Contains(err.Error(), "index.lock") &&
		removeKilledIndexLock(repoPath, pullStart, killedAt) {
		err = abortTimedOutRebase(repoPath)
	}
	if err != nil {
		return fmt.Errorf("%w; aborting the rebase it left failed (%w): the next sync aborts it", killed, err)
	}
	if rebaseInProgress(repoPath) {
		return fmt.Errorf("%w; the rebase it left is still in progress after an abort: the next sync aborts it", killed)
	}
	return fmt.Errorf("%w; its rebase was aborted, the working tree is restored", killed)
}

// processAlive reports whether pid names a running process (EPERM: it
// runs under another user).
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// rebaseStartTime is when the rebase in progress began: the mtime of its
// "onto" file, written once when the rebase starts.
func rebaseStartTime(repoPath string) (time.Time, bool) {
	for _, sub := range []string{"rebase-merge/onto", "rebase-apply/onto"} {
		p := runCmd(repoPath, "git", "rev-parse", "--git-path", sub)
		if p == "" {
			continue
		}
		if !filepath.IsAbs(p) {
			p = filepath.Join(repoPath, p)
		}
		if fi, err := os.Lstat(p); err == nil {
			return fi.ModTime(), true
		}
	}
	return time.Time{}, false
}

// lastRebaseStartReflog returns the newest HEAD reflog subject that
// marks a rebase start ("scribe-pull (start): …", "rebase (start): …").
// available is false when HEAD has no reflog at all.
func lastRebaseStartReflog(repoPath string) (start string, available bool) {
	out := runCmd(repoPath, "git", "log", "-g", "--format=%gs", "-n", "200", "HEAD")
	for line := range strings.SplitSeq(out, "\n") {
		if strings.Contains(line, "(start)") {
			return line, true
		}
	}
	return "", out != ""
}

// headReflogAvailable reports whether HEAD has a reflog to read.
func headReflogAvailable(repoPath string) bool {
	_, ok := lastRebaseStartReflog(repoPath)
	return ok
}

// pullLockWait is how long pullRebase waits for another scribe pull in
// the same repo. A var so tests can shorten it.
var pullLockWait = 30 * time.Second

// lockScribePull takes the repo's pull lock (<git-dir>/scribe-pull.lock),
// waiting up to pullLockWait for a pull another process is running.
func lockScribePull(repoPath string) (func(), error) {
	p := runCmd(repoPath, "git", "rev-parse", "--git-path", "scribe-pull.lock")
	if p == "" {
		return func() {}, nil
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(repoPath, p)
	}
	deadline := time.Now().Add(pullLockWait)
	for {
		f, ok, err := acquireLock(p)
		if err != nil {
			// The lock cannot work here (no flock on this filesystem, a
			// directory in the way): pull without it rather than never.
			logMsg("git", "pull lock unavailable (%s); pulling without it", sanitizeLogLine(err.Error()))
			return func() {}, nil
		}
		if ok {
			return func() { releaseLock(f) }, nil
		}
		if time.Now().After(deadline) {
			return nil, errors.New("another scribe pull is running in this repo; not pulling")
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// commitBlocked says why committing in root would be wrong right now, or
// nil. Mid-rebase HEAD is detached: a commit there lands on no branch,
// the push fails "not on a branch", and the --abort that ends the rebase
// throws the commit away. A merge in progress would turn scribe's commit
// into the person's merge commit, and unmerged paths need a person.
func commitBlocked(root string) error {
	if rebaseInProgress(root) {
		return errors.New("a rebase is in progress (HEAD is detached): not committing; finish it with git rebase --continue or --abort (see scribe doctor)")
	}
	// A git that cannot read HEAD is not a detached HEAD: report git's
	// own error instead of a wrong reason.
	detached, err := headDetached(root)
	if err != nil {
		return fmt.Errorf("git failed: %s", gitErrReason(err))
	}
	if detached {
		return errors.New(detachedHeadReason + ": not committing")
	}
	if runCmd(root, "git", "rev-parse", "-q", "--verify", "MERGE_HEAD") != "" {
		return errors.New("a merge is in progress: not committing; finish it with git commit or git merge --abort")
	}
	if files := conflictedFiles(root); len(files) > 0 {
		return fmt.Errorf("unmerged paths need a person (%s): not committing", sanitizeLogLine(strings.Join(files, ", ")))
	}
	return nil
}

// detachedHeadReason names a detached HEAD in log lines and errors.
const detachedHeadReason = "HEAD is not on a branch (detached, e.g. a submodule checkout; git switch to one)"

// headDetached reports whether HEAD is detached. git symbolic-ref -q
// exits 1 with no output for a detached HEAD; any other failure (dubious
// ownership under cron, a broken repository) is an error, not a detached
// HEAD, so callers do not act on a wrong reason.
func headDetached(root string) (bool, error) {
	out, err := runCmdErr(root, "git", "symbolic-ref", "-q", "HEAD")
	if err == nil {
		return false, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 && strings.TrimSpace(out) == "" {
		return true, nil
	}
	if line := strings.TrimSpace(out); line != "" {
		return false, fmt.Errorf("git symbolic-ref HEAD: %s", line)
	}
	return false, fmt.Errorf("git symbolic-ref HEAD: %w", err)
}

// gitErrReason is a git error for a log line: git's own message when the
// error carries it, redacted and on one line.
func gitErrReason(err error) string {
	var exit *exec.ExitError
	if errors.As(err, &exit) && len(exit.Stderr) > 0 {
		if line := meaningfulGitLine(string(exit.Stderr)); line != "" {
			return redactGitOutput(line)
		}
	}
	return redactGitOutput(err.Error())
}

// gitWorkInProgress names an unfinished operation the user has to end
// before scribe writes tracked files: a rebase or merge in progress, or
// unmerged paths. Empty when there is none. Sync pauses on it. A git
// that fails to answer reads as no operation, so a broken git does not
// stop the phases that do not need it.
func gitWorkInProgress(root string) string {
	switch {
	case rebaseInProgress(root):
		return "a rebase is in progress (finish it with git rebase --continue or --abort)"
	case runCmd(root, "git", "rev-parse", "-q", "--verify", "MERGE_HEAD") != "":
		return "a merge is in progress (finish it with git commit or git merge --abort)"
	}
	if files := conflictedFiles(root); len(files) > 0 {
		return fmt.Sprintf("unmerged paths need a person (%s)", sanitizeLogLine(strings.Join(files, ", ")))
	}
	return ""
}

// gitStateBlock is gitWorkInProgress plus a detached HEAD: the states in
// which scribe commit stages nothing. A failing git is left to the
// commit itself, which reports git's own error.
func gitStateBlock(root string) string {
	if reason := gitWorkInProgress(root); reason != "" {
		return reason
	}
	if detached, err := headDetached(root); err == nil && detached {
		return detachedHeadReason
	}
	return ""
}

// stagingBlockedByConflicts reports (and logs) unmerged paths, before
// which nothing is staged: `git add` would mark them resolved, and a file
// whose markers sit in a code fence or a scribe:allow line, or a
// marker-less one a failed driver left, passes the marker scan. An
// exclude pathspec does not help, since git add resolves unmerged
// entries regardless. commitBlocked refuses the commit anyway.
func stagingBlockedByConflicts(root string) bool {
	files := conflictedFiles(root)
	if len(files) == 0 {
		return false
	}
	logMsg("git", "not staging: unmerged paths need a person first: %s", sanitizeLogLine(strings.Join(files, ", ")))
	return true
}

// unmergedPathsCheck is the doctor row for a repo state that stops every
// scribe commit outside a rebase (rebaseInProgressCheck covers that):
// unmerged paths (an autostash whose re-apply conflicted, say), a merge
// left half-done (MERGE_HEAD), or a detached HEAD. Read-only: git is run
// with --no-optional-locks, so it never refreshes the index.
func unmergedPathsCheck(root string) (check, bool) {
	if !isGitRepoRoot(root) {
		return check{}, false
	}
	row := check{Section: "state", Name: "unmerged-paths", Status: statusFail}
	var files []string
	for f := range strings.SplitSeq(runCmd(root, "git", "--no-optional-locks", "diff", "--name-only", "-z", "--diff-filter=U"), "\x00") {
		if f != "" {
			files = append(files, f)
		}
	}
	rebasing := rebaseInProgress(root)
	switch {
	case len(files) > 0:
		row.Detail = fmt.Sprintf("%d unmerged path(s): %s; scribe stages and commits nothing until they are resolved",
			len(files), sanitizeLogLine(strings.Join(files, ", ")))
		row.Fix = "edit each file to the content you want, then git add it (git stash list shows a stash a pull could not re-apply; " +
			"git stash drop it once its changes are back)"
	case runCmd(root, "git", "rev-parse", "-q", "--verify", "MERGE_HEAD") != "":
		row.Detail = "a merge is in progress (MERGE_HEAD exists): scribe commits nothing until it ends"
		row.Fix = "finish it with git commit, or git merge --abort to drop it"
	case !rebasing:
		detached, err := headDetached(root)
		switch {
		case err != nil:
			row.Status = statusWarn
			row.Detail = "git cannot read HEAD: " + gitErrReason(err) + "; scribe cannot commit until git works here"
			row.Fix = "run git status in the KB as the user cron runs as (dubious ownership: git config --global --add safe.directory <path>)"
		case detached:
			row.Detail = "HEAD is detached (not on a branch, e.g. a submodule checkout): sync still runs, but scribe commits nothing until it is back on one"
			row.Fix = "git switch <branch> (git switch - returns to the last one)"
		default:
			return check{}, false
		}
	default:
		return check{}, false
	}
	return row, true
}

// rebaseInProgressCheck is the doctor row for a stopped rebase; read-only
// and two rev-parse calls. ok is false when no rebase is in progress.
func rebaseInProgressCheck(root string) (check, bool) {
	if !isGitRepoRoot(root) || !rebaseInProgress(root) {
		return check{}, false
	}
	row := check{
		Section: "state", Name: "rebase-in-progress", Status: statusFail,
		Detail: "a rebase is in progress (HEAD is detached): scribe neither pulls nor commits until it ends",
		Fix: "resolve the conflicted files, git add them, then git rebase --continue; or git rebase --abort to return to the branch " +
			"as it was (--abort also discards any commits made since the rebase started)",
	}
	switch {
	case scribePullInterrupted(root) && pullBeforeSyncEnabled(loadConfig(root)):
		row.Status = statusWarn
		row.Detail = "a rebase is in progress, left by an interrupted scribe pull: the next sync aborts it and pulls again"
		row.Fix = "nothing to do: the next sync aborts it (or git rebase --abort now)"
	case scribePullInterrupted(root):
		row.Status = statusWarn
		row.Detail = "a rebase is in progress, left by an interrupted scribe pull; sync does not pull here (sync.always_pull_before_sync: false), so nothing aborts it"
		row.Fix = "git rebase --abort"
	case !headReflogAvailable(root):
		row.Detail = "a rebase is in progress (HEAD is detached) and " + rebaseOwnerUnknown + ", so it is treated as yours: scribe neither pulls nor commits until it ends"
	}
	return row, true
}

// minRebaseRounds is the resolver's round cap when few commits replay.
const minRebaseRounds = 20

// localAheadCount counts local commits the upstream does not have (0 when
// there is no upstream).
func localAheadCount(repoPath string) int {
	n, err := strconv.Atoi(runCmd(repoPath, "git", "rev-list", "--count", "@{u}..HEAD"))
	if err != nil {
		return 0
	}
	return n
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
// -z: without it git quotes non-ASCII paths ("caf\303\251.md"), and the
// quoted name matches no file.
func conflictedFiles(repoPath string) []string {
	out, _ := runCmdRaw(repoPath, "git", "diff", "--name-only", "-z", "--diff-filter=U")
	var files []string
	seen := map[string]bool{}
	for rel := range strings.SplitSeq(string(out), "\x00") {
		if rel != "" && !seen[rel] {
			seen[rel] = true
			files = append(files, rel)
		}
	}
	return files
}

// autoResolveDerivedConflicts finishes a conflicted rebase when every
// conflicted file is derived/regenerable (either side wins), has a
// merger in specialKBFiles (sides are merged — see gitmerge.go), or is a
// delete/modify conflict (the modified side is kept, except on a derived
// file the KB's .gitignore lists, where the delete wins). It returns true
// once the conflicts are gone. Any other conflict — or failure to
// converge within maxRounds — aborts the rebase so the working tree is
// restored; the error then names every file a human must merge.
//
// With no rebase in progress it resolves conflicts that --autostash left
// when it re-applied local edits after the pull.
func autoResolveDerivedConflicts(repoPath string, maxRounds int) (bool, error) {
	res, err := autoResolve(repoPath, maxRounds)
	return res.resolved, err
}

// pullResolution is what autoResolve did: resolved is true once the
// conflicts it handled are gone; stashResolved is true when they
// included the autostash re-apply (so its kept stash entry may go).
type pullResolution struct {
	resolved, stashResolved bool
}

// errAutostashNeedsHuman marks a pull that completed but whose autostash
// re-apply left conflicts only a person can merge.
var errAutostashNeedsHuman = errors.New("autostash")

func autoResolve(repoPath string, maxRounds int) (pullResolution, error) {
	if !rebaseInProgress(repoPath) {
		ok, err := resolveAutostashConflicts(repoPath)
		return pullResolution{resolved: ok, stashResolved: ok}, err
	}
	// Per-file lines wait for the outcome: an abort in a later round
	// undoes every earlier round's resolutions.
	var notes []string
	// abort undoes the rebase; the lines read "(rolled back)" only when
	// it did. Its result goes into the error.
	abort := func() string {
		out, err := runCmdErr(repoPath, "git", "rebase", "--abort")
		if err != nil || rebaseInProgress(repoPath) {
			logResolutionNotes(notes, false)
			return "rebase --abort failed: " + redactGitOutput(firstLine(out)) + "; finish it with git rebase --continue or --abort"
		}
		logResolutionNotes(notes, true)
		return ""
	}
	for round := 0; round < maxRounds && rebaseInProgress(repoPath); round++ {
		roundNotes, err := resolveConflictedFiles(repoPath, conflictedFiles(repoPath))
		notes = append(notes, roundNotes...)
		if err != nil {
			if failed := abort(); failed != "" {
				return pullResolution{}, fmt.Errorf("%w (%s)", err, failed)
			}
			return pullResolution{}, fmt.Errorf("%w (rebase aborted, working tree restored)", err)
		}
		// A resolution identical to the upstream side empties the
		// replayed commit; `rebase --continue` refuses an empty commit,
		// so skip it instead (the remote already has the content).
		if !gitHasStagedChanges(repoPath) && len(conflictedFiles(repoPath)) == 0 {
			out, err := runRebaseStep(repoPath, "--skip")
			relayMergeDriverLines(out)
			if err != nil {
				if rebaseInProgress(repoPath) {
					continue
				}
				logResolutionNotes(notes, false)
				return pullResolution{}, fmt.Errorf("rebase --skip failed: %w", err)
			}
			continue
		}
		out, err := runRebaseStep(repoPath, "--continue")
		relayMergeDriverLines(out)
		if err != nil {
			if rebaseInProgress(repoPath) {
				continue // stopped on the next commit's conflicts — next round
			}
			logResolutionNotes(notes, false)
			return pullResolution{}, fmt.Errorf("rebase --continue failed: %w", err)
		}
	}
	if rebaseInProgress(repoPath) {
		if failed := abort(); failed != "" {
			return pullResolution{}, fmt.Errorf("rebase did not converge in %d rounds while auto-resolving (%s)", maxRounds, failed)
		}
		return pullResolution{}, fmt.Errorf("rebase did not converge in %d rounds while auto-resolving (aborted)", maxRounds)
	}
	logResolutionNotes(notes, false)
	// The finished rebase re-applies the autostash, which can conflict too.
	stashOK, err := resolveAutostashConflicts(repoPath)
	return pullResolution{resolved: true, stashResolved: stashOK}, err
}

// runRebaseStep runs `git rebase --continue` or `--skip` with no editor
// and no signing. GIT_EDITOR in the environment beats -c core.editor, so
// it is overridden too.
func runRebaseStep(repoPath, step string) (string, error) {
	cmd := exec.Command("git", "-c", "core.editor=true", "-c", "commit.gpgsign=false", "rebase", step) //nolint:noctx // local git subprocess
	cmd.Dir = repoPath
	cmd.Env = append(os.Environ(), "GIT_EDITOR=true")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// resolveAutostashConflicts resolves the conflicts --autostash leaves
// when it re-applies local edits after the rebase (no rebase is running
// then). It returns true when there were conflicts and they are gone.
func resolveAutostashConflicts(repoPath string) (bool, error) {
	conflicted := conflictedFiles(repoPath)
	if len(conflicted) == 0 {
		return false, nil
	}
	// No rebase to abort here: what was resolved stays resolved.
	notes, err := resolveConflictedFiles(repoPath, conflicted)
	logResolutionNotes(notes, false)
	if err != nil {
		return false, fmt.Errorf("%w: %w (local edits are kept in the stash: git stash list)", errAutostashNeedsHuman, err)
	}
	return true, nil
}

// resolveConflictedFiles resolves every file or none: when any file needs
// a human, nothing is touched and the error names all of them. It
// returns one log line per file it resolved (see resolveConflictedFile),
// also those resolved before a later file failed.
func resolveConflictedFiles(repoPath string, files []string) ([]string, error) {
	rules := make([]conflictRule, 0, len(files))
	var manual []string
	for _, f := range files {
		rule, ok := conflictResolution(repoPath, f)
		if !ok {
			manual = append(manual, f)
		}
		rules = append(rules, rule)
	}
	if len(manual) > 0 {
		return nil, fmt.Errorf("conflict in %s needs manual resolution", sanitizeLogLine(strings.Join(manual, ", ")))
	}
	var notes []string
	for i, f := range files {
		note, err := resolveConflictedFile(repoPath, f, rules[i])
		if err != nil {
			return notes, err
		}
		if note != "" {
			notes = append(notes, note)
		}
	}
	return notes, nil
}

// logResolutionNotes logs the per-file lines of an auto-resolve.
// rolledBack marks lines whose resolution a rebase abort undid.
func logResolutionNotes(notes []string, rolledBack bool) {
	for _, n := range notes {
		if rolledBack {
			n += " (rolled back)"
		}
		logMsg("git", "%s", n)
	}
}

// conflictResolve names how resolveConflictedFile settles a file.
type conflictResolve int

const (
	resolveKeepModified conflictResolve = iota
	resolveMerge
	resolveEitherSide
	resolveDelete
)

// conflictRule is the chosen resolution plus which index stages exist:
// stage 2 (ours — upstream during a rebase) and stage 3 (theirs — the
// local commit).
type conflictRule struct {
	resolve      conflictResolve
	ours, theirs bool
}

// conflictResolution picks the rule for one conflicted file; ok is false
// when only a human can merge it.
func conflictResolution(repoPath, rel string) (conflictRule, bool) {
	rule := conflictRule{}
	out := runCmd(repoPath, "git", "--literal-pathspecs", "ls-files", "-u", "--", rel)
	for line := range strings.SplitSeq(out, "\n") {
		meta, _, _ := strings.Cut(line, "\t")
		fields := strings.Fields(meta)
		if len(fields) == 3 {
			rule.ours = rule.ours || fields[2] == "2"
			rule.theirs = rule.theirs || fields[2] == "3"
		}
	}
	switch {
	case rule.ours != rule.theirs && derivedRegenerable[rel] && ignoredByKB(repoPath, rel):
		// A teammate untracked a per-machine file (NEEDS-ATTENTION.md,
		// #173). Keeping the edit would re-track it, and a tracked file
		// ignores .gitignore from then on, so every later pull conflicts
		// again. The delete wins; the local copy stays on disk untracked.
		rule.resolve = resolveDelete
	case rule.ours != rule.theirs:
		// Keeping the edit over a deletion is a KB rule; anything else
		// (README, scripts, config) needs a person.
		if !keepModifiedClasses[specClassFor(rel)] {
			return rule, false
		}
		rule.resolve = resolveKeepModified
	case mergeFuncFor(rel) != nil:
		rule.resolve = resolveMerge
	case derivedRegenerable[rel]:
		rule.resolve = resolveEitherSide
	default:
		return rule, false
	}
	return rule, true
}

// keepModifiedClasses are the path classes where a delete/modify
// conflict keeps the modified side.
var keepModifiedClasses = map[specialFileClass]bool{
	classArticle:            true,
	classRawArticle:         true,
	classDerivedRegenerable: true,
	classAppendOnly:         true,
	classSemanticMerge:      true,
}

// ignoredByKB reports whether one of the KB's own .gitignore files
// ignores rel. --no-index because the unmerged path is still in the
// index. The answer must be the same on every machine of a team, so the
// per-user excludes do not count: core.excludesFile is switched off, and
// a match from .git/info/exclude (which no config can switch off) is
// rejected by its source in the -v output. Per-directory .gitignore
// files take precedence over info/exclude, so a .gitignore match is
// still reported when info/exclude also matches.
func ignoredByKB(repoPath, rel string) bool {
	out, err := runCmdRaw(repoPath, "git", "-c", "core.excludesFile=/dev/null",
		"check-ignore", "-v", "--no-index", "--", rel)
	if err != nil {
		return false // exit 1: not ignored
	}
	// -v: <source>:<linenum>:<pattern> TAB <pathname> (-z needs --stdin).
	m := checkIgnoreSourceRe.FindStringSubmatch(string(out))
	if m == nil {
		return false
	}
	source, pattern := m[1], m[2]
	return filepath.Base(source) == ".gitignore" && !filepath.IsAbs(source) &&
		!strings.HasPrefix(pattern, "!")
}

// checkIgnoreSourceRe splits one check-ignore -v line into its source
// file and pattern.
var checkIgnoreSourceRe = regexp.MustCompile(`^(.*?):\d+:(.*)\t`)

// specClassFor is the class of the spec governing rel ("" for none).
func specClassFor(rel string) specialFileClass {
	spec, _ := specialFileFor(rel)
	return spec.Class
}

// resolveConflictedFile settles and stages one file by its rule. It
// returns the line to log for the file instead of logging it: the
// rebase can still abort in a later round, which rolls this back, so
// the caller logs the lines once it knows the outcome.
func resolveConflictedFile(repoPath, rel string, rule conflictRule) (string, error) {
	var note string
	switch rule.resolve {
	case resolveKeepModified:
		// The driver is not called for delete/modify. Keep the edit: a
		// deletion loses nothing that the kept file does not still hold.
		side := "--theirs"
		if rule.ours {
			side = "--ours"
		}
		if out, err := runCmdErr(repoPath, "git", "--literal-pathspecs", "checkout", side, "--", rel); err != nil {
			return "", fmt.Errorf("keeping the modified side of %s failed: %s", sanitizeLogLine(rel), redactGitOutput(out))
		}
		note = fmt.Sprintf("delete/modify conflict on %s: kept the modified side", sanitizeLogLine(rel))
	case resolveMerge:
		if err := semanticResolve(repoPath, rel); err != nil {
			return "", fmt.Errorf("semantic merge of %s failed: %s", sanitizeLogLine(rel), sanitizeLogLine(truncateBytes(err.Error(), 300)))
		}
		return fmt.Sprintf("pull conflict in %s: merged both sides", sanitizeLogLine(rel)), nil
	case resolveDelete:
		// --cached: the file is ignored, so it stays on disk untracked
		// instead of vanishing until its producer rewrites it.
		if out, err := runCmdErr(repoPath, "git", "--literal-pathspecs", "rm", "--cached", "-q", "--", rel); err != nil {
			return "", fmt.Errorf("untracking %s during auto-resolve failed: %s", sanitizeLogLine(rel), redactGitOutput(out))
		}
		return fmt.Sprintf("delete/modify conflict on %s: kept the delete (ignored by .gitignore; the local copy stays untracked)", sanitizeLogLine(rel)), nil
	case resolveEitherSide:
		// Either side works — the file regenerates right after the pull.
		// --theirs picks the local-commit version during a rebase.
		if out, err := runCmdErr(repoPath, "git", "--literal-pathspecs", "checkout", "--theirs", "--", rel); err != nil {
			return "", fmt.Errorf("checking out %s failed: %s", sanitizeLogLine(rel), redactGitOutput(out))
		}
		note = fmt.Sprintf("pull conflict in %s: kept local side (%s)", sanitizeLogLine(rel), derivedResolutionNote(rel))
	}
	if out, err := runCmdErr(repoPath, "git", "--literal-pathspecs", "add", "--", rel); err != nil {
		return "", fmt.Errorf("staging %s during auto-resolve failed: %s", sanitizeLogLine(rel), redactGitOutput(out))
	}
	return note, nil
}

// redactGitOutput makes captured git output safe for a log line, an
// error or a run record: credentials are masked first (userinfo in a
// remote URL, with or without a password, query-string tokens, known
// token shapes; see redactSubprocessOutput), then control characters are
// flattened and the text capped, so it stays one line. Redacting before
// the cap keeps a cut from splitting a token past recognition.
func redactGitOutput(s string) string {
	return sanitizeLogLine(redactSubprocessOutput(s))
}

// gitNoiseRE matches git output lines that carry no reason: fetch and
// push headers and ref updates, progress, rebase steps and autostash
// notes. meaningfulGitLine skips them.
var gitNoiseRE = regexp.MustCompile(`^(From |To |\* branch|\* \[new |\[new |Rebasing \(|Successfully rebased|Created autostash|Applied autostash|Auto-merging |Updating [0-9a-f]+\.\.|Fast-forward|hint:|remote: (Enumerating|Counting|Compressing|Total)|(Enumerating|Counting|Compressing|Writing|Receiving|Resolving|Unpacking) (objects|deltas)|Delta compression|Total \d|[+ ]?[0-9a-f]{7,}\.\.\.?[0-9a-f]{7,} )`)

// meaningfulGitLine picks the line of git output that says why a command
// failed: a fatal: line first, then a push's "! [rejected]" line, then
// error: and CONFLICT lines, then the first line that is not noise
// (gitNoiseRE). "From /path/to/remote" used to be the whole message of
// a failed pull. Not redacted: callers pass the result to redactGitOutput.
func meaningfulGitLine(out string) string {
	var bang, errLine, conflict, other string
	for line := range strings.SplitSeq(strings.ReplaceAll(out, "\r", "\n"), "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "" || gitNoiseRE.MatchString(line):
			continue
		case strings.HasPrefix(line, "fatal:"):
			return line
		case strings.HasPrefix(line, "! [") && bang == "":
			bang = line
		case strings.HasPrefix(line, "error:") && errLine == "":
			errLine = line
		case strings.HasPrefix(line, "CONFLICT") && conflict == "":
			conflict = line
		case other == "":
			other = line
		}
	}
	for _, line := range []string{bang, errLine, conflict, other} {
		if line != "" {
			return line
		}
	}
	return ""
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
	if stagingBlockedByConflicts(root) {
		return true
	}
	cmd := exec.Command("git", args...) //nolint:noctx // git add subprocess
	cmd.Dir = root
	_ = cmd.Run()
	unstageConflictMarkers(root)
	// Commit gate: anything staged above that contains a real-shaped
	// secret (team mode) or a configured held word is unstaged again,
	// loudly; masked words are redacted in place.
	return commitGate(root, loadConfig(root))
}

// unstageConflictMarkers takes back out of the index every staged file
// that holds git conflict markers, so a half-finished merge (an autostash
// leftover, a manual merge) never reaches a commit and the team remote.
func unstageConflictMarkers(root string) {
	out, _ := runCmdRaw(root, "git", "diff", "--cached", "--name-only", "-z", "--no-renames", "--diff-filter=AM")
	for rel := range strings.SplitSeq(string(out), "\x00") {
		if rel == "" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil || firstConflictMarkerLine(data) == 0 {
			continue
		}
		if _, err := runCmdErr(root, "git", "--literal-pathspecs", "reset", "-q", "--", rel); err == nil {
			logMsg("git", "not staging %s: it contains git conflict markers (resolve by hand, see `scribe doctor`)", sanitizeLogLine(rel))
		}
	}
}

// gitCommit creates a commit with the given message. Captures stderr so callers
// see the real reason (pre-commit hook failure, signing issue, nothing staged).
func gitCommit(root, message string) error {
	if err := commitBlocked(root); err != nil {
		return fmt.Errorf("git commit: %w", err)
	}
	cmd := exec.Command("git", "commit", "-m", message, "-m", versionTrailer(), "--no-gpg-sign") //nolint:noctx // git commit subprocess
	cmd.Dir = root
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			return fmt.Errorf("git commit: %w", err)
		}
		// One line, git's reason first, credentials masked.
		line := meaningfulGitLine(msg)
		if line == "" {
			line = firstLine(msg)
		}
		return fmt.Errorf("git commit: %s", redactGitOutput(line))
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
	logMsg("git", "push failed: %s", redactGitOutput(tailLines(out, 5)))
	if !isNonFastForward(out) {
		return pushError(err, out)
	}
	logMsg("git", "push rejected (non-fast-forward); attempting `git pull --rebase`")
	// Route through pullRebase, not a raw `git pull --rebase`: it
	// auto-resolves derived/coordination-file conflicts and ABORTS any
	// other conflicted rebase. The raw command used to return non-zero
	// and leave the repo mid-rebase with markers on disk for hours —
	// the exact state the conflict machinery exists to prevent.
	if ok, _, rerr := pullRebase(root); !ok || rerr != nil {
		logMsg("git", "%s", pullBeforePushFailed(rerr))
		return pushError(err, out)
	}
	out, err = runGitPush(root)
	if err != nil {
		logMsg("git", "push after rebase failed: %s", redactGitOutput(tailLines(out, 5)))
		return pushError(err, out)
	}
	return nil
}

// pushError adds git's own reason to a failed push, so a caller's
// "push error: exit status 128" names the cause. A push scribe stopped
// (timeout, signal) already says why.
func pushError(err error, out string) error {
	var stopped *gitStoppedError
	if err == nil || errors.As(err, &stopped) {
		return err
	}
	if line := redactGitOutput(meaningfulGitLine(out)); line != "" {
		return fmt.Errorf("%w: %s", err, line)
	}
	return err
}

// pullBeforePushFailed words the log line for a pull --rebase that a
// rejected push needed and that failed, by cause: only a conflict needs a
// person; a timeout or an unreachable remote clears on a later run.
func pullBeforePushFailed(rerr error) string {
	var stopped *gitStoppedError
	switch {
	case rerr == nil:
		return "pull --rebase did not run (no remote, not a repository, or HEAD not on a branch); push not retried"
	case errors.As(rerr, &stopped):
		return fmt.Sprintf("pull --rebase stopped: %v; push not retried, the next sync tries again", rerr)
	case strings.Contains(rerr.Error(), "needs manual resolution"), strings.Contains(rerr.Error(), "rebase is already in progress"):
		return fmt.Sprintf("pull --rebase failed: %v; resolve it by hand (git pull --rebase), then git push", rerr)
	default:
		return fmt.Sprintf("pull --rebase failed: %v; push not retried, the next sync tries again", rerr)
	}
}

// runGitPush runs `git push` and returns its combined output with the
// error, so callers log what git said instead of only that it failed.
// Bounded and interruptible (gitnet.go).
func runGitPush(root string) (string, error) {
	g := startGitNet()
	defer g.finish()
	cmd := g.command(root, nil, "push")
	out, err := cmd.CombinedOutput()
	g.stop()
	if g.killed() {
		return string(out), g.killedErr("git push")
	}
	return string(out), gitCmdErr(cmd, err)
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

// hasGit returns true if path contains a .git directory: a main checkout.
// A linked worktree or a submodule checkout (whose .git is a gitfile) reads
// as false, on purpose: project discovery and extraction fold worktrees
// into their main checkout. A check on the KB root wants isGitRepoRoot.
func hasGit(path string) bool {
	return dirExists(filepath.Join(path, ".git"))
}

// gitfileMaxBytes bounds the read of a .git file: one "gitdir: <path>"
// line, so PATH_MAX plus the prefix is plenty.
const gitfileMaxBytes = 8 << 10

// isGitRepoRoot reports whether path is the top of a git checkout of any
// kind: its .git is a directory (a main checkout), or a gitfile, the
// regular file "gitdir: <dir>" that a linked worktree (git worktree add)
// and a submodule checkout carry instead, naming a git dir that exists.
// Every check on the KB root uses it, so a KB checked out either way
// pulls, pauses during a rebase and gets the merge driver (issue #177).
// A stat and one small read, no subprocess, so doctor's budget holds. A
// subdirectory of a checkout is not a root (insideGitWorkTree answers
// that).
func isGitRepoRoot(path string) bool {
	dotGit := filepath.Join(path, ".git")
	fi, err := os.Stat(dotGit)
	if err != nil {
		return false
	}
	if fi.IsDir() {
		return true
	}
	if !fi.Mode().IsRegular() {
		return false
	}
	f, err := os.Open(dotGit)
	if err != nil {
		return false
	}
	defer f.Close()
	head, err := io.ReadAll(io.LimitReader(f, gitfileMaxBytes))
	if err != nil {
		return false
	}
	line, _, _ := strings.Cut(string(head), "\n")
	dir, ok := strings.CutPrefix(strings.TrimSpace(line), "gitdir:")
	if !ok {
		return false
	}
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return false
	}
	if !filepath.IsAbs(dir) {
		// Not filepath.Join: it cleans "kb/../.git/modules/kb" lexically,
		// which is wrong when path is reached through a symlink (~/kb ->
		// super/kb). The kernel resolves ".." after the symlink, as git
		// does.
		dir = path + string(filepath.Separator) + dir
	}
	return dirExists(dir)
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
