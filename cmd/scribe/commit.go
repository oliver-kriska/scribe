package main

import (
	"fmt"
	"strings"
	"time"
)

// CommitCmd auto-commits and pushes pending KB changes.
// Replaces scripts/auto-commit.sh.
type CommitCmd struct {
	Check bool `help:"Run the secret + stop-word gate over the staged index and exit non-zero on a finding; changes nothing (for the pre-commit hook)."`
}

// ReadOnly: --check reads the index and writes nothing, so it must not
// append a run record from inside a pre-commit hook.
func (c *CommitCmd) ReadOnly() bool { return c.Check }

// lockNames are the processes that do their own commits.
var lockNames = []string{"sync", "dream", "capture-imessage"}

func (c *CommitCmd) Run() error {
	root, err := kbDir()
	if err != nil {
		return err
	}
	if c.Check {
		return commitCheck(root)
	}
	return commitRun(root)
}

// commitCheck is `scribe commit --check`: the gate's verdict on the
// staged index, without holding or masking anything. Hand commits
// through the pre-commit hook get the same scan a scribe commit does.
func commitCheck(root string) error {
	findings := gateCheck(root, loadConfig(root))
	for _, f := range findings {
		fmt.Println("HELD " + f)
	}
	if len(findings) > 0 {
		return fmt.Errorf("commit gate: %d finding(s) in the staged index", len(findings))
	}
	return nil
}

func commitRun(root string) error {
	cfg := loadConfig(root)

	// Hold every process lock for the duration of the commit — not just
	// probe them. The old probe-and-release left a TOCTOU window where a
	// cron sync could start mid-commit and race the index (the exact
	// scenario that makes the secret gate's unstage fail).
	release, busy, err := holdLocks(cfg.LockDir, lockNames, root)
	if err != nil {
		return fmt.Errorf("acquire process locks: %w", err)
	}
	if busy != "" {
		logMsg("commit", "blocked by active %s process", busy)
		return nil
	}
	defer release()

	// Fast path: nothing changed (excluding output/). Raw output, not
	// runCmd: porcelain's first column may be a space (` M`), and
	// runCmd's TrimSpace would eat it on the first line.
	statusOut, _ := runCmdRaw(root, "git", "status", "--porcelain", "--", ".", ":!output/")
	if strings.TrimSpace(string(statusOut)) == "" {
		return nil
	}

	// A rebase or merge in progress, unmerged paths or a detached HEAD:
	// touch nothing, the index included. git add would mark conflicts
	// resolved, or slip unrelated edits into the commit a paused rebase
	// is replaying. Non-zero exit; scribe doctor shows the state.
	if reason := gitStateBlock(root); reason != "" {
		return fmt.Errorf("%s: nothing staged or committed (see scribe doctor)", reason)
	}

	// New articles written by a sync whose commit was debounced (or that
	// died before committing) land here — stamp contributor before they
	// get staged, same as the gitAddWiki funnel.
	stampContributor(root)

	// Stage everything except output/
	runCmd(root, "git", "add", "--ignore-errors", "--", ".", ":!output/")
	unstageConflictMarkers(root)

	// Commit gate — secret scanner (team mode) + stop-words filter (all
	// KBs), same funnel as gitAddWiki.
	if !commitGate(root, cfg) {
		logMsg("commit", "skipped: a detected secret or held word could not be held back — resolve and rerun")
		return nil
	}

	// Count what is ACTUALLY staged — after the gate (which may have
	// held files back) and after git add (which may have skipped
	// paths). The message must describe the commit, not the worktree:
	// counting the pre-stage status shipped "(2 wiki)" on a one-file
	// commit whenever the gate held a secret.
	stagedOut, _ := runCmdRaw(root, "git", "diff", "--cached", "--name-only", "-z", "--no-renames")
	var wikiN, rawN, configN, totalN int
	for path := range strings.SplitSeq(string(stagedOut), "\x00") {
		if path == "" {
			continue
		}
		totalN++
		switch {
		case hasAnyPrefix(path, wikiDirs):
			wikiN++
		case strings.HasPrefix(path, "raw/"):
			rawN++
		case strings.HasPrefix(path, "scripts/") ||
			strings.HasPrefix(path, "CLAUDE.md") ||
			strings.HasPrefix(path, "log.md") ||
			strings.HasPrefix(path, ".claude/"):
			configN++
		}
	}
	if totalN == 0 {
		// Everything that changed was held back (or add skipped it) —
		// an empty git commit would error, and there is nothing to say.
		logMsg("commit", "nothing committable — pending changes were held back")
		return nil
	}

	// Build commit message
	var parts []string
	if wikiN > 0 {
		parts = append(parts, fmt.Sprintf("%d wiki", wikiN))
	}
	if rawN > 0 {
		parts = append(parts, fmt.Sprintf("%d raw", rawN))
	}
	if configN > 0 {
		parts = append(parts, fmt.Sprintf("%d config", configN))
	}
	if len(parts) == 0 {
		parts = append(parts, "changes")
	}
	msg := fmt.Sprintf("auto: %s (%s)", time.Now().Format("2006-01-02"), strings.Join(parts, ", "))

	// Commit
	if err := gitCommit(root, msg); err != nil {
		return fmt.Errorf("commit failed: %w", err)
	}

	// Push if remote exists
	if runCmd(root, "git", "remote", "get-url", "origin") != "" {
		if err := gitPush(root); err != nil {
			logMsg("commit", "push failed: %v", err)
		}
	}

	// Reindex when this commit carried wiki content. `scribe commit` is
	// the hourly sweep that picks up everything sync did not produce
	// itself — an article written straight into the KB by an agent
	// session or by hand. sync only reindexes on runs where IT extracted,
	// absorbed, or pulled something, so without this those files were
	// committed and then sat unsearchable until some unrelated sync run
	// happened to fire. Gated on wikiN because raw/ and config-only
	// commits are outside the qmd collection pattern. `qmd update` is
	// incremental (~1s on a 200-article KB); `qmd embed` loads the
	// embedding model and can take minutes after a bulk import, and the
	// locks below are held for all of it. Acceptable for an hourly job.
	//
	// Runs while the sync/dream/capture locks are still held, so it
	// cannot race a concurrent sync's own reindex. Deliberately does NOT
	// rebuild _index.md/_backlinks.json: those are repo files, so writing
	// them after the commit would dirty the tree for the next run, and
	// sync already rebuilds them. qmd's index lives outside the repo.
	if wikiN > 0 {
		if err := reindexQMD(root, "commit"); err != nil {
			// Degraded, not a bare log: the commit landed but its content
			// stays unsearchable until some later run reindexes it, which
			// is deferred work and must reach `scribe doctor`. Rule per
			// 9c6d8bf ("a seam records degraded when a unit of work is
			// lost, repeated, or deferred").
			logPhaseFailure("commit", "qmd reindex", err)
		}
	}

	logMsg("commit", "%s", msg)
	return nil
}

// hasAnyPrefix checks if path starts with any of the given directory prefixes.
func hasAnyPrefix(path string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(path, p+"/") {
			return true
		}
	}
	return false
}
