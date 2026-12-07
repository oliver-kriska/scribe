package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFullDreamSubjectRe(t *testing.T) {
	tests := []struct {
		subject string
		want    bool
	}{
		{"dream: 2026-12-01 (122 files)", true},
		{"dream: 2026-12-01 (0 files)", true},
		{"dream-hot domain=go: 2026-12-01 (4 files)", false},
		{"dream: lease claim by host-a", false},
		{"dream: lease release by host-a", false},
		{"dream: 2026-12-01", false},
		{"dream: 2026-12-01 (122 files) extra", false},
		{"Revert \"dream: 2026-12-01 (122 files)\"", false},
		{"sync: dream: 2026-12-01 (3 files)", false},
	}
	for _, tt := range tests {
		if got := fullDreamSubjectRe.MatchString(tt.subject); got != tt.want {
			t.Errorf("%q: got %v, want %v", tt.subject, got, tt.want)
		}
	}
}

// commitWithDates commits a change to path with fixed author and committer
// dates so the window tests never depend on the wall clock. An empty path
// makes an --allow-empty commit (the spoof a dream subject alone must not
// pass for).
func commitWithDates(t *testing.T, dir, subject, path string, authored, committed time.Time) {
	t.Helper()
	commitWithDatesEnv(t, dir, subject, path, authored, committed)
}

func commitWithDatesEnv(t *testing.T, dir, subject, path string, authored, committed time.Time, env ...string) {
	t.Helper()
	args := []string{"commit", "-q", "--no-gpg-sign", "-m", subject}
	if path == "" {
		args = append(args, "--allow-empty")
	} else {
		appendTestLine(t, dir, path, subject)
		gitRun(t, dir, "add", "--", path)
	}
	cmd := exec.CommandContext(context.Background(), "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_DATE="+authored.Format(time.RFC3339),
		"GIT_COMMITTER_DATE="+committed.Format(time.RFC3339),
	)
	cmd.Env = append(cmd.Env, env...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git commit %q: %v\n%s", subject, err, out)
	}
}

func TestTeamDreamSkipReason(t *testing.T) {
	now := time.Date(2026, 12, 2, 9, 15, 0, 0, time.UTC)
	hoursAgo := func(h int) time.Time { return now.Add(-time.Duration(h) * time.Hour) }
	localDate := func(t time.Time) string { return t.Local().Format("2006-01-02") }
	type fixtureCommit struct {
		subject             string
		path                string // "" = --allow-empty
		authored, committed time.Time
	}
	const page = "wiki/page.md"
	tests := []struct {
		name     string
		commits  []fixtureCommit
		wantSkip bool
		wantDate string
	}{
		{"no dream commits", nil, false, ""},
		{"full dream 29h ago", []fixtureCommit{{"dream: 2026-12-01 (122 files)", page, hoursAgo(29), hoursAgo(29)}}, true, localDate(hoursAgo(29))},
		{"full dream outside window", []fixtureCommit{{"dream: 2026-11-28 (60 files)", page, hoursAgo(4 * 24), hoursAgo(4 * 24)}}, false, ""},
		{"full dream just outside the 2-day window", []fixtureCommit{{"dream: 2026-11-29 (60 files)", page, hoursAgo(2*24 + 6), hoursAgo(2*24 + 6)}}, false, ""},
		{"full dream touching only log.md", []fixtureCommit{{"dream: 2026-12-01 (1 files)", "log.md", hoursAgo(5), hoursAgo(5)}}, true, localDate(hoursAgo(5))},
		// The subject alone proves nothing: an empty commit, or one that
		// changes no path a dream commits, must not stop the team's dream.
		{"empty commit with a dream subject", []fixtureCommit{{"dream: 2026-12-01 (122 files)", "", hoursAgo(5), hoursAgo(5)}}, false, ""},
		{"dream subject on an unrelated path", []fixtureCommit{{"dream: 2026-12-01 (122 files)", "notes/unrelated.txt", hoursAgo(5), hoursAgo(5)}}, false, ""},
		{"hot dream only", []fixtureCommit{{"dream-hot domain=go: 2026-12-01 (4 files)", page, hoursAgo(5), hoursAgo(5)}}, false, ""},
		{"lease commits only", []fixtureCommit{
			{"dream: lease claim by host-a", page, hoursAgo(5), hoursAgo(5)},
			{"dream: lease release by host-a", page, hoursAgo(4), hoursAgo(4)},
		}, false, ""},
		// A rebase rewrites the committer date; the author date is when the dream ran.
		{"old dream rebased recently", []fixtureCommit{{"dream: 2026-11-24 (50 files)", page, hoursAgo(8 * 24), hoursAgo(1)}}, false, ""},
		// A machine with a fast clock must not stop the team's dreams.
		{"full dream dated in the future", []fixtureCommit{{"dream: 2027-01-01 (9 files)", page, now.Add(30 * 24 * time.Hour), now.Add(30 * 24 * time.Hour)}}, false, ""},
		{"full dream followed by later commits", []fixtureCommit{
			{"dream: 2026-12-01 (10 files)", page, hoursAgo(30), hoursAgo(30)},
			{"dream: lease release by host-a", page, hoursAgo(29), hoursAgo(29)},
			{"sync: 3 articles", page, hoursAgo(2), hoursAgo(2)},
		}, true, localDate(hoursAgo(30))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := initTestGitRepo(t, "Alice")
			commitWithDates(t, repo, "base", page, hoursAgo(30*24), hoursAgo(30*24))
			for _, c := range tt.commits {
				commitWithDates(t, repo, c.subject, c.path, c.authored, c.committed)
			}
			reason, skip := teamDreamSkipReason(repo, now)
			if skip != tt.wantSkip {
				t.Fatalf("skip = %v (reason %q), want %v", skip, reason, tt.wantSkip)
			}
			if skip && (!strings.Contains(reason, tt.wantDate) || !strings.Contains(reason, "Alice")) {
				t.Errorf("reason %q should name date %s and author Alice", reason, tt.wantDate)
			}
		})
	}
}

func TestTeamDreamSkipReasonNoGit(t *testing.T) {
	if reason, skip := teamDreamSkipReason(t.TempDir(), time.Now()); skip {
		t.Fatalf("non-git dir must not skip, got %q", reason)
	}
}

// The window plus one weekly slot must fit inside doctor's dream budget
// with a day to spare, or a skip plus a late cron tick can leave a working
// team warned as stale. The window must still cover #175's 29-hour gap.
func TestTeamDreamWindowFitsFreshnessBudget(t *testing.T) {
	if teamDreamWindow+dreamScheduleInterval > fullDreamMaxGap-24*time.Hour {
		t.Fatalf("window %s + interval %s leaves under a day of slack in doctor budget %s", teamDreamWindow, dreamScheduleInterval, fullDreamMaxGap)
	}
	if teamDreamWindow < 29*time.Hour {
		t.Fatalf("window %s misses the 29-hour double dream of #175", teamDreamWindow)
	}
}

// A teammate's author name goes into logMsg, the skip run record and doctor
// output: an ESC or CR in it must not reach them, and it is capped.
func TestTeamDreamAuthorSanitized(t *testing.T) {
	now := time.Now()
	repo := initTestGitRepo(t, "Alice")
	evil := "Eve\x1b[2K\rAlice" + strings.Repeat("x", 200)
	commitWithDatesEnv(t, repo, "dream: 2026-12-01 (5 files)", "wiki/page.md", now.Add(-5*time.Hour), now.Add(-5*time.Hour),
		"GIT_AUTHOR_NAME="+evil)

	c, ok := lastFullDreamCommit(repo, now.Add(-teamDreamWindow), now)
	if !ok {
		t.Fatal("want the dream commit found")
	}
	if strings.ContainsAny(c.Author, "\x1b\r\n") {
		t.Errorf("author %q still carries control characters", c.Author)
	}
	if len(c.Author) > fullDreamAuthorMaxBytes || !strings.HasPrefix(c.Author, "Eve") {
		t.Errorf("author %q: want a sanitized name capped at %d bytes", c.Author, fullDreamAuthorMaxBytes)
	}
	reason, skip := teamDreamSkipReason(repo, now)
	if !skip || strings.ContainsAny(reason, "\x1b\r") {
		t.Errorf("skip=%v reason %q: want a skip with a clean reason", skip, reason)
	}
	for _, ck := range checkFreshness(repo, now, true) {
		if ck.Name == "dream" && strings.ContainsAny(ck.Detail, "\x1b\r") {
			t.Errorf("doctor detail %q carries control characters", ck.Detail)
		}
	}
}

// On a team KB the machine that skipped the weekly dream has no local run
// record of it. Its hot pass must still see the teammate's dream commit:
// gate 1 skips, with no LLM call and no lease or commit.
func TestRunHotDream_TeamSkipsAfterTeammateFullDream(t *testing.T) {
	root := hotDreamKB(t, "team: true\n")
	for _, n := range []string{"a", "b", "c"} {
		writeKBFile(t, root, "wiki/tools-"+n+".md", "---\ntitle: Tools "+n+"\ntype: research\ndomain: tools\n---\n\nbody\n")
	}
	gitRun(t, root, "add", ".")
	gitRun(t, root, "commit", "-q", "-m", "churn")
	now := time.Now()
	commitWithDatesEnv(t, root, "dream: "+now.Format("2006-01-02")+" (1 files)", "wiki/tools-a.md", now.Add(-2*time.Hour), now.Add(-2*time.Hour),
		"GIT_AUTHOR_NAME=Alice")

	stub := &stubJSONLLM{}
	installStubLLM(t, stub)
	beforeLog := runCmd(root, "git", "log", "--oneline")

	cfg := loadConfig(root)
	if !cfg.Team {
		t.Fatal("fixture must be a team KB")
	}
	if err := runHotDream(root, cfg, "", false); err != nil {
		t.Fatalf("runHotDream: %v", err)
	}
	if n := len(stub.Calls()); n != 0 {
		t.Errorf("stub LLM called %d times, want 0 (teammate's full dream ran 2h ago)", n)
	}
	if afterLog := runCmd(root, "git", "log", "--oneline"); afterLog != beforeLog {
		t.Errorf("git log changed: before=%q after=%q (gate 1 must skip before lease and commit)", beforeLog, afterLog)
	}
}

func TestLastFullDream(t *testing.T) {
	now := time.Now()
	repo := initTestGitRepo(t, "Alice")
	teamAt := now.Add(-30 * time.Hour).Truncate(time.Second)
	commitWithDates(t, repo, "dream: 2026-12-01 (5 files)", "wiki/page.md", teamAt, teamAt)

	older := now.Add(-5 * 24 * time.Hour)
	newer := now.Add(-time.Hour)
	if got := lastFullDream(repo, true, older, now); !got.Equal(teamAt) {
		t.Errorf("team, older local record: got %v, want the team commit %v", got, teamAt)
	}
	if got := lastFullDream(repo, true, time.Time{}, now); !got.Equal(teamAt) {
		t.Errorf("team, no local record: got %v, want the team commit %v", got, teamAt)
	}
	if got := lastFullDream(repo, true, newer, now); !got.Equal(newer) {
		t.Errorf("team, newer local record: got %v, want %v", got, newer)
	}
	if got := lastFullDream(repo, false, older, now); !got.Equal(older) {
		t.Errorf("solo KB: got %v, want the local record %v", got, older)
	}
}

// Machine A dreams and pushes; machine B's full dream pulls, sees A's
// commit and skips before it claims the lease or calls the LLM.
func TestDreamSkipsWhenTeammateDreamed(t *testing.T) {
	cloneA, cloneB, _ := setupLeaseTeam(t)
	appendTestLine(t, cloneA, "wiki/page.md", "consolidated")
	gitRun(t, cloneA, "add", "wiki/page.md")
	gitRun(t, cloneA, "commit", "-q", "--no-gpg-sign", "-m", "dream: 2026-12-01 (122 files)")
	gitRun(t, cloneA, "push", "-q", "origin", "HEAD:main")

	// If the skip ever regressed, the dream would go on to call the LLM and
	// take the shared /tmp lock a real cron dream uses: stub both out.
	writeKBFile(t, cloneB, "scribe.local.yaml", "lock_dir: "+t.TempDir()+"\n")
	installStubClaude(t, &stubClaude{Script: func(claudeCall) (string, error) {
		t.Error("a skipped dream called claude -p")
		return "", errors.New("stub: no LLM in this test")
	}})
	installStubLLM(t, &stubLLM{DefaultErr: errors.New("stub: no LLM in this test")})
	t.Setenv("SCRIBE_SKIP_REINDEX", "1")
	t.Setenv("SCRIBE_KB", cloneB)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	err := (&DreamCmd{}).Run()
	reason, skipped := runSkipReason(err)
	if !skipped {
		t.Fatalf("want skip, got %v", err)
	}
	if !strings.Contains(reason, "Alice") {
		t.Errorf("reason %q should name the teammate", reason)
	}
	if readDreamLease(cloneB) != nil {
		t.Error("a skipped dream must not write a lease claim")
	}
}

// A KB that is a plain subdirectory of another checkout must not read the
// parent repository's dream commits (isGitRepoRoot, as every KB-root git
// check since #177).
func TestLastFullDreamCommitNeedsRepoRoot(t *testing.T) {
	now := time.Now()
	repo := initTestGitRepo(t, "Carol")
	// The parent repo has a dream-shaped commit under kb/wiki/, which is
	// wiki/ as seen from the subdirectory KB.
	commitWithDates(t, repo, "dream: 2026-12-01 (5 files)", "kb/wiki/page.md", now.Add(-time.Hour), now.Add(-time.Hour))
	sub := filepath.Join(repo, "kb")
	if !strings.Contains(gitOut(t, sub, "log", "--format=%s", "--", "wiki/"), "dream: 2026-12-01") {
		t.Fatal("fixture: git log in the subdirectory should see the parent's commit")
	}
	if c, ok := lastFullDreamCommit(sub, now.Add(-teamDreamWindow), now); ok {
		t.Errorf("a subdirectory KB read the parent repo's dream commit: %+v", c)
	}
}

// The full dream already pulled for its team check; the lease must not
// pull again (with the remote down, that is a second network timeout).
func TestDreamLeaseAfterPullDoesNotPullAgain(t *testing.T) {
	cloneA, cloneB, origin := setupLeaseTeam(t)
	// B pushes to a copy of the remote taken before A's push, so its lease
	// push succeeds and the lease never takes the lost-race path (which
	// pulls by design). Only the up-front pull can bring A's commit in.
	pushTo := filepath.Join(t.TempDir(), "push.git")
	gitRun(t, t.TempDir(), "clone", "-q", "--bare", origin, pushTo)
	gitRun(t, cloneB, "config", "remote.origin.pushurl", pushTo)
	appendTestLine(t, cloneA, "wiki/page.md", "teammate work")
	gitRun(t, cloneA, "add", "wiki/page.md")
	gitRun(t, cloneA, "commit", "-q", "--no-gpg-sign", "-m", "sync: teammate")
	gitRun(t, cloneA, "push", "-q", "origin", "HEAD:main")

	before := strings.TrimSpace(gitOut(t, cloneB, "rev-parse", "HEAD"))
	acquired, _ := acquireDreamLeaseAfter(cloneB, time.Now(), true)
	if !acquired {
		t.Fatal("want the lease")
	}
	subjects := gitOut(t, cloneB, "log", "--format=%s")
	if strings.Contains(subjects, "sync: teammate") {
		t.Errorf("acquireDreamLeaseAfter(pulled=true) pulled again; log:\n%s", subjects)
	}
	if !strings.Contains(gitOut(t, cloneB, "log", "--format=%H"), before) {
		t.Errorf("history lost the pre-lease HEAD %s", before)
	}
	// Control: without a prior pull, the lease pulls A's commit in.
	releaseDreamLease(cloneB)
	if acquired, _ := acquireDreamLeaseAfter(cloneB, time.Now(), false); !acquired {
		t.Fatal("want the lease again")
	}
	if !strings.Contains(gitOut(t, cloneB, "log", "--format=%s"), "sync: teammate") {
		t.Error("control: acquireDreamLeaseAfter(pulled=false) did not pull")
	}
}

func TestCheckFreshnessCountsTeamDream(t *testing.T) {
	now := time.Now()
	repo := initTestGitRepo(t, "Bob")
	commitWithDates(t, repo, "dream: 2026-12-01 (5 files)", "wiki/page.md", now.Add(-48*time.Hour), now.Add(-48*time.Hour))

	dreamRow := func(team bool) check {
		for _, c := range checkFreshness(repo, now, team) {
			if c.Name == "dream" {
				return c
			}
		}
		t.Fatal("no dream row")
		return check{}
	}
	if c := dreamRow(true); c.Status != statusOK || !strings.Contains(c.Detail, "team: Bob") {
		t.Errorf("team KB: got %v %q, want ok naming Bob", c.Status, c.Detail)
	}
	if c := dreamRow(false); c.Status != statusWarn {
		t.Errorf("solo KB: got %v, want warn (local records only)", c.Status)
	}
}

// appendTestLine appends one line to rel under dir, creating parents, so a
// fixture commit changes a real file.
func appendTestLine(t *testing.T, dir, rel, line string) {
	t.Helper()
	abs := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(abs, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if _, err := f.WriteString(line + "\n"); err != nil {
		t.Fatal(err)
	}
}
