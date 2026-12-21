package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// newUnpushedFixture builds a bare remote and a clone tracking origin/main.
func newUnpushedFixture(t *testing.T) string {
	t.Helper()
	tmp := t.TempDir()
	remote := filepath.Join(tmp, "remote.git")
	mustGit(t, tmp, "init", "--bare", "-b", "main", remote)
	clone := filepath.Join(tmp, "clone")
	mustGit(t, tmp, "init", "-b", "main", clone)
	setIdentity(t, clone, "Alice")
	mustGit(t, clone, "config", "commit.gpgsign", "false")
	mustGit(t, clone, "commit", "-q", "--allow-empty", "-m", "base")
	mustGit(t, clone, "remote", "add", "origin", remote)
	mustGit(t, clone, "push", "-q", "-u", "origin", "main")
	return clone
}

func commitAt(t *testing.T, repo string, when time.Time) {
	t.Helper()
	mustGit(t, repo, "commit", "-q", "--allow-empty", "-m", "local", "--date="+when.Format(time.RFC3339))
}

func TestUnpushedWork(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name         string
		setup        func(t *testing.T, repo string)
		wantUpstream bool
		wantCount    int
		wantStuck    bool
		wantProblem  string
	}{
		{"no remote", func(t *testing.T, repo string) {
			mustGit(t, repo, "remote", "remove", "origin")
			commitAt(t, repo, now.Add(-48*time.Hour))
		}, false, 0, false, ""},
		// Every bare git push fails here, so it is not "nothing to push".
		{"remote but no upstream", func(t *testing.T, repo string) {
			mustGit(t, repo, "branch", "--unset-upstream")
			commitAt(t, repo, now.Add(-48*time.Hour))
		}, true, 0, false, "has no upstream"},
		// A pruned upstream ref used to make git log fail, read as 0: [ok].
		{"upstream ref missing", func(t *testing.T, repo string) {
			mustGit(t, repo, "update-ref", "-d", "refs/remotes/origin/main")
			commitAt(t, repo, now.Add(-48*time.Hour))
		}, true, 0, false, "origin/main of main does not exist"},
		// A bare git push works here, so measure against origin/main.
		{"no upstream, push.autoSetupRemote", func(t *testing.T, repo string) {
			mustGit(t, repo, "branch", "--unset-upstream")
			mustGit(t, repo, "config", "push.autoSetupRemote", "true")
			commitAt(t, repo, now.Add(-48*time.Hour))
		}, true, 1, true, ""},
		// Before the first push there is no origin/<branch>: every commit
		// no origin ref holds is unpushed.
		{"no upstream, push.default=current, branch not on remote", func(t *testing.T, repo string) {
			mustGit(t, repo, "config", "push.default", "current")
			mustGit(t, repo, "checkout", "-q", "-b", "feature")
			commitAt(t, repo, now.Add(-48*time.Hour))
		}, true, 1, true, ""},
		{"zero ahead", func(*testing.T, string) {}, true, 0, false, ""},
		{"ahead and young", func(t *testing.T, repo string) {
			commitAt(t, repo, now.Add(-time.Hour))
		}, true, 1, false, ""},
		{"ahead and old", func(t *testing.T, repo string) {
			commitAt(t, repo, now.Add(-7*time.Hour)) // oldest decides
			commitAt(t, repo, now.Add(-time.Minute))
		}, true, 2, true, ""},
		{"ahead and old, rebase left in progress", func(t *testing.T, repo string) {
			leaveRebaseInProgress(t, repo, now.Add(-7*time.Hour))
		}, true, 1, true, ""},
		{"other branch ahead and old, current branch clean", func(t *testing.T, repo string) {
			mustGit(t, repo, "checkout", "-q", "-b", "scratch")
			mustGit(t, repo, "branch", "-q", "--set-upstream-to=origin/main")
			commitAt(t, repo, now.Add(-7*time.Hour))
			mustGit(t, repo, "checkout", "-q", "main")
		}, true, 0, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := newUnpushedFixture(t)
			tc.setup(t, repo)
			got, ok := unpushedWork(repo, now)
			if ok != tc.wantUpstream || got.Count != tc.wantCount || got.stuck() != tc.wantStuck {
				t.Fatalf("got %+v ok=%v stuck=%v; want ok=%v count=%d stuck=%v",
					got, ok, got.stuck(), tc.wantUpstream, tc.wantCount, tc.wantStuck)
			}
			if (tc.wantProblem == "") != (got.Problem == "") || !strings.Contains(got.Problem, tc.wantProblem) || (got.Problem != "" && got.Fix == "") {
				t.Fatalf("problem = %q (fix %q), want one containing %q", got.Problem, got.Fix, tc.wantProblem)
			}
		})
	}
}

// log.showSignature=true made git log print gpg output among the %at
// timestamps, and its digit-only words ("04", "2026") counted as commits
// from 1970. A fake gpg.program verifies a hand-built signed commit, so no
// key or gpg install is needed.
func TestUnpushedWorkIgnoresShowSignature(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake gpg.program is a shell script")
	}
	repo := newUnpushedFixture(t)
	gpg := filepath.Join(t.TempDir(), "fakegpg")
	script := "#!/bin/sh\n" +
		"echo 'gpg: Signature made Fri 04 Dec 2026 12:00:00 CET' >&2\n" +
		"echo 'gpg:                using RSA key 1234567890' >&2\n" +
		"echo '[GNUPG:] GOODSIG 1234567890 Alice'\n"
	if err := os.WriteFile(gpg, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	const authored = 1700000000
	obj := fmt.Sprintf("tree %s\nparent %s\nauthor Alice <alice@test.local> %d +0000\ncommitter Alice <alice@test.local> %d +0000\n"+
		"gpgsig -----BEGIN PGP SIGNATURE-----\n \n fake\n -----END PGP SIGNATURE-----\n\nsigned\n",
		strings.TrimSpace(mustGit(t, repo, "rev-parse", "HEAD^{tree}")), strings.TrimSpace(mustGit(t, repo, "rev-parse", "HEAD")), authored, authored)
	objPath := filepath.Join(t.TempDir(), "commit")
	if err := os.WriteFile(objPath, []byte(obj), 0o600); err != nil {
		t.Fatal(err)
	}
	sha := strings.TrimSpace(mustGit(t, repo, "hash-object", "-t", "commit", "-w", objPath))
	mustGit(t, repo, "update-ref", "refs/heads/main", sha)
	mustGit(t, repo, "config", "log.showSignature", "true")
	mustGit(t, repo, "config", "gpg.program", gpg)
	if out := mustGit(t, repo, "log", "-1"); !strings.Contains(out, "Signature made") {
		t.Fatalf("fixture: git log does not show the fake signature:\n%s", out)
	}

	got, ok := unpushedWork(repo, time.Unix(authored, 0).Add(time.Hour))
	if !ok || got.Problem != "" || got.Count != 1 || got.Oldest.Unix() != authored {
		t.Fatalf("got %+v ok=%v; want 1 commit authored at %d", got, ok, authored)
	}
}

// leaveRebaseInProgress makes a local commit at when that conflicts with a
// teammate's pushed commit, then pulls with --rebase and leaves the conflict.
func leaveRebaseInProgress(t *testing.T, repo string, when time.Time) {
	t.Helper()
	remote := strings.TrimSpace(mustGit(t, repo, "remote", "get-url", "origin"))
	mate := filepath.Join(t.TempDir(), "mate")
	mustGit(t, filepath.Dir(mate), "clone", "-q", remote, mate)
	setIdentity(t, mate, "Bob")
	mustGit(t, mate, "config", "commit.gpgsign", "false")
	writeKBFile(t, mate, "a.md", "bob\n")
	mustGit(t, mate, "add", "a.md")
	mustGit(t, mate, "commit", "-q", "-m", "bob")
	mustGit(t, mate, "push", "-q")

	writeKBFile(t, repo, "a.md", "alice\n")
	mustGit(t, repo, "add", "a.md")
	mustGit(t, repo, "commit", "-q", "-m", "alice", "--date="+when.Format(time.RFC3339))
	if out, err := runGit(repo, "-c", "commit.gpgsign=false", "pull", "-q", "--rebase"); err == nil {
		t.Fatalf("pull --rebase did not stop on the conflict:\n%s", out)
	}
	if strings.TrimSpace(runCmd(repo, "git", "symbolic-ref", "-q", "HEAD")) != "" {
		t.Fatal("HEAD is not detached; the fixture does not model a rebase in progress")
	}
}

// writeSyncRun records a finished sync run at ts, as writeRunRecord does.
// It replaces that day's file, so the last call for a day decides.
func writeSyncRun(t *testing.T, root string, ts time.Time, args ...string) {
	t.Helper()
	argv, err := json.Marshal(append([]string{"sync"}, args...))
	if err != nil {
		t.Fatal(err)
	}
	line := `{"command":"sync","status":"degraded","timestamp":"` + ts.UTC().Format(time.RFC3339) + `","args":` + string(argv) + "}\n"
	writeKBFile(t, root, "output/runs/"+ts.UTC().Format("2006-01-02")+".jsonl", line)
}

func TestCheckUnpushedWorkRow(t *testing.T) {
	now := time.Now()
	repo := newUnpushedFixture(t)
	if rows := checkUnpushedWork(repo, now, false); len(rows) != 1 || rows[0].Status != statusOK || rows[0].Name != "unpushed-work" {
		t.Fatalf("clean clone: got %+v, want one ok unpushed-work row", rows)
	}
	commitAt(t, repo, now.Add(-16*time.Hour))
	// Woke from sleep: no sync has tried since the commit turned 6h old.
	writeSyncRun(t, repo, now.Add(-15*time.Hour))
	if rows := checkUnpushedWork(repo, now, false); len(rows) != 1 || rows[0].Status != statusWarn {
		t.Fatalf("no sync since it turned stuck: got %+v, want one warn row", rows)
	}
	// Sync modes that end before the push are not push attempts.
	for _, flag := range []string{"--dry-run", "--reindex", "--discover", "--changed=proj"} {
		writeSyncRun(t, repo, now.Add(-time.Hour), flag)
		if rows := checkUnpushedWork(repo, now, false); len(rows) != 1 || rows[0].Status != statusWarn {
			t.Fatalf("only a sync %s since it turned stuck: got %+v, want one warn row", flag, rows)
		}
	}
	// A sync ran after that and still could not push: stuck for real.
	writeSyncRun(t, repo, now.Add(-time.Hour), "--sessions")
	rows := checkUnpushedWork(repo, now, false)
	if len(rows) != 1 || rows[0].Status != statusFail || !strings.Contains(rows[0].Detail, "1 commit") {
		t.Fatalf("stuck clone: got %+v, want one FAIL row naming 1 commit", rows)
	}
	// Pull-before-sync off (offline/air-gapped): sync does not retry, so
	// old commits are expected and the row stays a warn.
	if rows := checkUnpushedWork(repo, now, true); len(rows) != 1 || rows[0].Status != statusWarn || !strings.Contains(rows[0].Detail, "does not retry old pushes") {
		t.Fatalf("keep-local clone: got %+v, want one warn row saying sync does not retry old pushes", rows)
	}
	mustGit(t, repo, "branch", "--unset-upstream")
	if rows := checkUnpushedWork(repo, now, false); len(rows) != 1 || rows[0].Status != statusWarn || !strings.Contains(rows[0].Fix, "git push -u origin main") {
		t.Fatalf("remote but no upstream: got %+v, want one warn row with a push -u fix", rows)
	}
	mustGit(t, repo, "remote", "remove", "origin")
	if rows := checkUnpushedWork(repo, now, false); len(rows) != 0 {
		t.Fatalf("no remote: got %+v, want no row", rows)
	}
}

// A commit made while offline was never pushed by later syncs: sync only
// pushed right after a new commit.
func TestPushPendingWork(t *testing.T) {
	now := time.Now()
	repo := newUnpushedFixture(t)
	commitAt(t, repo, now.Add(-7*time.Hour))
	pushPendingWork(repo)
	if u, ok := unpushedWork(repo, now); !ok || u.Count != 0 {
		t.Fatalf("after pushPendingWork: got %+v ok=%v, want nothing unpushed", u, ok)
	}
	local := strings.TrimSpace(mustGit(t, repo, "rev-parse", "HEAD"))
	remote := strings.TrimSpace(mustGit(t, repo, "rev-parse", "refs/remotes/origin/main"))
	if local != remote {
		t.Fatalf("origin/main = %s, want %s", remote, local)
	}

	// A rebase someone stopped in is left alone.
	repo = newUnpushedFixture(t)
	leaveRebaseInProgress(t, repo, now.Add(-7*time.Hour))
	before := strings.TrimSpace(mustGit(t, repo, "rev-parse", "refs/remotes/origin/main"))
	pushPendingWork(repo)
	if u, _ := unpushedWork(repo, now); u.Count != 1 || !rebaseInProgress(repo) {
		t.Fatalf("mid-rebase: got %+v rebase=%v, want the commit untouched and the rebase still in progress", u, rebaseInProgress(repo))
	}
	if after := strings.TrimSpace(mustGit(t, repo, "rev-parse", "refs/remotes/origin/main")); after != before {
		t.Fatalf("mid-rebase: origin/main moved %s -> %s", before, after)
	}
}

func TestReportUnpushedWorkNotifiesOnlyWhenStuck(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	sent := 0
	orig := notifyDesktop
	t.Cleanup(func() { notifyDesktop = orig })
	notifyDesktop = func(string) error { sent++; return nil }

	now := time.Now()
	repo := newUnpushedFixture(t)
	commitAt(t, repo, now.Add(-time.Hour))
	reportUnpushedWork(repo, now, false)
	if sent != 0 {
		t.Fatalf("young commit: sent %d notifications, want 0", sent)
	}
	commitAt(t, repo, now.Add(-7*time.Hour))
	reportUnpushedWork(repo, now, true)
	if sent != 0 {
		t.Fatalf("old commit kept local on purpose: sent %d notifications, want 0", sent)
	}
	reportUnpushedWork(repo, now, false)
	if sent != 1 {
		t.Fatalf("old commit: sent %d notifications, want 1", sent)
	}
}

// forceGitMode makes the bounded git commands run as in an interactive
// (true) or a scheduled (false) scribe.
func forceGitMode(t *testing.T, interactive bool) {
	t.Helper()
	orig := stdinIsTerminal
	t.Cleanup(func() { stdinIsTerminal = orig })
	stdinIsTerminal = func() bool { return interactive }
}

// killPIDFileOnCleanup kills the process whose pid a hook wrote to path,
// so a test leaves nothing running, and fails the test when there is no
// pid to kill or the process outlives the kill.
func killPIDFileOnCleanup(t *testing.T, path string) {
	t.Helper()
	t.Cleanup(func() {
		b, err := os.ReadFile(path)
		var pid int
		if err == nil {
			_, err = fmt.Sscanf(string(b), "%d", &pid)
		}
		if err != nil || pid <= 0 {
			t.Errorf("hook pid file %s: %q, %v; want a pid to clean up", path, b, err)
			return
		}
		_ = syscall.Kill(pid, syscall.SIGKILL)
		for deadline := time.Now().Add(2 * time.Second); processAlive(pid); {
			if time.Now().After(deadline) {
				t.Errorf("hook process %d still running after SIGKILL", pid)
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	})
}

// A push that hangs (dead VPN, captive portal) held the sync lock with no
// end. A pre-push hook that sleeps stands in for the network; the kill
// takes the hook's sleep with it (process group), so nothing outlives the
// test and the call returns right at the timeout.
func TestRunGitPushTimesOut(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("hook is a shell script")
	}
	repo := newUnpushedFixture(t)
	commitAt(t, repo, time.Now())
	hooks := t.TempDir()
	if err := os.WriteFile(filepath.Join(hooks, "pre-push"), []byte("#!/bin/sh\nsleep 5\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	mustGit(t, repo, "config", "core.hooksPath", hooks)
	t.Setenv("SCRIBE_GIT_TIMEOUT", "300ms")
	forceGitMode(t, false)

	start := time.Now()
	_, err := runGitPush(repo)
	if err == nil || !strings.Contains(err.Error(), "timed out after 300ms") || !strings.Contains(err.Error(), "SCRIBE_GIT_TIMEOUT") {
		t.Fatalf("runGitPush = %v, want a timeout error naming SCRIBE_GIT_TIMEOUT", err)
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("runGitPush took %s; the group kill did not stop the hook", took)
	}
}

// A push that succeeded while a child it started (here a hook's
// background job) still holds the output pipe ends in exec.ErrWaitDelay;
// git exited 0, so the push succeeded.
func TestRunGitPushSucceedsDespiteHeldPipe(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("hook is a shell script")
	}
	repo := newUnpushedFixture(t)
	commitAt(t, repo, time.Now())
	hooks := t.TempDir()
	pidFile := filepath.Join(t.TempDir(), "pid")
	if err := os.WriteFile(filepath.Join(hooks, "pre-push"), []byte("#!/bin/sh\nsleep 2 &\necho $! > '"+pidFile+"'\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	killPIDFileOnCleanup(t, pidFile)
	mustGit(t, repo, "config", "core.hooksPath", hooks)
	orig := gitWaitDelay
	t.Cleanup(func() { gitWaitDelay = orig })
	gitWaitDelay = 100 * time.Millisecond

	if out, err := runGitPush(repo); err != nil {
		t.Fatalf("runGitPush = %v (%s), want success", err, out)
	}
	if u, ok := unpushedWork(repo, time.Now()); !ok || u.Count != 0 {
		t.Fatalf("after the push: got %+v ok=%v, want nothing unpushed", u, ok)
	}
}

// Interactively git stays in scribe's process group (Ctrl-C and prompts
// reach it) and the timeout kills git alone; WaitDelay stops waiting
// for the hook that still holds the output.
func TestRunGitPushTimesOutInteractive(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("hook is a shell script")
	}
	repo := newUnpushedFixture(t)
	commitAt(t, repo, time.Now())
	hooks := t.TempDir()
	pidFile := filepath.Join(t.TempDir(), "pid")
	if err := os.WriteFile(filepath.Join(hooks, "pre-push"), []byte("#!/bin/sh\necho $$ > '"+pidFile+"'\nexec sleep 5\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	killPIDFileOnCleanup(t, pidFile)
	mustGit(t, repo, "config", "core.hooksPath", hooks)
	t.Setenv("SCRIBE_GIT_TIMEOUT", "300ms")
	forceGitMode(t, true)
	orig := gitWaitDelay
	t.Cleanup(func() { gitWaitDelay = orig })
	gitWaitDelay = 200 * time.Millisecond

	start := time.Now()
	_, err := runGitPush(repo)
	if err == nil || !strings.Contains(err.Error(), "timed out after 300ms") {
		t.Fatalf("runGitPush = %v, want a timeout error", err)
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("runGitPush took %s; the timeout did not bound it", took)
	}
}

// The two modes build different commands: scheduled runs get their own
// process group and no credential prompts, keeping a user's ssh command.
func TestGitNetCommandModes(t *testing.T) {
	repo := newUnpushedFixture(t)
	t.Setenv("GIT_SSH_COMMAND", "")
	t.Setenv("GIT_SSH", "")
	envHas := func(cmd *exec.Cmd, kv string) bool {
		return slices.Contains(cmd.Env, kv)
	}

	forceGitMode(t, true)
	g := startGitNet()
	cmd := g.command(repo, nil, "push")
	g.finish()
	if cmd.SysProcAttr != nil || cmd.Env != nil || g.scheduled {
		t.Errorf("interactive: SysProcAttr %+v, Env %v; want git in scribe's group with the inherited env", cmd.SysProcAttr, cmd.Env)
	}

	forceGitMode(t, false)
	g = startGitNet()
	cmd = g.command(repo, nil, "push")
	g.finish()
	if cmd.SysProcAttr == nil || !cmd.SysProcAttr.Setpgid || !envHas(cmd, "GIT_TERMINAL_PROMPT=0") || !envHas(cmd, "GIT_SSH_COMMAND=ssh -o BatchMode=yes") {
		t.Errorf("scheduled: SysProcAttr %+v, Env tail %v; want its own group, no prompts, batch ssh", cmd.SysProcAttr, cmd.Env[max(0, len(cmd.Env)-3):])
	}

	mustGit(t, repo, "config", "core.sshCommand", "ssh -i /k")
	g = startGitNet()
	cmd = g.command(repo, nil, "push")
	g.finish()
	if !envHas(cmd, "GIT_TERMINAL_PROMPT=0") || envHas(cmd, "GIT_SSH_COMMAND=ssh -o BatchMode=yes") {
		t.Errorf("scheduled with core.sshCommand: Env tail %v; want the user's ssh command kept", cmd.Env[max(0, len(cmd.Env)-3):])
	}
	mustGit(t, repo, "config", "--unset", "core.sshCommand")
	t.Setenv("GIT_SSH_COMMAND", "ssh -i /other")
	g = startGitNet()
	cmd = g.command(repo, nil, "push")
	g.finish()
	if envHas(cmd, "GIT_SSH_COMMAND=ssh -o BatchMode=yes") {
		t.Error("scheduled with GIT_SSH_COMMAND set: overridden")
	}
}

// A signal scribe inherited as ignored (nohup, a background job of a
// non-interactive shell) stays ignored: Notify would turn it back on.
func TestGitNetKeepsIgnoredSignalsIgnored(t *testing.T) {
	wasIgnored := signal.Ignored(syscall.SIGHUP)
	t.Cleanup(func() {
		if wasIgnored {
			signal.Ignore(syscall.SIGHUP)
		} else {
			signal.Reset(syscall.SIGHUP)
		}
	})
	signal.Ignore(syscall.SIGHUP)
	forceGitMode(t, false)

	g := startGitNet()
	ignored := signal.Ignored(syscall.SIGHUP)
	g.finish()
	if !ignored {
		t.Fatal("startGitNet re-enabled the ignored SIGHUP")
	}
	if !signal.Ignored(syscall.SIGHUP) {
		t.Fatal("SIGHUP no longer ignored after the command")
	}
}

func TestGitNetworkTimeoutEnv(t *testing.T) {
	for _, tc := range []struct {
		env  string
		want time.Duration
	}{
		{"", defaultGitNetworkTimeout},
		{"15m", 15 * time.Minute},
		{" 15m\n", 15 * time.Minute},
		{"bogus", defaultGitNetworkTimeout},
		{"-1s", defaultGitNetworkTimeout},
		{"0", defaultGitNetworkTimeout},
	} {
		t.Setenv("SCRIBE_GIT_TIMEOUT", tc.env)
		if got := gitNetworkTimeout(); got != tc.want {
			t.Errorf("SCRIBE_GIT_TIMEOUT=%q: got %s, want %s", tc.env, got, tc.want)
		}
	}
}

// always_pull_before_sync lives in the shared scribe.yaml, so on a team
// KB one member turning it off must not silence everyone's alert.
func TestUnpushedKeptLocal(t *testing.T) {
	off, on := false, true
	root := t.TempDir()
	for _, tc := range []struct {
		name string
		cfg  *ScribeConfig
		want bool
	}{
		{"default", &ScribeConfig{}, false},
		{"solo, pull on", &ScribeConfig{Sync: SyncConfig{AlwaysPullBeforeSync: &on}}, false},
		{"solo, pull off", &ScribeConfig{Sync: SyncConfig{AlwaysPullBeforeSync: &off}}, true},
		{"team, pull off", &ScribeConfig{Team: true, Sync: SyncConfig{AlwaysPullBeforeSync: &off}}, false},
	} {
		if got := unpushedKeptLocal(root, tc.cfg); got != tc.want {
			t.Errorf("%s: unpushedKeptLocal = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// The retry's push can be rejected and pull teammates' commits first.
// Those arrived after this run indexed, so they get the post-pull
// handling: here, the subscription line for a matching article.
func TestPushPendingAndCatchUpHandlesPulledCommits(t *testing.T) {
	t.Setenv("SCRIBE_SKIP_REINDEX", "1")
	now := time.Now()
	repo := newUnpushedFixture(t)
	commitAt(t, repo, now.Add(-7*time.Hour))
	remote := strings.TrimSpace(mustGit(t, repo, "remote", "get-url", "origin"))
	mate := filepath.Join(t.TempDir(), "mate")
	mustGit(t, filepath.Dir(mate), "clone", "-q", remote, mate)
	setIdentity(t, mate, "Bob")
	mustGit(t, mate, "config", "commit.gpgsign", "false")
	writeKBFile(t, mate, "wiki/patterns/ratelimit.md", "---\ntitle: \"Token bucket\"\ndomain: backend\n---\nbody\n")
	mustGit(t, mate, "add", ".")
	mustGit(t, mate, "commit", "-q", "-m", "bob article")
	mustGit(t, mate, "push", "-q")
	logs := captureSlog(t)

	cfg := &ScribeConfig{Subscriptions: SubscriptionsConfig{Domains: []string{"backend"}}}
	(&SyncCmd{}).pushPendingAndCatchUp(repo, cfg)

	if u, ok := unpushedWork(repo, now); !ok || u.Count != 0 {
		t.Fatalf("after the retry: got %+v ok=%v, want everything pushed", u, ok)
	}
	if got := logs.String(); !strings.Contains(got, "pulled new commits from remote first") || !strings.Contains(got, "subscribed: Token bucket") {
		t.Errorf("pulled commits were not handled after the push:\n%s", got)
	}
}

// When sync retries the push of older commits: not on --dry-run or
// --discover (they end before it), not after commitPhase already pushed,
// not with pull-before-sync off; a plain sync does.
func TestSyncRunPushPendingWorkGate(t *testing.T) {
	isolateEnv(t)
	tmp := t.TempDir()
	remote := filepath.Join(tmp, "remote.git")
	mustGit(t, tmp, "init", "--bare", "-b", "main", remote)
	kb := filepath.Join(tmp, "kb")
	if err := os.MkdirAll(kb, 0o755); err != nil {
		t.Fatal(err)
	}
	scaffoldTeamKB(t, kb, "kb", filepath.Join(tmp, "locks"))
	// Solo: a team KB commits its regenerated digest on every sync.
	if solo := strings.Replace(readKBFile(t, kb, "scribe.yaml"), "\nteam: true\n", "\nteam: false\n", 1); !strings.Contains(solo, "team: false") {
		t.Fatal("team: line not found in the rendered scribe.yaml")
	} else {
		writeKBFile(t, kb, "scribe.yaml", solo)
	}
	mustGit(t, kb, "init", "-b", "main")
	setIdentity(t, kb, "Alice")
	mustGit(t, kb, "add", "-A")
	mustGit(t, kb, "commit", "-q", "-m", "scaffold")
	mustGit(t, kb, "remote", "add", "origin", remote)
	mustGit(t, kb, "push", "-q", "-u", "origin", "main")
	t.Setenv("SCRIBE_KB", kb)

	calls := 0
	orig := pushPendingWorkFn
	t.Cleanup(func() { pushPendingWorkFn = orig })
	pushPendingWorkFn = func(string) { calls++ }
	run := func(name string, s *SyncCmd, want int) {
		t.Helper()
		calls = 0
		s.Max, s.Parallel, s.Model, s.SessionsMax, s.SessionSort = 3, 1, "sonnet", 3, "score"
		if err := s.Run(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if calls != want {
			t.Errorf("%s: pushPendingWork called %d time(s), want %d", name, calls, want)
		}
	}

	run("--dry-run", &SyncCmd{DryRun: true}, 0)
	run("--discover", &SyncCmd{DiscoverOnly: true}, 0)
	// A new article: commitPhase commits and pushes, so no second push.
	writeKBFile(t, kb, "wiki/patterns/new.md", "---\ntitle: \"New\"\ndomain: backend\n---\nbody\n")
	run("sync that pushed in commitPhase", &SyncCmd{}, 0)
	if u, ok := unpushedWork(kb, time.Now()); !ok || u.Count != 0 {
		t.Fatalf("commitPhase did not push: %+v ok=%v", u, ok)
	}
	logs := captureSlog(t)
	run("plain sync with nothing to commit", &SyncCmd{}, 1)
	if t.Failed() {
		t.Log(logs.String())
	}
	yaml := readKBFile(t, kb, "scribe.yaml")
	off := strings.Replace(yaml, "\nsync:\n", "\nsync:\n  always_pull_before_sync: false\n", 1)
	if off == yaml {
		t.Fatal("sync: block not found in the rendered scribe.yaml")
	}
	writeKBFile(t, kb, "scribe.yaml", off)
	run("pull-before-sync off", &SyncCmd{}, 0)
	// A team KB shares scribe.yaml: the setting does not stop the retry.
	// The debounce keeps the team digest from being committed (and so
	// pushed in commitPhase) on this run.
	team := strings.Replace(off, "\nteam: false\n", "\nteam: true\n", 1)
	team = strings.Replace(team, "\nsync:\n", "\nsync:\n  commit_debounce_minutes: 600\n", 1)
	writeKBFile(t, kb, "scribe.yaml", team)
	run("pull-before-sync off on a team KB", &SyncCmd{}, 1)
}

func TestNotifyUnpushedThrottle(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	var sent []string
	orig := notifyDesktop
	t.Cleanup(func() { notifyDesktop = orig })
	notifyDesktop = func(msg string) error { sent = append(sent, msg); return nil }

	now := time.Now()
	stuck := unpushed{Count: 3, Oldest: now.Add(-7 * time.Hour), Now: now}
	notifyUnpushedDaily("kb", stuck, now)
	notifyUnpushedDaily("kb", stuck, now.Add(time.Hour))
	if len(sent) != 1 {
		t.Fatalf("within a day: sent %d notifications, want 1", len(sent))
	}
	notifyUnpushedDaily("kb", stuck, now.Add(25*time.Hour))
	if len(sent) != 2 {
		t.Fatalf("after a day: sent %d notifications, want 2", len(sent))
	}

	// A failed notification does not stamp, so the next run retries.
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	notifyDesktop = func(string) error { return errors.New("no permission") }
	notifyUnpushedDaily("kb", stuck, now)
	if _, err := os.Stat(unpushedNotifyStampPath()); !os.IsNotExist(err) {
		t.Fatalf("failed notify wrote a stamp: %v", err)
	}
}

// slowMergeOn makes the merge of rel during a rebase hang: the rebase has
// begun (sentinel, reflog and "onto" written) when the timeout fires.
func slowMergeOn(t *testing.T, repo, rel string) {
	t.Helper()
	info := strings.TrimSpace(mustGit(t, repo, "rev-parse", "--git-path", "info/attributes"))
	if !filepath.IsAbs(info) {
		info = filepath.Join(repo, info)
	}
	if err := os.MkdirAll(filepath.Dir(info), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(info, []byte(rel+" merge=slow\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGit(t, repo, "config", "merge.slow.driver", "sleep 30")
}

// A pull killed by its timeout mid-rebase aborts the rebase itself and
// leaves no sentinel; the working tree is back to the local commit.
func TestPullRebaseTimeoutAbortsRebase(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("process groups")
	}
	const rel = "wiki/_absorb_log.json"
	clone := setupCloneContentConflict(t, rel, "{}\n",
		`{"a.md":"2026-06-10T10:00:00Z"}`+"\n", `{"b.md":"2026-06-10T11:00:00Z"}`+"\n")
	slowMergeOn(t, clone, rel)
	t.Setenv("SCRIBE_GIT_TIMEOUT", "1s")
	forceGitMode(t, false)

	start := time.Now()
	ok, _, err := pullRebase(clone)
	if ok || err == nil || !strings.Contains(err.Error(), "git pull timed out after 1s") || !strings.Contains(err.Error(), "rebase was aborted") {
		t.Fatalf("pullRebase = ok %v, err %v; want a timeout that aborted its rebase", ok, err)
	}
	if took := time.Since(start); took > 4*time.Second {
		t.Fatalf("pullRebase took %s; the timeout did not stop the merge driver", took)
	}
	if rebaseInProgress(clone) {
		t.Fatal("rebase still in progress after the timeout")
	}
	if p := scribePullSentinel(clone); fileExists(p) {
		t.Fatalf("sentinel %s left behind", p)
	}
	if got := readKBFile(t, clone, rel); !strings.Contains(got, "b.md") {
		t.Fatalf("local commit not restored: %q", got)
	}
}

// When the abort fails, the sentinel stays. Once this process is gone the
// next pull recognizes the rebase as an interrupted scribe pull, aborts
// it, and pulls.
func TestPullRebaseTimeoutLeavesRebaseForNextRun(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("process groups")
	}
	const rel = "wiki/_absorb_log.json"
	clone := setupCloneContentConflict(t, rel, "{}\n",
		`{"a.md":"2026-06-10T10:00:00Z"}`+"\n", `{"b.md":"2026-06-10T11:00:00Z"}`+"\n")
	slowMergeOn(t, clone, rel)
	t.Setenv("SCRIBE_GIT_TIMEOUT", "1s")
	forceGitMode(t, false)
	orig := abortTimedOutRebase
	t.Cleanup(func() { abortTimedOutRebase = orig })
	abortTimedOutRebase = func(string) error { return errors.New("index.lock exists") }

	ok, _, err := pullRebase(clone)
	if ok || err == nil || !strings.Contains(err.Error(), "the next sync aborts it") {
		t.Fatalf("pullRebase = ok %v, err %v; want a timeout naming the next sync", ok, err)
	}
	sentinel := scribePullSentinel(clone)
	data, rerr := os.ReadFile(sentinel)
	if rerr != nil || !rebaseInProgress(clone) {
		t.Fatalf("want the rebase and the sentinel kept: sentinel err %v, rebase %v", rerr, rebaseInProgress(clone))
	}
	// This test process is the sentinel's pid and still alive; stand in a
	// dead one, as after the sync exits.
	var pid, startUnix int64
	if _, err := fmt.Sscanf(string(data), "%d %d", &pid, &startUnix); err != nil {
		t.Fatal(err)
	}
	writeSentinel(t, clone, deadPID(t), time.Unix(startUnix, 0))
	if !scribePullInterrupted(clone) {
		t.Fatal("the timed-out pull's rebase is not recognized as an interrupted scribe pull")
	}

	abortTimedOutRebase = orig
	mustGit(t, clone, "config", "--unset", "merge.slow.driver")
	t.Setenv("SCRIBE_GIT_TIMEOUT", "")
	if ok, _, err := pullRebase(clone); !ok || err != nil {
		t.Fatalf("next pull = ok %v, err %v; want it to abort the old rebase and pull", ok, err)
	}
	if got := readKBFile(t, clone, rel); rebaseInProgress(clone) || !strings.Contains(got, "a.md") || !strings.Contains(got, "b.md") {
		t.Fatalf("next pull did not finish with both sides merged (rebase %v): %q", rebaseInProgress(clone), got)
	}
}

// A scheduled pull stopped by SIGTERM (launchctl bootout) kills git's
// group, aborts its rebase, drops the sentinel and the flock, and only
// then raises the signal again.
func TestPullRebaseSignalStopsScheduledPull(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("signals")
	}
	const rel = "wiki/_absorb_log.json"
	clone := setupCloneContentConflict(t, rel, "{}\n",
		`{"a.md":"2026-06-10T10:00:00Z"}`+"\n", `{"b.md":"2026-06-10T11:00:00Z"}`+"\n")
	slowMergeOn(t, clone, rel)
	// The driver marks when it starts: by then git has written the rebase
	// state (onto included), so a SIGTERM leaves a rebase that aborts
	// cleanly. Waiting only for the rebase dir raced git writing onto
	// ("invalid onto: ''") on slow CI runners.
	started := filepath.Join(t.TempDir(), "merge-started")
	mustGit(t, clone, "config", "merge.slow.driver", "touch "+shellQuote(started)+" && sleep 30")
	t.Setenv("SCRIBE_GIT_TIMEOUT", "30s")
	forceGitMode(t, false)
	type raised struct {
		sig             os.Signal
		sentinelGone    bool
		flockFree       bool
		rebaseCompleted bool
	}
	got := make(chan raised, 1)
	orig := reraiseSignal
	t.Cleanup(func() { reraiseSignal = orig })
	reraiseSignal = func(sig os.Signal) {
		r := raised{sig: sig, sentinelGone: !fileExists(scribePullSentinel(clone)), rebaseCompleted: !rebaseInProgress(clone)}
		if release, err := lockScribePull(clone); err == nil {
			r.flockFree = true
			release()
		}
		select {
		case got <- r:
		default:
		}
	}

	type result struct {
		ok  bool
		err error
	}
	done := make(chan result, 1)
	go func() {
		ok, _, err := pullRebase(clone)
		done <- result{ok, err}
	}()
	// Signal only while the pull's handler is installed: the rebase has
	// begun and the merge driver is sleeping.
	deadline := time.Now().Add(10 * time.Second)
	for !fileExists(started) || !rebaseInProgress(clone) {
		if time.Now().After(deadline) {
			t.Fatal("the rebase never reached the merge driver")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	var res result
	select {
	case res = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("pullRebase did not return after SIGTERM")
	}
	if res.ok || res.err == nil || !strings.Contains(res.err.Error(), "stopped by signal terminated") || !strings.Contains(res.err.Error(), "rebase was aborted") {
		t.Fatalf("pullRebase = ok %v, err %v; want it stopped by the signal with its rebase aborted", res.ok, res.err)
	}
	select {
	case r := <-got:
		if r.sig != syscall.SIGTERM || !r.sentinelGone || !r.flockFree || !r.rebaseCompleted {
			t.Fatalf("re-raise %+v; want SIGTERM after the sentinel, the flock and the rebase are dealt with", r)
		}
	default:
		t.Fatal("the signal was not raised again")
	}
}

// Only a lock from the killed pull's lifetime is removed: one a live git
// took after the kill, or one older than the pull, stays.
func TestRemoveKilledIndexLockWindow(t *testing.T) {
	repo := newUnpushedFixture(t)
	lock := filepath.Join(repo, ".git", "index.lock")
	start := time.Now().Add(-time.Minute)
	killedAt := time.Now().Add(-10 * time.Second)
	for _, tc := range []struct {
		name    string
		mtime   time.Time
		removed bool
	}{
		{"during the pull", killedAt.Add(-5 * time.Second), true},
		{"after the kill", killedAt.Add(5 * time.Second), false},
		{"before the pull", start.Add(-time.Hour), false},
	} {
		if err := os.WriteFile(lock, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(lock, tc.mtime, tc.mtime); err != nil {
			t.Fatal(err)
		}
		if got := removeKilledIndexLock(repo, start, killedAt); got != tc.removed || fileExists(lock) == tc.removed {
			t.Errorf("%s: removed = %v (lock exists %v), want removed %v", tc.name, got, fileExists(lock), tc.removed)
		}
		_ = os.Remove(lock)
	}
}

// The sentinel carries its pull's timeout, so a run with another
// SCRIBE_GIT_TIMEOUT judges the rebase start window the same way; an old
// two-field sentinel falls back to this run's timeout.
func TestScribePullInterruptedUsesSentinelTimeout(t *testing.T) {
	start := time.Now().Add(-10 * time.Minute)
	clone := stoppedScribePull(t, deadPID(t), start)
	if scribePullInterrupted(clone) {
		t.Fatal("two-field sentinel: a rebase 10m after the start was recognized with the 5m default window")
	}
	t.Setenv("SCRIBE_GIT_TIMEOUT", "1h")
	if !scribePullInterrupted(clone) {
		t.Fatal("two-field sentinel: not recognized with SCRIBE_GIT_TIMEOUT=1h")
	}
	t.Setenv("SCRIBE_GIT_TIMEOUT", "")
	p := scribePullSentinel(clone)
	if err := os.WriteFile(p, fmt.Appendf(nil, "%d %d %d\n", deadPID(t), start.Unix(), 3600), 0o644); err != nil {
		t.Fatal(err)
	}
	if !scribePullInterrupted(clone) {
		t.Fatal("sentinel with a 1h timeout: not recognized under this run's 5m default")
	}
}
