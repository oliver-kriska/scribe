package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// newTeamKBWithRemote scaffolds a committed team KB pushed to a bare
// remote, the shape every team member has.
func newTeamKBWithRemote(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	isolateEnv(t)
	tmp := t.TempDir()
	remote := filepath.Join(tmp, "remote.git")
	mustGit(t, tmp, "init", "--bare", "-b", "main", remote)
	kb := filepath.Join(tmp, "alice")
	if err := os.MkdirAll(kb, 0o755); err != nil {
		t.Fatal(err)
	}
	scaffoldTeamKB(t, kb, "alice-kb", filepath.Join(tmp, "locks"))
	mustGit(t, kb, "init", "-b", "main")
	setIdentity(t, kb, "Alice")
	mustGit(t, kb, "config", "commit.gpgsign", "false")
	mustGit(t, kb, "add", "-A")
	mustGit(t, kb, "commit", "-q", "-m", "scaffold")
	mustGit(t, kb, "remote", "add", "origin", remote)
	mustGit(t, kb, "push", "-q", "-u", "origin", "main")
	return kb
}

// While the user is in a conflicted rebase, sync writes no tracked file:
// the digest it used to regenerate dirtied the tree, and the user's
// git rebase --continue then failed until they discarded it. The run
// still leaves a run record saying why it paused.
func TestSyncPausesDuringUserRebase(t *testing.T) {
	kb := newTeamKBWithRemote(t)
	const rel = "wiki/patterns/shared.md"
	writeKBFile(t, kb, rel, "---\ntitle: \"Shared\"\ndomain: backend\n---\nbase\n")
	mustGit(t, kb, "add", "-A")
	mustGit(t, kb, "commit", "-q", "-m", "base")
	mustGit(t, kb, "push", "-q")
	mustGit(t, kb, "switch", "-q", "-c", "side")
	writeKBFile(t, kb, rel, "---\ntitle: \"Shared\"\ndomain: backend\n---\nside\n")
	mustGit(t, kb, "commit", "-q", "-am", "side")
	mustGit(t, kb, "switch", "-q", "main")
	writeKBFile(t, kb, rel, "---\ntitle: \"Shared\"\ndomain: backend\n---\nmain\n")
	mustGit(t, kb, "commit", "-q", "-am", "main")
	if out, err := runGit(kb, "rebase", "side"); err == nil {
		t.Fatalf("rebase did not conflict:\n%s", out)
	}
	if !rebaseInProgress(kb) {
		t.Fatal("fixture: no rebase in progress")
	}
	digest := filepath.Join(kb, "wiki", "_digest.md")
	digestBefore, _ := os.ReadFile(digest)
	statusBefore := mustGit(t, kb, "status", "--porcelain")

	logs := captureSlog(t)
	resetRunOutcome()
	t.Cleanup(resetRunOutcome)
	started := time.Now()
	runSyncIn(t, kb)
	writeRunRecord("sync", started, nil)

	if got := mustGit(t, kb, "status", "--porcelain"); got != statusBefore {
		t.Fatalf("sync changed the working tree mid-rebase:\nbefore:\n%s\nafter:\n%s", statusBefore, got)
	}
	if digestAfter, _ := os.ReadFile(digest); !bytes.Equal(digestAfter, digestBefore) {
		t.Fatal("sync rewrote wiki/_digest.md mid-rebase")
	}
	if n := strings.Count(logs.String(), "sync paused"); n != 1 {
		t.Errorf("want one 'sync paused' line, got %d:\n%s", n, logs.String())
	}
	runs, _ := filepath.Glob(filepath.Join(kb, "output", "runs", "*.jsonl"))
	var sb strings.Builder
	for _, f := range runs {
		b, _ := os.ReadFile(f)
		sb.Write(b)
	}
	record := sb.String()
	if !strings.Contains(record, "\"degraded\"") || !strings.Contains(record, "rebase is in progress") {
		t.Errorf("run record does not say why sync paused:\n%s", record)
	}

	// The user can finish the rebase without cleaning up after scribe.
	writeKBFile(t, kb, rel, "---\ntitle: \"Shared\"\ndomain: backend\n---\nmerged\n")
	mustGit(t, kb, "add", rel)
	if out, err := runGit(kb, "-c", "core.editor=true", "rebase", "--continue"); err != nil {
		t.Fatalf("git rebase --continue after a paused sync: %v\n%s", err, out)
	}
}

// A detached HEAD and a merge in progress pause sync the same way.
func TestGitStateBlock(t *testing.T) {
	repo := newUnpushedFixture(t)
	if got := gitStateBlock(repo); got != "" {
		t.Fatalf("clean repo: %q, want empty", got)
	}
	mustGit(t, repo, "switch", "-q", "--detach")
	if got := gitStateBlock(repo); !strings.Contains(got, "HEAD is not on a branch") {
		t.Fatalf("detached HEAD: %q", got)
	}
}

// A team KB made before the merge driver existed gets its .gitattributes
// lines from sync, committed, with no scribe init.
func TestTeamSyncAddsGitattributes(t *testing.T) {
	kb := newTeamKBWithRemote(t)
	if fileExists(filepath.Join(kb, ".gitattributes")) {
		t.Fatal("fixture already has .gitattributes")
	}
	runSyncIn(t, kb)
	if tracked := mustGit(t, kb, "ls-files", "--", ".gitattributes"); strings.TrimSpace(tracked) == "" {
		t.Fatalf(".gitattributes not committed; status:\n%s", mustGit(t, kb, "status", "--porcelain"))
	}
	attrs := readKBFile(t, kb, ".gitattributes")
	for _, line := range gitattributesLines() {
		if !strings.Contains(attrs, line+"\n") {
			t.Errorf(".gitattributes lacks %q:\n%s", line, attrs)
		}
	}
	if ck, ok := mergeDriverCheck(kb, true); !ok || ck.Status != statusOK {
		t.Errorf("merge-driver row after sync: %+v", ck)
	}
	// Idempotent: a second sync leaves it alone.
	before := attrs
	runSyncIn(t, kb)
	if after := readKBFile(t, kb, ".gitattributes"); after != before {
		t.Errorf("second sync changed .gitattributes:\n%s", after)
	}
}

// Doctor's merge-driver fix never sends anyone to scribe init, which also
// rewrites the global agent handshake files.
func TestMergeDriverFixAvoidsInit(t *testing.T) {
	repo := newUnpushedFixture(t)
	for _, team := range []bool{true, false} {
		if !team {
			writeKBFile(t, repo, ".gitattributes", "*.md merge=scribe\n")
		}
		ck, ok := mergeDriverCheck(repo, team)
		if !ok {
			t.Fatalf("team=%v: no merge-driver row", team)
		}
		if strings.Contains(ck.Fix, "scribe init") || ck.Fix == "" {
			t.Errorf("team=%v: fix %q", team, ck.Fix)
		}
	}
}
