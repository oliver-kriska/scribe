package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// testDriverCommand points merge.scribe.driver at this test binary, which
// TestMain turns into the scribe CLI when SCRIBE_TEST_RUN_CLI=1. That way
// the integration tests run the real `merge-file` code path through git.
func testDriverCommand(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return "SCRIBE_TEST_RUN_CLI=1 " + shellQuote(exe) + " merge-file -- %O %A %B %P"
}

// stubMergeDriverCommand swaps the driver command ensureMergeDriver writes
// and returns the restore func.
func stubMergeDriverCommand(cmd string) func() {
	prev := mergeDriverCommand
	mergeDriverCommand = func() string { return cmd }
	return func() { mergeDriverCommand = prev }
}

func cloneKB(t *testing.T, origin, name string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	gitRun(t, t.TempDir(), "clone", "-q", origin, dir)
	gitRun(t, dir, "config", "user.name", name)
	gitRun(t, dir, "config", "user.email", name+"@example.com")
	return dir
}

func commitAll(t *testing.T, dir, msg string) {
	t.Helper()
	gitRun(t, dir, "add", "-A")
	gitRun(t, dir, "commit", "-q", "-m", msg)
}

func readKB(t *testing.T, dir, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	return string(data)
}

// TestMergeDriver_TwoClonesConverge reproduces the 2026-11-09 conflicts in
// one rebase: a raw article whose auto block both machines wrote, an
// article whose related: list both machines grew, an article body both
// machines edited on the same line, and a delete/modify. Both clones must
// push and end on the same tree with nothing lost and no markers.
func TestMergeDriver_TwoClonesConverge(t *testing.T) {
	defer stubMergeDriverCommand(testDriverCommand(t))()

	origin := filepath.Join(t.TempDir(), "origin.git")
	gitRun(t, t.TempDir(), "init", "-q", "--bare", origin)
	seed := initTestGitRepo(t, "Seeder")
	if _, err := ensureGitattributes(seed); err != nil {
		t.Fatal(err)
	}
	rawBase := "---\ntitle: R\n---\n# R\n\nraw body\n"
	articleBase := "---\ntitle: X\nrelated: [\"[[A]]\"]\n---\n# X\n\nbody\n"
	writeKBFile(t, seed, "raw/articles/r.md", rawBase)
	writeKBFile(t, seed, "decisions/x.md", articleBase)
	writeKBFile(t, seed, "wiki/y.md", "# Y\n\nline one\n")
	writeKBFile(t, seed, "ideas/d.md", "keep me\n")
	commitAll(t, seed, "base")
	gitRun(t, seed, "remote", "add", "origin", origin)
	gitRun(t, seed, "push", "-q", "-u", "origin", "HEAD:main")

	alice := cloneKB(t, origin, "alice")
	bob := cloneKB(t, origin, "bob")

	rawWith := func(p string) string {
		out, err := insertRetrievalContext(rawBase, p)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	writeKBFile(t, alice, "raw/articles/r.md", rawWith("Zulu context."))
	writeKBFile(t, alice, "decisions/x.md", strings.Replace(articleBase, `"[[A]]"]`, `"[[A]]", "[[B]]"]`, 1))
	writeKBFile(t, alice, "wiki/y.md", "# Y\n\nalice line\n")
	if err := os.Remove(filepath.Join(alice, "ideas", "d.md")); err != nil {
		t.Fatal(err)
	}
	commitAll(t, alice, "alice")

	writeKBFile(t, bob, "raw/articles/r.md", rawWith("Alpha context."))
	writeKBFile(t, bob, "decisions/x.md", strings.Replace(articleBase, `"[[A]]"]`, `"[[A]]", "[[C]]"]`, 1))
	writeKBFile(t, bob, "wiki/y.md", "# Y\n\nbob line\n")
	writeKBFile(t, bob, "ideas/d.md", "keep me, edited\n")
	commitAll(t, bob, "bob")

	if err := gitPush(alice); err != nil {
		t.Fatalf("alice push: %v", err)
	}
	if err := gitPush(bob); err != nil {
		t.Fatalf("bob push must rebase through the driver and succeed: %v", err)
	}
	if ok, _, err := pullRebase(alice); !ok || err != nil {
		t.Fatalf("alice pull: ok=%v err=%v", ok, err)
	}

	headA, headB := gitSHA(alice), gitSHA(bob)
	headOrigin := runCmd(origin, "git", "rev-parse", "main")
	if headA != headB || headB != headOrigin {
		t.Fatalf("clones did not converge: alice=%s bob=%s origin=%s", headA, headB, headOrigin)
	}

	if got := readKB(t, bob, "raw/articles/r.md"); got != rawWith("Alpha context.") {
		t.Errorf("raw article:\n%s", got)
	}
	x := readKB(t, bob, "decisions/x.md")
	for _, w := range []string{"[[A]]", "[[B]]", "[[C]]"} {
		if !strings.Contains(x, w) {
			t.Errorf("decisions/x.md lost %s:\n%s", w, x)
		}
	}
	y := readKB(t, bob, "wiki/y.md")
	if !strings.Contains(y, "alice line") || !strings.Contains(y, "bob line") {
		t.Errorf("wiki/y.md lost a side:\n%s", y)
	}
	if got := readKB(t, bob, "ideas/d.md"); got != "keep me, edited\n" {
		t.Errorf("delete/modify must keep the modified side, got %q", got)
	}
	for _, dir := range []string{alice, bob} {
		if hits := findConflictMarkers(dir); len(hits) > 0 {
			t.Errorf("conflict markers in %s: %v", dir, hits)
		}
		if gitIsDirty(dir) {
			t.Errorf("%s left dirty:\n%s", dir, runCmd(dir, "git", "status", "--porcelain"))
		}
	}
}

// TestPullRebase_AutostashConflictOnDerivedFile: an uncommitted local
// edit to a derived file collides with the pulled version when the
// autostash re-applies. No rebase is in progress then, and the resolver
// used to return early and leave the markers for the next commit.
func TestPullRebase_AutostashConflictOnDerivedFile(t *testing.T) {
	origin := filepath.Join(t.TempDir(), "origin.git")
	gitRun(t, t.TempDir(), "init", "-q", "--bare", origin)
	seed := initTestGitRepo(t, "Seeder")
	writeKBFile(t, seed, "wiki/_index.md", "index v0\n")
	commitAll(t, seed, "base")
	gitRun(t, seed, "remote", "add", "origin", origin)
	gitRun(t, seed, "push", "-q", "-u", "origin", "HEAD:main")

	alice := cloneKB(t, origin, "alice")
	bob := cloneKB(t, origin, "bob")
	writeKBFile(t, alice, "wiki/_index.md", "index alice\n")
	commitAll(t, alice, "alice")
	gitRun(t, alice, "push", "-q", "origin", "HEAD:main")

	writeKBFile(t, bob, "wiki/_index.md", "index bob, uncommitted\n")
	ok, _, err := pullRebase(bob)
	if !ok || err != nil {
		t.Fatalf("pullRebase: ok=%v err=%v", ok, err)
	}
	if got := conflictedFiles(bob); len(got) != 0 {
		t.Errorf("unmerged files remain: %v", got)
	}
	if line := firstConflictMarkerLine([]byte(readKB(t, bob, "wiki/_index.md"))); line != 0 {
		t.Errorf("markers left in _index.md")
	}
	if gitSHA(bob) != gitSHA(alice) {
		t.Errorf("bob did not move to the pulled commit")
	}
	if list := runCmd(bob, "git", "stash", "list"); list != "" {
		t.Errorf("the autostash entry was left behind after its conflict was resolved:\n%s", list)
	}
}

// TestPullRebase_AbortNamesEveryConflictedFile: when the fallback must
// abort, the error lists every file a human has to merge, not the first.
func TestPullRebase_AbortNamesEveryConflictedFile(t *testing.T) {
	clone := setupCloneWithConflict(t, "README.md", "notes.txt")
	_, _, err := pullRebase(clone)
	if err == nil {
		t.Fatal("unclassified conflicts must abort")
	}
	for _, f := range []string{"README.md", "notes.txt"} {
		if !strings.Contains(err.Error(), f) {
			t.Errorf("error %q does not name %s", err, f)
		}
	}
	if rebaseInProgress(clone) {
		t.Error("rebase left in progress")
	}
}

// TestPullRebase_IgnoresCommitSigning: a global commit.gpgsign=true made
// every replayed commit fail on 2026-11-07. Scribe's pull and rebase
// steps must not sign, even when signing cannot work.
func TestPullRebase_IgnoresCommitSigning(t *testing.T) {
	clone := setupCloneWithConflict(t, "wiki/_index.md")
	gitRun(t, clone, "config", "commit.gpgsign", "true")
	gitRun(t, clone, "config", "gpg.program", "false")
	if ok, _, err := pullRebase(clone); !ok || err != nil {
		t.Fatalf("pullRebase with unusable signing: ok=%v err=%v", ok, err)
	}
	if rebaseInProgress(clone) {
		t.Error("rebase left in progress")
	}
}

// TestPullRebase_LeavesManualMergeAlone: a failed pull with no rebase
// running did not create the conflicts on disk, so the resolver must
// not touch them (a person may be mid-merge).
func TestPullRebase_LeavesManualMergeAlone(t *testing.T) {
	clone := setupCloneWithConflict(t, "wiki/_index.md")
	gitRun(t, clone, "fetch", "-q")
	cmd := exec.Command("git", "merge", "origin/main") //nolint:noctx // test fixture, expected to conflict
	cmd.Dir = clone
	_ = cmd.Run()
	if len(conflictedFiles(clone)) == 0 {
		t.Fatal("fixture: expected a manual merge conflict")
	}
	if ok, _, _ := pullRebase(clone); ok {
		t.Error("pull during an unfinished merge must fail")
	}
	if got := conflictedFiles(clone); len(got) != 1 {
		t.Errorf("resolver touched the manual merge; unmerged = %v", got)
	}
}

// --- review of #162 ---

// newTeamOrigin seeds a bare origin with files and returns it.
func newTeamOrigin(t *testing.T, files map[string]string) string {
	t.Helper()
	origin := filepath.Join(t.TempDir(), "origin.git")
	gitRun(t, t.TempDir(), "init", "-q", "--bare", origin)
	seed := initTestGitRepo(t, "Seeder")
	for rel, content := range files {
		writeKBFile(t, seed, rel, content)
	}
	commitAll(t, seed, "base")
	gitRun(t, seed, "remote", "add", "origin", origin)
	gitRun(t, seed, "push", "-q", "-u", "origin", "HEAD:main")
	return origin
}

// TestPullRebase_SigningOffForCleanReplay: a local commit that replays
// without conflict is re-committed by the pull itself, so the pull (not
// only rebase --continue) must turn signing off.
func TestPullRebase_SigningOffForCleanReplay(t *testing.T) {
	origin := newTeamOrigin(t, map[string]string{"wiki/a.md": "a\n"})
	alice := cloneKB(t, origin, "alice")
	bob := cloneKB(t, origin, "bob")
	writeKBFile(t, alice, "wiki/alice.md", "alice\n")
	commitAll(t, alice, "alice")
	gitRun(t, alice, "push", "-q", "origin", "HEAD:main")
	writeKBFile(t, bob, "wiki/bob.md", "bob\n")
	commitAll(t, bob, "bob")
	gitRun(t, bob, "config", "commit.gpgsign", "true")
	gitRun(t, bob, "config", "gpg.program", "false")
	if ok, _, err := pullRebase(bob); !ok || err != nil {
		t.Fatalf("pullRebase with unusable signing: ok=%v err=%v", ok, err)
	}
	if rebaseInProgress(bob) {
		t.Error("rebase left in progress")
	}
}

// TestPullRebase_DeleteModifyOutsideKBClassesAborts: keep-modified is a
// KB rule; a delete/modify on any other path needs a person.
func TestPullRebase_DeleteModifyOutsideKBClassesAborts(t *testing.T) {
	origin := newTeamOrigin(t, map[string]string{"README.md": "readme\n", "decisions/d.md": "keep\n"})
	alice := cloneKB(t, origin, "alice")
	bob := cloneKB(t, origin, "bob")
	if err := os.Remove(filepath.Join(alice, "README.md")); err != nil {
		t.Fatal(err)
	}
	commitAll(t, alice, "alice deletes")
	gitRun(t, alice, "push", "-q", "origin", "HEAD:main")
	writeKBFile(t, bob, "README.md", "readme, edited\n")
	commitAll(t, bob, "bob edits")
	_, _, err := pullRebase(bob)
	if err == nil || !strings.Contains(err.Error(), "README.md") {
		t.Fatalf("delete/modify on an unclassified path must abort and name it, got %v", err)
	}
	if rebaseInProgress(bob) {
		t.Error("rebase left in progress")
	}
}

// TestPullRebase_LeavesUserRebaseAlone: a rebase the user started by hand
// is theirs to --continue or --abort; the resolver must not touch it.
func TestPullRebase_LeavesUserRebaseAlone(t *testing.T) {
	clone := setupCloneWithConflict(t, "wiki/_index.md")
	gitRun(t, clone, "fetch", "-q")
	cmd := exec.Command("git", "-c", "commit.gpgsign=false", "rebase", "origin/main") //nolint:noctx // test fixture, expected to conflict
	cmd.Dir = clone
	_ = cmd.Run()
	if !rebaseInProgress(clone) {
		t.Fatal("fixture: expected a stopped manual rebase")
	}
	if ok, _, _ := pullRebase(clone); ok {
		t.Error("pull during the user's rebase must fail")
	}
	if !rebaseInProgress(clone) {
		t.Error("resolver finished or aborted the user's rebase")
	}
	if got := conflictedFiles(clone); len(got) != 1 {
		t.Errorf("resolver touched the user's rebase; unmerged = %v", got)
	}
}

func TestConflictedFiles_NonASCIIPath(t *testing.T) {
	clone := setupCloneWithConflict(t, "notes/café.txt")
	gitRun(t, clone, "fetch", "-q")
	cmd := exec.Command("git", "merge", "origin/main") //nolint:noctx // test fixture, expected to conflict
	cmd.Dir = clone
	_ = cmd.Run()
	if got := conflictedFiles(clone); len(got) != 1 || got[0] != "notes/café.txt" {
		t.Errorf("conflictedFiles = %q, want [notes/café.txt]", got)
	}
}

// TestPullRebaseRollingEntriesUnion: the pull fallback merges a rolling
// file three-way too, so both prepended entries survive whole.
func TestPullRebaseRollingEntriesUnion(t *testing.T) {
	fm := "---\ntitle: \"Alpha Learnings\"\nrolling: true\n---\n\n"
	old := "## 2026-01-01 | Old\n\nold body\n\n---\n\n"
	alice := "## 2026-02-01 | Alice\n\nalice body\n\n---\n\n"
	bob := "## 2026-02-02 | Bob\n\nbob body\n\n---\n\n"
	clone := setupCloneContentConflict(t, "projects/alpha/learnings.md", fm+old, fm+alice+old, fm+bob+old)
	if _, _, err := pullRebase(clone); err != nil {
		t.Fatalf("rolling conflict must merge, got: %v", err)
	}
	got := readKB(t, clone, "projects/alpha/learnings.md")
	for _, w := range []string{alice, bob, old} {
		if !strings.Contains(got, w) {
			t.Errorf("entry not kept whole: %q\nin:\n%s", w, got)
		}
	}
}

// --- round 2 review of #162 ---

// stoppedRebase returns a clone stopped mid-rebase on a conflict in
// wiki/_index.md, the state a killed pull (or a person) leaves.
func stoppedRebase(t *testing.T) string {
	t.Helper()
	clone := setupCloneWithConflict(t, "wiki/_index.md")
	gitRun(t, clone, "fetch", "-q")
	cmd := exec.Command("git", "-c", "commit.gpgsign=false", "rebase", "origin/main") //nolint:noctx // test fixture, expected to conflict
	cmd.Dir = clone
	_ = cmd.Run()
	if !rebaseInProgress(clone) {
		t.Fatal("fixture: expected a stopped rebase")
	}
	return clone
}

// stoppedScribePull is a scribe pull killed mid-rebase: the sentinel of
// a pull that started at start (by pid), then git pull --rebase stopped
// on a conflict.
// The pull is scribePullCommand, exactly what pullRebase runs.
func stoppedScribePull(t *testing.T, pid int, start time.Time) string {
	t.Helper()
	return stopScribePullIn(t, setupCloneWithConflict(t, "wiki/_index.md"), pid, start)
}

func stopScribePullIn(t *testing.T, clone string, pid int, start time.Time) string {
	t.Helper()
	writeSentinel(t, clone, pid, start)
	_ = scribePullCommand(context.Background(), clone).Run()
	if !rebaseInProgress(clone) {
		t.Fatal("fixture: expected a stopped rebase")
	}
	return clone
}

// TestScribePullCommand_ReflogNamesScribe: real git writes the reflog
// entry scribePullInterrupted looks for, whatever GIT_REFLOG_ACTION the
// caller inherited.
func TestScribePullCommand_ReflogNamesScribe(t *testing.T) {
	t.Setenv("GIT_REFLOG_ACTION", "something-else")
	clone := stoppedScribePull(t, deadPID(t), time.Now())
	start, ok := lastRebaseStartReflog(clone)
	if !ok || !strings.HasPrefix(start, "scribe-pull (start): checkout ") {
		t.Errorf("reflog start entry = %q (available=%v)", start, ok)
	}
	if !scribePullInterrupted(clone) {
		t.Error("scribe does not recognize its own interrupted pull")
	}
}

// TestPullRebase_ReflogUnavailable: with no HEAD reflog the rebase owner
// cannot be confirmed; the error and the doctor row say so.
func TestPullRebase_ReflogUnavailable(t *testing.T) {
	clone := setupCloneWithConflict(t, "wiki/_index.md")
	gitRun(t, clone, "config", "core.logAllRefUpdates", "false")
	if err := os.RemoveAll(filepath.Join(clone, ".git", "logs")); err != nil {
		t.Fatal(err)
	}
	stopScribePullIn(t, clone, deadPID(t), time.Now())
	if _, ok := lastRebaseStartReflog(clone); ok {
		t.Fatal("fixture: HEAD reflog still written")
	}
	if ok, _, err := pullRebase(clone); ok || err == nil || !strings.Contains(err.Error(), "reflog is unavailable") {
		t.Errorf("pull: ok=%v err=%v", ok, err)
	}
	if !rebaseInProgress(clone) {
		t.Error("rebase was aborted without confirming its owner")
	}
	if row, _ := rebaseInProgressCheck(clone); row.Status != statusFail || !strings.Contains(row.Detail, "reflog is unavailable") {
		t.Errorf("doctor row: %+v", row)
	}
}

// TestPullRebase_LockUnavailableStillPulls: a pull lock that cannot be
// taken for a reason other than another pull (no flock on the
// filesystem; here a directory in the way) must not stop every pull.
func TestPullRebase_LockUnavailableStillPulls(t *testing.T) {
	clone := setupCloneWithConflict(t, "wiki/_index.md")
	gitRun(t, clone, "reset", "-q", "--hard", "origin/main")
	if err := os.MkdirAll(filepath.Join(clone, ".git", "scribe-pull.lock"), 0o755); err != nil {
		t.Fatal(err)
	}
	if ok, _, err := pullRebase(clone); !ok || err != nil {
		t.Errorf("pull with an unusable lock: ok=%v err=%v", ok, err)
	}
}

// TestMergeFile_GitMergeFileFailureExitsTwo: when the text-merge fallback
// itself fails (exit 255 here: the base is missing), %A holds no markers,
// so the driver must not exit 1 ("conflict left").
func TestMergeFile_GitMergeFileFailureExitsTwo(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeKBFile(t, dir, "a", "alice\n")
	writeKBFile(t, dir, "b", "bob\n")
	cmd := exec.Command(exe, "merge-file", "--", filepath.Join(dir, "missing"), filepath.Join(dir, "a"), filepath.Join(dir, "b"), "README.md") //nolint:noctx // test runs the CLI
	cmd.Env = append(os.Environ(), "SCRIBE_TEST_RUN_CLI=1")
	out, err := cmd.CombinedOutput()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 2 {
		t.Fatalf("want exit 2, got %v\n%s", err, out)
	}
}

func deadPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("true") //nolint:noctx // test helper
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	return cmd.Process.Pid
}

func writeSentinel(t *testing.T, repo string, pid int, started time.Time) {
	t.Helper()
	p := scribePullSentinel(repo)
	if err := os.WriteFile(p, []byte(fmt.Sprintf("%d %d\n", pid, started.Unix())), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestPullRebase_AbortsRebaseOfInterruptedScribePull: a pull killed
// mid-rebase leaves rebase-merge/ and its sentinel; the next pull aborts
// that rebase and pulls again instead of refusing forever.
func TestPullRebase_AbortsRebaseOfInterruptedScribePull(t *testing.T) {
	clone := stoppedScribePull(t, deadPID(t), time.Now())
	if ok, _, err := pullRebase(clone); !ok || err != nil {
		t.Fatalf("pull after an interrupted scribe pull: ok=%v err=%v", ok, err)
	}
	if rebaseInProgress(clone) {
		t.Error("rebase still in progress")
	}
	if _, err := os.Stat(scribePullSentinel(clone)); !os.IsNotExist(err) {
		t.Errorf("sentinel left behind: %v", err)
	}
}

// TestPullRebase_LeavesUserRebaseDespiteStaleSentinel: a pull killed
// before its rebase began (Ctrl-C during the fetch) leaves a dead-pid
// sentinel and no rebase. A rebase the user starts later is still theirs.
func TestPullRebase_LeavesUserRebaseDespiteStaleSentinel(t *testing.T) {
	for name, fixture := range map[string]func(t *testing.T) string{
		// The user's own git rebase, right after the killed pull.
		"user rebase": func(t *testing.T) string {
			clone := setupCloneWithConflict(t, "wiki/_index.md")
			writeSentinel(t, clone, deadPID(t), time.Now())
			gitRun(t, clone, "fetch", "-q")
			cmd := exec.Command("git", "-c", "commit.gpgsign=false", "rebase", "origin/main") //nolint:noctx // test fixture, expected to conflict
			cmd.Dir = clone
			_ = cmd.Run()
			return clone
		},
		// The user's own git pull --rebase, an hour after the killed pull.
		"user pull later": func(t *testing.T) string {
			return stoppedScribePull(t, deadPID(t), time.Now().Add(-time.Hour))
		},
	} {
		t.Run(name, func(t *testing.T) {
			clone := fixture(t)
			if !rebaseInProgress(clone) {
				t.Fatal("fixture: expected a stopped rebase")
			}
			if ok, _, err := pullRebase(clone); ok || err == nil || !strings.Contains(err.Error(), "already in progress") {
				t.Errorf("pull over the user's rebase: ok=%v err=%v", ok, err)
			}
			if !rebaseInProgress(clone) {
				t.Error("the user's rebase was aborted")
			}
			if row, _ := rebaseInProgressCheck(clone); row.Status != statusFail {
				t.Errorf("doctor calls the user's rebase scribe's: %+v", row)
			}
		})
	}
}

// TestPullRebase_RemovesStaleSentinelWithoutRebase: a sentinel with no
// rebase behind it is removed when the next pull starts.
func TestPullRebase_RemovesStaleSentinelWithoutRebase(t *testing.T) {
	clone := setupCloneWithConflict(t, "wiki/_index.md")
	writeSentinel(t, clone, deadPID(t), time.Now())
	if ok, _, err := pullRebase(clone); !ok || err != nil {
		t.Fatalf("pull: ok=%v err=%v", ok, err)
	}
	if _, err := os.Stat(scribePullSentinel(clone)); !os.IsNotExist(err) {
		t.Errorf("stale sentinel left behind: %v", err)
	}
}

// TestPullRebase_OnePullPerRepo: a second pull (another process: the
// dream lease while sync pulls) waits for the pull lock, then gives up
// instead of racing on the same rebase.
func TestPullRebase_OnePullPerRepo(t *testing.T) {
	clone := setupCloneWithConflict(t, "wiki/_index.md")
	release, err := lockScribePull(clone)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	old := pullLockWait
	pullLockWait = 300 * time.Millisecond
	t.Cleanup(func() { pullLockWait = old })
	if ok, _, err := pullRebase(clone); ok || err == nil || !strings.Contains(err.Error(), "another scribe pull") {
		t.Errorf("pull while another holds the lock: ok=%v err=%v", ok, err)
	}
	if rebaseInProgress(clone) {
		t.Error("the second pull started a rebase")
	}
}

func TestPullRebase_LeavesRunningScribePullAlone(t *testing.T) {
	clone := stoppedScribePull(t, os.Getpid(), time.Now())
	if ok, _, _ := pullRebase(clone); ok {
		t.Error("a rebase owned by a live scribe pull must not be touched")
	}
	if !rebaseInProgress(clone) {
		t.Error("rebase was aborted")
	}
}

// TestGitCommit_RefusesMidRebaseOrDetached: a commit on the detached
// mid-rebase HEAD lands on no branch and is lost on --abort.
func TestGitCommit_RefusesMidRebaseOrDetached(t *testing.T) {
	clone := stoppedRebase(t)
	writeKBFile(t, clone, "wiki/new.md", "new\n")
	gitRun(t, clone, "add", "wiki/new.md")
	before := gitSHA(clone)
	if err := gitCommit(clone, "mid-rebase"); err == nil || !strings.Contains(err.Error(), "rebase") {
		t.Errorf("commit mid-rebase: err=%v", err)
	}
	if gitSHA(clone) != before {
		t.Error("HEAD moved")
	}

	repo := initTestGitRepo(t, "Tester")
	writeKBFile(t, repo, "a.md", "a\n")
	commitAll(t, repo, "a")
	gitRun(t, repo, "checkout", "-q", "--detach")
	writeKBFile(t, repo, "b.md", "b\n")
	gitRun(t, repo, "add", "b.md")
	if err := gitCommit(repo, "detached"); err == nil || !strings.Contains(err.Error(), "not on a branch") {
		t.Errorf("commit on detached HEAD: err=%v", err)
	}
}

func TestRebaseInProgressCheck(t *testing.T) {
	clone := stoppedRebase(t)
	row, ok := rebaseInProgressCheck(clone)
	if !ok || row.Status != statusFail || !strings.Contains(row.Fix, "--continue") || !strings.Contains(row.Fix, "discards") {
		t.Errorf("user rebase row: ok=%v %+v", ok, row)
	}
	// A dead-pid sentinel does not make the user's rebase scribe's.
	writeSentinel(t, clone, deadPID(t), time.Now())
	if row, _ := rebaseInProgressCheck(clone); row.Status != statusFail {
		t.Errorf("user rebase with a stale sentinel: %+v", row)
	}
	clone = stoppedScribePull(t, deadPID(t), time.Now())
	if row, _ := rebaseInProgressCheck(clone); row.Status != statusWarn || !strings.Contains(row.Detail, "interrupted scribe pull") {
		t.Errorf("interrupted scribe pull row: %+v", row)
	}
	if _, ok := rebaseInProgressCheck(initTestGitRepo(t, "Clean")); ok {
		t.Error("no row without a rebase")
	}
}

// TestGitAddWiki_NeverStagesUnmergedPaths: markers in a code fence or
// none at all (a failed driver) pass the marker scan; the path is still
// unmerged and must stay so.
func TestGitAddWiki_NeverStagesUnmergedPaths(t *testing.T) {
	repo := initTestGitRepo(t, "Tester")
	writeKBFile(t, repo, "decisions/fenced.md", "base\n")
	writeKBFile(t, repo, "decisions/plain.md", "base\n")
	commitAll(t, repo, "base")
	gitRun(t, repo, "checkout", "-q", "-b", "side")
	writeKBFile(t, repo, "decisions/fenced.md", "side\n")
	writeKBFile(t, repo, "decisions/plain.md", "side\n")
	commitAll(t, repo, "side")
	gitRun(t, repo, "checkout", "-q", "-")
	writeKBFile(t, repo, "decisions/fenced.md", "main\n")
	writeKBFile(t, repo, "decisions/plain.md", "main\n")
	commitAll(t, repo, "main")
	cmd := exec.Command("git", "merge", "side") //nolint:noctx // test fixture, expected to conflict
	cmd.Dir = repo
	_ = cmd.Run()
	writeKBFile(t, repo, "decisions/fenced.md", "```\n<<<<<<< HEAD\nmain\n=======\nside\n>>>>>>> side\n```\n")
	writeKBFile(t, repo, "decisions/plain.md", "one side only\n")
	writeKBFile(t, repo, "decisions/other.md", "fine\n")
	gitAddWiki(repo)
	if got := conflictedFiles(repo); len(got) != 2 {
		t.Errorf("gitAddWiki resolved an unmerged path; still unmerged: %v", got)
	}
	if err := gitCommit(repo, "x"); err == nil {
		t.Error("commit with unmerged paths must be refused")
	}
}

// TestPullRebase_AutostashNeedsHumanStillOk: the pull completed and only
// re-applying the autostash needs a person, so push and reindex still run.
func TestPullRebase_AutostashNeedsHumanStillOk(t *testing.T) {
	origin := newTeamOrigin(t, map[string]string{"README.md": "readme\n"})
	alice := cloneKB(t, origin, "alice")
	bob := cloneKB(t, origin, "bob")
	writeKBFile(t, alice, "README.md", "alice readme\n")
	commitAll(t, alice, "alice")
	gitRun(t, alice, "push", "-q", "origin", "HEAD:main")
	writeKBFile(t, bob, "README.md", "bob readme, uncommitted\n")
	ok, pulled, err := pullRebase(bob)
	if !ok || err != nil || !pulled {
		t.Fatalf("pull went through, only the autostash conflicts: ok=%v pulled=%v err=%v", ok, pulled, err)
	}
	if runCmd(bob, "git", "stash", "list") == "" {
		t.Error("the stash holding bob's edit must be kept")
	}
}

// TestPullRebase_LiteralPathspecs: a teammate's file named
// "decisions/*.md" must not act as a glob over every other conflict.
func TestPullRebase_LiteralPathspecs(t *testing.T) {
	origin := newTeamOrigin(t, map[string]string{"decisions/*.md": "star\n", "decisions/y.md": "y\n"})
	alice := cloneKB(t, origin, "alice")
	bob := cloneKB(t, origin, "bob")
	if err := os.Remove(filepath.Join(alice, "decisions", "*.md")); err != nil {
		t.Fatal(err)
	}
	writeKBFile(t, alice, "decisions/y.md", "y, alice\n")
	commitAll(t, alice, "alice")
	gitRun(t, alice, "push", "-q", "origin", "HEAD:main")
	writeKBFile(t, bob, "decisions/*.md", "star, bob\n")
	if err := os.Remove(filepath.Join(bob, "decisions", "y.md")); err != nil {
		t.Fatal(err)
	}
	commitAll(t, bob, "bob")
	if ok, _, err := pullRebase(bob); !ok || err != nil {
		t.Fatalf("pull: ok=%v err=%v", ok, err)
	}
	if got := readKB(t, bob, "decisions/*.md"); got != "star, bob\n" {
		t.Errorf("decisions/*.md = %q", got)
	}
	if got := readKB(t, bob, "decisions/y.md"); got != "y, alice\n" {
		t.Errorf("decisions/y.md = %q", got)
	}
}

// TestPullRebase_IgnoresGitEditorEnv: an exported GIT_EDITOR beats
// -c core.editor; rebase --continue must not open (or fail on) it.
func TestPullRebase_IgnoresGitEditorEnv(t *testing.T) {
	t.Setenv("GIT_EDITOR", "false")
	clone := setupCloneWithConflict(t, "wiki/_index.md")
	if ok, _, err := pullRebase(clone); !ok || err != nil {
		t.Fatalf("pullRebase with GIT_EDITOR=false: ok=%v err=%v", ok, err)
	}
}

// TestMergeFile_UnresolvedExitsWithoutErrorLine: git relays the driver's
// stderr, and the pull used to report "scribe: error: merge-file:
// conflict left for git" as git's reason.
func TestMergeFile_UnresolvedExitsWithoutErrorLine(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for name, s := range map[string]string{"o": "base\n", "a": "alice\n", "b": "bob\n"} {
		writeKBFile(t, dir, name, s)
	}
	cmd := exec.Command(exe, "merge-file", "--", filepath.Join(dir, "o"), filepath.Join(dir, "a"), filepath.Join(dir, "b"), "README.md") //nolint:noctx // test runs the CLI
	cmd.Env = append(os.Environ(), "SCRIBE_TEST_RUN_CLI=1")
	out, err := cmd.CombinedOutput()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
		t.Fatalf("want exit 1, got %v\n%s", err, out)
	}
	if strings.Contains(string(out), "error:") {
		t.Errorf("driver printed an error line git would relay:\n%s", out)
	}
}

// TestMergeDriver_OldBinaryFallsBackToGit: a scribe that predates
// merge-file passes [ -x ] but fails with a usage error; git's own merge
// must run instead of leaving %A untouched without markers.
func TestMergeDriver_OldBinaryFallsBackToGit(t *testing.T) {
	old := filepath.Join(t.TempDir(), "scribe")
	writeKBFile(t, filepath.Dir(old), "scribe", "#!/bin/sh\necho 'scribe: error: unexpected argument merge-file' >&2\nexit 80\n")
	if err := os.Chmod(old, 0o755); err != nil {
		t.Fatal(err)
	}
	repo := initTestGitRepo(t, "Tester")
	defer stubMergeDriverCommand(mergeDriverCommandFor(old))()
	if err := ensureMergeDriver(repo); err != nil {
		t.Fatal(err)
	}
	writeKBFile(t, repo, ".gitattributes", "*.txt merge=scribe\n")
	writeKBFile(t, repo, "clean.txt", "l1\nl2\nl3\nl4\nl5\n")
	writeKBFile(t, repo, "clash.txt", "base\n")
	commitAll(t, repo, "base")
	gitRun(t, repo, "checkout", "-q", "-b", "side")
	writeKBFile(t, repo, "clean.txt", "l1\nl2\nl3\nl4\nl5 side\n")
	writeKBFile(t, repo, "clash.txt", "side\n")
	commitAll(t, repo, "side")
	gitRun(t, repo, "checkout", "-q", "-")
	writeKBFile(t, repo, "clean.txt", "l1 main\nl2\nl3\nl4\nl5\n")
	writeKBFile(t, repo, "clash.txt", "main\n")
	commitAll(t, repo, "main")
	cmd := exec.Command("git", "merge", "side") //nolint:noctx // test fixture, expected to conflict
	cmd.Dir = repo
	_ = cmd.Run()
	if got := readKB(t, repo, "clean.txt"); got != "l1 main\nl2\nl3\nl4\nl5 side\n" {
		t.Errorf("clean merge through the fallback = %q", got)
	}
	if firstConflictMarkerLine([]byte(readKB(t, repo, "clash.txt"))) == 0 {
		t.Error("an old binary left clash.txt without markers")
	}

	// Registration skips the old binary for one that has merge-file.
	home := t.TempDir()
	t.Setenv("HOME", home)
	writeKBFile(t, home, ".local/bin/scribe", "#!/bin/sh\nexit 80\n")
	if err := os.Chmod(filepath.Join(home, ".local", "bin", "scribe"), 0o755); err != nil {
		t.Fatal(err)
	}
	stubbed := mergeDriverCommand
	mergeDriverCommand = defaultMergeDriverCommand
	defer func() { mergeDriverCommand = stubbed }()
	if got := mergeDriverCommand(); strings.Contains(got, home) {
		t.Errorf("registered a binary without merge-file: %s", got)
	}
}

// TestMergeDriver_OddBinaryPath: quotes, $, spaces and % in the path
// survive git's %-expansion and the shell.
func TestMergeDriver_OddBinaryPath(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "it's $HOME 100%P x")
	bin := filepath.Join(dir, "scribe")
	writeKBFile(t, dir, "scribe", "#!/bin/sh\nSCRIBE_TEST_RUN_CLI=1 exec "+shellQuote(exe)+" \"$@\"\n")
	if err := os.Chmod(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	repo := initTestGitRepo(t, "Tester")
	defer stubMergeDriverCommand(mergeDriverCommandFor(bin))()
	if err := ensureMergeDriver(repo); err != nil {
		t.Fatal(err)
	}
	writeKBFile(t, repo, ".gitattributes", "*.md merge=scribe\n")
	writeKBFile(t, repo, "decisions/x.md", "# X\n\nbase line\n")
	commitAll(t, repo, "base")
	gitRun(t, repo, "checkout", "-q", "-b", "side")
	writeKBFile(t, repo, "decisions/x.md", "# X\n\nside line\n")
	commitAll(t, repo, "side")
	gitRun(t, repo, "checkout", "-q", "-")
	writeKBFile(t, repo, "decisions/x.md", "# X\n\nmain line\n")
	commitAll(t, repo, "main")
	cmd := exec.Command("git", "merge", "side") //nolint:noctx // driver resolves it
	cmd.Dir = repo
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("merge through the driver at an odd path failed: %v\n%s", err, out)
	}
	got := readKB(t, repo, "decisions/x.md")
	if !strings.Contains(got, "main line") || !strings.Contains(got, "side line") {
		t.Errorf("driver did not merge:\n%s", got)
	}
}

// TestMergeFile_FailureExitsTwo: a read failure is not "conflict left";
// exit 1 would make the driver line keep %A untouched.
func TestMergeFile_FailureExitsTwo(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeKBFile(t, dir, "o", "base\n")
	writeKBFile(t, dir, "b", "bob\n")
	cmd := exec.Command(exe, "merge-file", "--", filepath.Join(dir, "o"), filepath.Join(dir, "missing"), filepath.Join(dir, "b"), "README.md") //nolint:noctx // test runs the CLI
	cmd.Env = append(os.Environ(), "SCRIBE_TEST_RUN_CLI=1")
	out, err := cmd.CombinedOutput()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 2 {
		t.Fatalf("want exit 2, got %v\n%s", err, out)
	}
}

// makeUnmerged leaves rel unmerged in the index (stages 1, 2 and 3).
func makeUnmerged(t *testing.T, repo, rel string) {
	t.Helper()
	var info strings.Builder
	for stage, s := range []string{"base\n", "ours\n", "theirs\n"} {
		cmd := exec.Command("git", "hash-object", "-w", "--stdin") //nolint:noctx // test fixture
		cmd.Dir = repo
		cmd.Stdin = strings.NewReader(s)
		sha, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&info, "100644 %s %d\t%s\n", strings.TrimSpace(string(sha)), stage+1, rel)
	}
	cmd := exec.Command("git", "update-index", "--index-info") //nolint:noctx // test fixture
	cmd.Dir = repo
	cmd.Stdin = strings.NewReader(info.String())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("update-index: %v\n%s", err, out)
	}
	writeKBFile(t, repo, rel, "<<<<<<< ours\nmine\n=======\nyours\n>>>>>>> theirs\n")
}

func TestUnmergedPathsCheck(t *testing.T) {
	repo := initTestGitRepo(t, "Tester")
	writeKBFile(t, repo, "a.md", "a\n")
	commitAll(t, repo, "a")
	if _, ok := unmergedPathsCheck(repo); ok {
		t.Error("row on a clean repo")
	}
	makeUnmerged(t, repo, "wiki/x y.md")
	idx := filepath.Join(repo, ".git", "index")
	before, _ := os.Stat(idx)
	row, ok := unmergedPathsCheck(repo)
	if !ok || row.Status != statusFail || row.Name != "unmerged-paths" || !strings.Contains(row.Detail, "wiki/x y.md") || !strings.Contains(row.Fix, "git add") {
		t.Errorf("unmerged row: ok=%v %+v", ok, row)
	}
	if after, _ := os.Stat(idx); !after.ModTime().Equal(before.ModTime()) {
		t.Error("doctor row wrote the index")
	}

	detached := initTestGitRepo(t, "Tester")
	writeKBFile(t, detached, "a.md", "a\n")
	commitAll(t, detached, "a")
	gitRun(t, detached, "checkout", "-q", "--detach")
	if row, ok := unmergedPathsCheck(detached); !ok || !strings.Contains(row.Detail, "detached") {
		t.Errorf("detached row: ok=%v %+v", ok, row)
	}
}

// TestCommitRun_UnmergedPathsFail: scribe commit must exit non-zero when
// unmerged paths keep it from staging, not report success.
func TestCommitRun_UnmergedPathsFail(t *testing.T) {
	root := commitTestKB(t)
	makeUnmerged(t, root, "wiki/conflicted.md")
	before := headSubject(t, root)
	if err := commitRun(root); err == nil || !strings.Contains(err.Error(), "unmerged") {
		t.Errorf("commit with unmerged paths: err=%v", err)
	}
	if headSubject(t, root) != before {
		t.Error("a commit was made")
	}
}
