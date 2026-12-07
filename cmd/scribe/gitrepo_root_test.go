package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Issue #177: a KB checked out as a linked worktree or a submodule has a
// .git FILE ("gitdir: ..."), not a directory. The KB-root checks must
// still treat it as git: it pulls, pauses during a rebase and gets the
// merge driver. hasGit keeps reading both as "not its own repo", which
// project discovery relies on.

// kbLayout builds a KB checkout cloned from origin and returns its root.
type kbLayout struct {
	name  string
	build func(t *testing.T, origin string) string
}

var gitfileKBLayouts = []kbLayout{
	{"worktree", worktreeKB},
	{"submodule", submoduleKB},
}

// worktreeKB is a linked worktree of a clone of origin, tracking
// origin/main, the way a person keeps a second checkout of a team KB.
func worktreeKB(t *testing.T, origin string) string {
	t.Helper()
	clone := cloneKB(t, origin, "alice")
	wt := filepath.Join(t.TempDir(), "kb-wt")
	gitRun(t, clone, "worktree", "add", "-q", "--track", "-b", "kb-main", wt, "origin/main")
	return wt
}

// submoduleKB is origin added as a submodule of another repo, its .git a
// relative gitfile into the superproject's .git/modules.
func submoduleKB(t *testing.T, origin string) string {
	t.Helper()
	super := initTestGitRepo(t, "Super")
	gitRun(t, super, "-c", "protocol.file.allow=always", "submodule", "add", "-q", origin, "kb")
	kb := filepath.Join(super, "kb")
	gitRun(t, kb, "config", "user.name", "Sub")
	gitRun(t, kb, "config", "user.email", "sub@example.com")
	gitRun(t, kb, "config", "commit.gpgsign", "false")
	return kb
}

// gitfileKB builds the layout and checks the fixture really has a .git
// file, so a test can never pass against a plain clone.
func gitfileKB(t *testing.T, l kbLayout, origin string) string {
	t.Helper()
	kb := l.build(t, origin)
	fi, err := os.Lstat(filepath.Join(kb, ".git"))
	if err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("fixture: %s .git is not a regular file (%v)", l.name, err)
	}
	if hasGit(kb) {
		t.Fatalf("fixture: hasGit(%s) is true; it must keep meaning a .git directory", l.name)
	}
	return kb
}

func TestIsGitRepoRoot(t *testing.T) {
	origin := newTeamOrigin(t, map[string]string{"wiki/_index.md": "base\n"})
	main := cloneKB(t, origin, "main")
	if !isGitRepoRoot(main) {
		t.Error("main checkout (.git directory) must be a repo root")
	}
	for _, l := range gitfileKBLayouts {
		if kb := gitfileKB(t, l, origin); !isGitRepoRoot(kb) {
			t.Errorf("%s KB must be a repo root", l.name)
		}
	}
	if isGitRepoRoot(t.TempDir()) {
		t.Error("plain directory is not a repo root")
	}
	if isGitRepoRoot(filepath.Join(main, "wiki")) {
		t.Error("a subdirectory of a checkout is not a repo root")
	}

	gitfile := func(content string) string {
		dir := t.TempDir()
		writeKBFile(t, dir, ".git", content)
		return dir
	}
	target := t.TempDir()
	for _, tc := range []struct {
		name    string
		content string
		want    bool
	}{
		{"absolute gitdir", "gitdir: " + target + "\n", true},
		{"no trailing newline", "gitdir: " + target, true},
		{"gitdir that does not exist", "gitdir: " + filepath.Join(target, "missing") + "\n", false},
		{"empty gitdir", "gitdir:\n", false},
		{"not a gitfile", "hello\n", false},
		{"empty file", "", false},
	} {
		if got := isGitRepoRoot(gitfile(tc.content)); got != tc.want {
			t.Errorf("%s: isGitRepoRoot = %v, want %v", tc.name, got, tc.want)
		}
	}
	// A relative gitdir resolves against the checkout, as git does.
	parent := t.TempDir()
	if err := os.MkdirAll(filepath.Join(parent, "modules", "kb"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeKBFile(t, parent, "kb/.git", "gitdir: ../modules/kb\n")
	if !isGitRepoRoot(filepath.Join(parent, "kb")) {
		t.Error("relative gitdir must resolve against the checkout")
	}
}

// Before the fix pullRebase returned early, so a team KB in a worktree or
// submodule never pulled before sync.
func TestPullRebase_GitfileKBPulls(t *testing.T) {
	defer stubMergeDriverCommand("/opt/scribe merge-file %O %A %B %P")()
	for _, l := range gitfileKBLayouts {
		t.Run(l.name, func(t *testing.T) {
			origin := newTeamOrigin(t, map[string]string{"wiki/_index.md": "base\n"})
			kb := gitfileKB(t, l, origin)
			bob := cloneKB(t, origin, "bob")
			writeKBFile(t, bob, "wiki/bob.md", "bob\n")
			commitAll(t, bob, "bob")
			gitRun(t, bob, "push", "-q", "origin", "HEAD:main")

			ok, pulled, err := pullRebase(kb)
			if !ok || !pulled || err != nil {
				t.Fatalf("pullRebase: ok=%v pulled=%v err=%v", ok, pulled, err)
			}
			if got := readKB(t, kb, "wiki/bob.md"); got != "bob\n" {
				t.Errorf("pulled file = %q", got)
			}
			// pullRebase sets the merge driver before it pulls.
			if got := runCmd(kb, "git", "config", "--get", "merge.scribe.driver"); got != "/opt/scribe merge-file %O %A %B %P" {
				t.Errorf("merge.scribe.driver = %q", got)
			}
		})
	}
}

// stopRebaseIn leaves dir stopped in a conflicted rebase the user began.
func stopRebaseIn(t *testing.T, dir string) {
	t.Helper()
	const rel = "notes/x.md"
	writeKBFile(t, dir, rel, "base\n")
	commitAll(t, dir, "base")
	gitRun(t, dir, "checkout", "-q", "-b", "side")
	writeKBFile(t, dir, rel, "side\n")
	commitAll(t, dir, "side")
	gitRun(t, dir, "checkout", "-q", "-")
	writeKBFile(t, dir, rel, "main\n")
	commitAll(t, dir, "main")
	cmd := exec.Command("git", "-c", "commit.gpgsign=false", "rebase", "side") //nolint:noctx // test fixture, expected to conflict
	cmd.Dir = dir
	_ = cmd.Run()
	if !rebaseInProgress(dir) {
		t.Fatal("fixture: expected a stopped rebase")
	}
}

// The rebase pause: pull refuses (it returned nil, silently, before),
// commit stages nothing, and doctor shows the rebase and unmerged rows.
func TestRebasePause_GitfileKB(t *testing.T) {
	for _, l := range gitfileKBLayouts {
		t.Run(l.name, func(t *testing.T) {
			origin := newTeamOrigin(t, map[string]string{"wiki/_index.md": "base\n"})
			kb := gitfileKB(t, l, origin)
			stopRebaseIn(t, kb)

			if ok, _, err := pullRebase(kb); ok || err == nil || !strings.Contains(err.Error(), "rebase is already in progress") {
				t.Errorf("pull during the user's rebase: ok=%v err=%v", ok, err)
			}
			if !rebaseInProgress(kb) {
				t.Fatal("pullRebase touched the user's rebase")
			}
			if got := gitStateBlock(kb); !strings.Contains(got, "rebase is in progress") {
				t.Errorf("gitStateBlock = %q", got)
			}
			if row, ok := rebaseInProgressCheck(kb); !ok || row.Status != statusFail {
				t.Errorf("rebase-in-progress row: ok=%v %+v", ok, row)
			}
			if row, ok := unmergedPathsCheck(kb); !ok || !strings.Contains(row.Detail, "notes/x.md") {
				t.Errorf("unmerged-paths row: ok=%v %+v", ok, row)
			}
			names := map[string]bool{}
			for _, c := range gitStateChecks(kb, true) {
				names[c.Name] = true
			}
			for _, want := range []string{"merge-driver", "rebase-in-progress", "unmerged-paths"} {
				if !names[want] {
					t.Errorf("doctor git-state rows %v lack %q", names, want)
				}
			}
		})
	}
}

// Merge-driver setup, its doctor row, and the tracked-file probe the
// team trust layer uses.
func TestMergeDriverSetup_GitfileKB(t *testing.T) {
	defer stubMergeDriverCommand("/opt/scribe merge-file %O %A %B %P")()
	for _, l := range gitfileKBLayouts {
		t.Run(l.name, func(t *testing.T) {
			origin := newTeamOrigin(t, map[string]string{"wiki/_index.md": "base\n"})
			kb := gitfileKB(t, l, origin)
			if row, ok := mergeDriverCheck(kb, true); !ok || row.Status != statusWarn {
				t.Errorf("team KB without the driver: ok=%v %+v", ok, row)
			}
			if err := ensureMergeDriver(kb); err != nil {
				t.Fatal(err)
			}
			if got := runCmd(kb, "git", "config", "--get", "merge.scribe.driver"); got != "/opt/scribe merge-file %O %A %B %P" {
				t.Errorf("merge.scribe.driver = %q", got)
			}
			if _, err := ensureGitattributes(kb); err != nil {
				t.Fatal(err)
			}
			commitAll(t, kb, "attrs")
			if row, ok := mergeDriverCheck(kb, true); !ok || row.Status != statusOK {
				t.Errorf("configured: ok=%v %+v", ok, row)
			}
			if !repoFileTracked(kb, ".gitattributes") {
				t.Error("repoFileTracked must see the KB's index")
			}
		})
	}
}

// A relative gitdir must resolve the way git resolves it. Reached through a
// symlink (~/kb -> super/kb), "kb/../.git/modules/kb" cleaned lexically
// points beside the symlink, where nothing is.
func TestIsGitRepoRoot_RelativeGitdirThroughSymlink(t *testing.T) {
	origin := newTeamOrigin(t, map[string]string{"wiki/_index.md": "base\n"})
	kb := gitfileKB(t, kbLayout{"submodule", submoduleKB}, origin)
	link := filepath.Join(t.TempDir(), "kb-link")
	if err := os.Symlink(kb, link); err != nil {
		t.Fatal(err)
	}
	if !insideGitWorkTree(link) {
		t.Fatal("fixture: git does not see the symlinked submodule as a work tree")
	}
	if !isGitRepoRoot(link) {
		t.Error("symlinked submodule KB must be a repo root")
	}
	defer stubMergeDriverCommand("/opt/scribe merge-file %O %A %B %P")()
	if row, ok := mergeDriverCheck(link, true); !ok {
		t.Errorf("no merge-driver row through the symlink: %+v", row)
	}

	// git worktree add --relative-paths (git 2.48+) writes a relative
	// gitdir into a worktree too.
	clone := cloneKB(t, origin, "alice")
	wt := filepath.Join(t.TempDir(), "rel-wt")
	if out, err := runGit(clone, "worktree", "add", "-q", "--relative-paths", "-b", "rel", wt); err != nil {
		t.Logf("git without --relative-paths, skipping the worktree half: %s", out)
		return
	}
	if data, _ := os.ReadFile(filepath.Join(wt, ".git")); filepath.IsAbs(strings.TrimSpace(strings.TrimPrefix(string(data), "gitdir:"))) {
		t.Fatalf("fixture: worktree gitdir is not relative: %q", data)
	}
	// Nested deeper than wt, so a lexical clean of the relative gitdir
	// lands somewhere else.
	wtLink := filepath.Join(t.TempDir(), "a", "b", "wt-link")
	if err := os.MkdirAll(filepath.Dir(wtLink), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(wt, wtLink); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{wt, wtLink} {
		if !isGitRepoRoot(p) {
			t.Errorf("relative-path worktree %s must be a repo root", p)
		}
	}
}

// A submodule after git submodule update is on a detached HEAD. There is
// no branch to pull into, so pullRebase must not run git pull (it would
// fail and degrade every sync); it returns as for a KB without a remote.
func TestPullRebase_DetachedSubmoduleIsNoOp(t *testing.T) {
	defer stubMergeDriverCommand("/opt/scribe merge-file %O %A %B %P")()
	origin := newTeamOrigin(t, map[string]string{"wiki/_index.md": "base\n"})
	super := initTestGitRepo(t, "Super")
	gitRun(t, super, "-c", "protocol.file.allow=always", "submodule", "add", "-q", origin, "kb")
	commitAll(t, super, "add kb")
	fresh := filepath.Join(t.TempDir(), "super2")
	gitRun(t, t.TempDir(), "clone", "-q", super, fresh)
	gitRun(t, fresh, "-c", "protocol.file.allow=always", "submodule", "update", "-q", "--init")
	kb := filepath.Join(fresh, "kb")
	if !isGitRepoRoot(kb) || hasGit(kb) {
		t.Fatal("fixture: the submodule checkout should have a gitfile")
	}
	if d, err := headDetached(kb); err != nil || !d {
		t.Fatalf("fixture: submodule HEAD should be detached (detached=%v err=%v)", d, err)
	}

	bob := cloneKB(t, origin, "bob")
	writeKBFile(t, bob, "wiki/bob.md", "bob\n")
	commitAll(t, bob, "bob")
	gitRun(t, bob, "push", "-q", "origin", "HEAD:main")

	if got := runCmd(kb, "git", "config", "--get", "merge.scribe.driver"); got != "" {
		t.Fatalf("fixture: merge.scribe.driver already set: %q", got)
	}
	before := gitSHA(kb)
	if ok, pulled, err := pullRebase(kb); ok || pulled || err != nil {
		t.Errorf("detached submodule: pullRebase = (%v, %v, %v), want (false, false, nil)", ok, pulled, err)
	}
	// Still set, or doctor's merge-driver row would warn forever on a KB
	// that stays detached.
	if got := runCmd(kb, "git", "config", "--get", "merge.scribe.driver"); got != "/opt/scribe merge-file %O %A %B %P" {
		t.Errorf("merge.scribe.driver = %q after a detached pullRebase", got)
	}
	if gitSHA(kb) != before {
		t.Error("pullRebase moved a detached HEAD")
	}
	if got := gitStateBlock(kb); got != detachedHeadReason {
		t.Errorf("gitStateBlock = %q, want the detached-HEAD reason", got)
	}
}

// An ordinary KB (a .git directory) on a detached HEAD: sync skips the
// pull without marking it failed and logs the detached state once.
func TestSync_DetachedKBSkipsPullQuietly(t *testing.T) {
	kb := newTeamKBWithRemote(t)
	mustGit(t, kb, "checkout", "-q", "--detach")
	if ok, pulled, err := pullRebase(kb); ok || pulled || err != nil {
		t.Errorf("detached KB: pullRebase = (%v, %v, %v), want (false, false, nil)", ok, pulled, err)
	}
	logs := captureSlog(t)
	runSyncIn(t, kb)
	out := logs.String()
	if strings.Contains(out, "pull skipped") || strings.Contains(out, "not currently on a branch") {
		t.Errorf("sync tried to pull on a detached HEAD:\n%s", out)
	}
	if n := strings.Count(out, "sync runs, but commits nothing"); n != 1 {
		t.Errorf("want one detached-HEAD line, got %d:\n%s", n, out)
	}
}
