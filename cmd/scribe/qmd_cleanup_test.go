package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// setupQMDCleanup puts a qmd on PATH that records its arguments, and returns
// a func reporting how many times it ran.
func setupQMDCleanup(t *testing.T, script string) func() string {
	t.Helper()
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	body := "#!/bin/sh\necho \"$@\" >> '" + calls + "'\n" + script + "\n"
	if err := os.WriteFile(filepath.Join(dir, "qmd"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("SCRIBE_SKIP_REINDEX", "")
	return func() string {
		b, _ := os.ReadFile(calls)
		return string(b)
	}
}

var twoCleanups = strings.Repeat("cleanup\n", 2)

func TestCleanupQMD_RunsOncePerWeek(t *testing.T) {
	calls := setupQMDCleanup(t, "echo 'Removed 5 orphaned embedding chunks'")
	root, locks := t.TempDir(), t.TempDir()

	cleanupQMDIfDue(root, locks)
	cleanupQMDIfDue(root, locks)
	if got := calls(); got != "cleanup\n" {
		t.Fatalf("qmd calls = %q, want one cleanup", got)
	}

	old := time.Now().Add(-7 * 24 * time.Hour)
	if err := os.Chtimes(qmdCleanupStampPath(), old, old); err != nil {
		t.Fatal(err)
	}
	cleanupQMDIfDue(root, locks)
	if got := calls(); got != twoCleanups {
		t.Errorf("qmd calls = %q, want a second cleanup after a week", got)
	}
}

func TestCleanupQMD_FailureIsReportedAndRetried(t *testing.T) {
	resetRunOutcome()
	t.Cleanup(resetRunOutcome)
	calls := setupQMDCleanup(t, "echo 'database is locked'; exit 1")
	root, locks := t.TempDir(), t.TempDir()

	cleanupQMDIfDue(root, locks)
	if phases, _ := degradedPhases(); len(phases) != 1 || phases[0] != "qmd cleanup" {
		t.Errorf("degraded phases = %v, want [qmd cleanup]", phases)
	}
	cleanupQMDIfDue(root, locks)
	if got := calls(); got != twoCleanups {
		t.Errorf("qmd calls = %q, want a retry after the failure", got)
	}
}

func TestCleanupQMD_StaysOutOfARunningSync(t *testing.T) {
	calls := setupQMDCleanup(t, "true")
	wait, retry := qmdCleanupLockWait, qmdCleanupLockRetry
	qmdCleanupLockWait, qmdCleanupLockRetry = 20*time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() { qmdCleanupLockWait, qmdCleanupLockRetry = wait, retry })
	root, locks := t.TempDir(), t.TempDir()

	lf, ok, err := acquireLock(lockPathFor(locks, "sync", root))
	if err != nil || !ok {
		t.Fatalf("take the sync lock: ok=%v err=%v", ok, err)
	}
	cleanupQMDIfDue(root, locks)
	if got := calls(); got != "" {
		t.Errorf("qmd ran during a sync: %q", got)
	}
	releaseLock(lf)
	cleanupQMDIfDue(root, locks)
	if got := calls(); got != "cleanup\n" {
		t.Errorf("qmd calls = %q, want a cleanup once the sync is done", got)
	}
}
