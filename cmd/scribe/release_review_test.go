package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Tests for the release-review fixes: a failing git is not a detached
// HEAD, a detached HEAD runs sync without commits, worktree KBs pause,
// and .gitattributes keeps a user's own merge setting.

// breakGit makes every git command in repo fail with exit 128, the way
// dubious ownership or a corrupt HEAD does under cron.
func breakGit(t *testing.T, repo string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(repo, ".git", "HEAD"), []byte("garbage\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestHeadDetachedTellsGitFailureApart(t *testing.T) {
	repo := newUnpushedFixture(t)
	if d, err := headDetached(repo); d || err != nil {
		t.Fatalf("on a branch: detached=%v err=%v", d, err)
	}
	mustGit(t, repo, "switch", "-q", "--detach")
	if d, err := headDetached(repo); !d || err != nil {
		t.Fatalf("detached: detached=%v err=%v", d, err)
	}

	broken := newUnpushedFixture(t)
	breakGit(t, broken)
	if d, err := headDetached(broken); d || err == nil {
		t.Fatalf("broken git: detached=%v err=%v, want an error", d, err)
	}
	if got := gitStateBlock(broken); got != "" {
		t.Errorf("broken git blocks with %q; it must not pause on a wrong reason", got)
	}
	err := commitBlocked(broken)
	if err == nil || !strings.Contains(err.Error(), "git failed") || strings.Contains(err.Error(), "not on a branch") {
		t.Errorf("commitBlocked on a broken git = %v, want git's own error", err)
	}
	row, ok := unmergedPathsCheck(broken)
	if !ok || row.Status != statusWarn || strings.Contains(row.Detail, "detached") || !strings.Contains(row.Detail, "git cannot read HEAD") {
		t.Errorf("doctor row on a broken git: ok=%v %+v", ok, row)
	}
	s := &SyncCmd{}
	if s.pausedByGitState(broken, true) {
		t.Error("sync paused on a broken git")
	}
}

// On a detached HEAD (a KB checked out as a submodule, say) every phase
// runs and only the commits are skipped, with one log line.
func TestSyncOnDetachedHeadRunsWithoutCommitting(t *testing.T) {
	kb := newTeamKBWithRemote(t)
	runSyncIn(t, kb) // settle .gitattributes and the first digest
	mustGit(t, kb, "switch", "-q", "--detach")
	digest := filepath.Join(kb, "wiki", "_digest.md")
	_ = os.Remove(digest)
	before := gitSHA(kb)

	logs := captureSlog(t)
	runSyncIn(t, kb)
	if !fileExists(digest) {
		t.Error("digest phase did not run on a detached HEAD")
	}
	if gitSHA(kb) != before {
		t.Error("sync committed on a detached HEAD")
	}
	out := logs.String()
	if strings.Contains(out, "sync paused") {
		t.Errorf("detached HEAD paused sync:\n%s", out)
	}
	if n := strings.Count(out, "commits nothing until it is on a branch"); n != 1 {
		t.Errorf("want one detached-HEAD line, got %d:\n%s", n, out)
	}
}

// A solo KB on a branch commits as before and logs no pause.
func TestSyncSoloKBUnaffected(t *testing.T) {
	isolateEnv(t)
	tmp := t.TempDir()
	kb := filepath.Join(tmp, "solo")
	if err := os.MkdirAll(kb, 0o755); err != nil {
		t.Fatal(err)
	}
	scaffoldTeamKB(t, kb, "solo-kb", filepath.Join(tmp, "locks"))
	yml := readKBFile(t, kb, "scribe.yaml")
	solo := strings.Replace(yml, "team: true", "team: false", 1)
	if solo == yml {
		t.Fatal("fixture: team: true not found in scribe.yaml")
	}
	writeKBFile(t, kb, "scribe.yaml", solo)
	mustGit(t, kb, "init", "-q", "-b", "main")
	setIdentity(t, kb, "Solo")
	mustGit(t, kb, "config", "commit.gpgsign", "false")
	mustGit(t, kb, "add", "-A")
	mustGit(t, kb, "commit", "-q", "-m", "scaffold")
	writeKBFile(t, kb, "wiki/patterns/solo.md", "---\ntitle: \"Solo\"\ndomain: backend\n---\nbody\n")
	before := gitSHA(kb)

	logs := captureSlog(t)
	runSyncIn(t, kb)
	if gitSHA(kb) == before {
		t.Errorf("solo sync did not commit; status:\n%s", mustGit(t, kb, "status", "--porcelain"))
	}
	if out := logs.String(); strings.Contains(out, "sync paused") || strings.Contains(out, "not on a branch") {
		t.Errorf("solo KB logged a git-state line:\n%s", out)
	}
}

// A KB that is a linked worktree has a .git file, not a directory; its
// sync must still pause during the user's rebase.
func TestSyncPausesInWorktreeKB(t *testing.T) {
	kb := newTeamKBWithRemote(t)
	wt := filepath.Join(t.TempDir(), "wt")
	mustGit(t, kb, "worktree", "add", "-q", "-b", "wt", wt)
	if hasGit(wt) {
		t.Fatal("fixture: worktree has a .git directory")
	}
	setIdentity(t, wt, "Alice")
	const rel = "wiki/patterns/shared.md"
	writeKBFile(t, wt, rel, "---\ntitle: \"Shared\"\ndomain: backend\n---\nbase\n")
	mustGit(t, wt, "add", "-A")
	mustGit(t, wt, "commit", "-q", "-m", "base")
	mustGit(t, wt, "switch", "-q", "-c", "wt-side")
	writeKBFile(t, wt, rel, "---\ntitle: \"Shared\"\ndomain: backend\n---\nside\n")
	mustGit(t, wt, "commit", "-q", "-am", "side")
	mustGit(t, wt, "switch", "-q", "wt")
	writeKBFile(t, wt, rel, "---\ntitle: \"Shared\"\ndomain: backend\n---\nmain\n")
	mustGit(t, wt, "commit", "-q", "-am", "main")
	if _, err := runGit(wt, "rebase", "wt-side"); err == nil {
		t.Fatal("fixture: rebase did not conflict")
	}
	statusBefore := mustGit(t, wt, "status", "--porcelain")

	logs := captureSlog(t)
	runSyncIn(t, wt)
	if n := strings.Count(logs.String(), "sync paused"); n != 1 {
		t.Errorf("worktree KB: want one 'sync paused' line, got %d:\n%s", n, logs.String())
	}
	if got := mustGit(t, wt, "status", "--porcelain"); got != statusBefore {
		t.Errorf("sync changed the worktree mid-rebase:\n%s", got)
	}
}

func TestGitattributesKeepsUserMergeSetting(t *testing.T) {
	for _, userLine := range []string{"*.md   merge=union", "*.md -merge", "*.md\t!merge", "*.md merge"} {
		root := t.TempDir()
		writeKBFile(t, root, ".gitattributes", userLine+"\n")
		logs := captureSlog(t)
		if _, err := ensureGitattributes(root); err != nil {
			t.Fatal(err)
		}
		if _, err := ensureGitattributes(root); err != nil {
			t.Fatal(err)
		}
		got := readKBFile(t, root, ".gitattributes")
		if strings.Contains(got, "*.md merge=scribe") {
			t.Errorf("%q: merge=scribe added over the user's setting:\n%s", userLine, got)
		}
		if !strings.HasPrefix(got, userLine+"\n") {
			t.Errorf("%q: user's line changed:\n%s", userLine, got)
		}
		if n := strings.Count(logs.String(), "your choice is kept"); n != 1 {
			t.Errorf("%q: kept-setting log lines = %d, want 1", userLine, n)
		}
		for _, line := range gitattributesLines()[1:] {
			if !strings.Contains(got, line) {
				t.Errorf("%q: other line %q not added", userLine, line)
			}
		}
	}
}

func TestGitattributesIgnoresSpacing(t *testing.T) {
	root := t.TempDir()
	spaced := make([]string, 0, len(gitattributesLines()))
	for _, line := range gitattributesLines() {
		f := strings.Fields(line)
		spaced = append(spaced, "  "+f[0]+"\t\t"+strings.Join(f[1:], "   "))
	}
	writeKBFile(t, root, ".gitattributes", strings.Join(spaced, "\n")+"\n")
	wrote, err := ensureGitattributes(root)
	if err != nil || wrote {
		t.Fatalf("differently spaced lines were not recognized: wrote=%v err=%v\n%s", wrote, err, readKBFile(t, root, ".gitattributes"))
	}
}

// ensureTeamGitattributes stages a clean .gitattributes, but leaves one
// with the user's own uncommitted edits unstaged.
func TestEnsureTeamGitattributesLeavesUserEditsUnstaged(t *testing.T) {
	repo := newUnpushedFixture(t)
	writeKBFile(t, repo, ".gitattributes", "*.pdf binary\n")
	mustGit(t, repo, "add", ".gitattributes")
	mustGit(t, repo, "commit", "-q", "-m", "attrs")
	writeKBFile(t, repo, ".gitattributes", "*.pdf binary\n*.png binary\n") // the user's edit
	ensureTeamGitattributes(repo)
	if staged := strings.TrimSpace(mustGit(t, repo, "diff", "--cached", "--name-only")); staged != "" {
		t.Errorf("staged the user's edited .gitattributes: %q", staged)
	}
	if got := readKBFile(t, repo, ".gitattributes"); !strings.Contains(got, "*.md merge=scribe") || !strings.Contains(got, "*.png binary") {
		t.Errorf("lines not added or the user's edit lost:\n%s", got)
	}

	clean := newUnpushedFixture(t)
	ensureTeamGitattributes(clean)
	if staged := strings.TrimSpace(mustGit(t, clean, "diff", "--cached", "--name-only")); staged != ".gitattributes" {
		t.Errorf("clean .gitattributes not staged: %q", staged)
	}
}

// The interrupted-pull rebase row must not promise that sync aborts it
// when sync never pulls.
func TestRebaseRowWhenSyncDoesNotPull(t *testing.T) {
	clone := stoppedScribePull(t, deadPID(t), time.Now())
	writeKBFile(t, clone, "scribe.yaml", "sync:\n  always_pull_before_sync: false\n")
	row, ok := rebaseInProgressCheck(clone)
	if !ok || strings.Contains(row.Fix, "next sync") || !strings.Contains(row.Fix, "git rebase --abort") {
		t.Errorf("row with pull off: ok=%v %+v", ok, row)
	}
}

// After a failed pull, sync does not retry older unpushed commits (the
// retry would repeat the pull); after a good pull it does.
func TestSyncSkipsPushRetryAfterFailedPull(t *testing.T) {
	for _, failPull := range []bool{false, true} {
		kb := newTeamKBWithRemote(t)
		runSyncIn(t, kb) // commit .gitattributes and the digest now
		mustGit(t, kb, "commit", "-q", "--allow-empty", "-m", "left unpushed")
		if failPull {
			script := filepath.Join(t.TempDir(), "fake-upload-pack")
			if err := os.WriteFile(script, []byte("#!/bin/sh\necho 'fatal: remote down' >&2\nexit 128\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			mustGit(t, kb, "config", "remote.origin.uploadpack", script)
		}
		called := 0
		orig := pushPendingWorkFn
		pushPendingWorkFn = func(string) { called++ }
		s := &SyncCmd{Max: 3, Parallel: 1, Model: "sonnet", SessionsMax: 3, SessionSort: "score"}
		t.Setenv("SCRIBE_KB", kb)
		err := s.Run()
		pushPendingWorkFn = orig
		if err != nil {
			t.Fatal(err)
		}
		if failPull && called != 0 {
			t.Errorf("push retried after a failed pull (%d calls)", called)
		}
		if !failPull && called != 1 {
			t.Errorf("push not retried after a good pull (%d calls)", called)
		}
	}
}
