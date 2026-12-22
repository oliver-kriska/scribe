package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// qmd keeps the vectors of every past version of a page: `update` and
// `embed` only add. Its search takes the nearest vectors first and drops the
// outdated ones afterwards, so leftovers push real pages out of the results.
// The full dream therefore runs `qmd cleanup`, about once a week.

// qmdCleanupEvery is a little under a week so a weekly dream is always due,
// while a dream started by hand the day after is not.
const qmdCleanupEvery = 6 * 24 * time.Hour

// Cleanup rewrites the index and blocks a concurrent `qmd update`, so it
// holds the sync lock, waiting this long for a running sync to finish.
var (
	qmdCleanupLockWait  = 15 * time.Minute
	qmdCleanupLockRetry = 15 * time.Second
)

// qmdCleanupStampPath records the last successful cleanup. It sits in the
// user config dir, not the KB: the index belongs to the machine.
func qmdCleanupStampPath() string { return filepath.Join(userConfigDir(), "qmd-cleanup") }

func qmdCleanupDue(now time.Time) bool {
	fi, err := os.Stat(qmdCleanupStampPath())
	return err != nil || now.Sub(fi.ModTime()) >= qmdCleanupEvery
}

// cleanupQMDIfDue removes outdated vectors from the qmd index. It never fails
// the dream; a cleanup that did not happen is tried again by the next one.
func cleanupQMDIfDue(root, lockDir string) {
	if os.Getenv("SCRIBE_SKIP_REINDEX") == "1" || !qmdCleanupDue(time.Now()) {
		return
	}
	run := func() error {
		logMsg("dream", "qmd cleanup: removing vectors of old page versions (the first run can take 15+ minutes)...")
		start := time.Now()
		out, err := runQMD(root, "cleanup")
		if err != nil {
			logPhaseDegraded("dream", "qmd cleanup", "qmd cleanup failed: %v: %s", err, lastLine(out))
			return nil
		}
		for line := range strings.Lines(out) {
			if strings.Contains(line, "orphaned") {
				logMsg("dream", "qmd cleanup: %s", strings.TrimSpace(line))
			}
		}
		logMsg("dream", "qmd cleanup done in %s", time.Since(start).Round(time.Second))
		if err := os.MkdirAll(userConfigDir(), 0o755); err != nil {
			return err
		}
		return os.WriteFile(qmdCleanupStampPath(), []byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o600)
	}

	deadline := time.Now().Add(qmdCleanupLockWait)
	for {
		err := withLock(lockDir, "sync", root, run)
		if errors.Is(err, errLockBusy) {
			if time.Now().Before(deadline) {
				time.Sleep(qmdCleanupLockRetry)
				continue
			}
			logMsg("dream", "qmd cleanup skipped: a sync is still running, the next full dream tries again")
			return
		}
		if err != nil {
			logPhaseDegraded("dream", "qmd cleanup", "qmd cleanup: %v", err)
		}
		return
	}
}
