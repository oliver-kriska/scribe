package main

import (
	"context"
	"os"
	"os/exec"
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

// commitWithDates makes an empty commit with fixed author and committer dates so
// the window tests never depend on the wall clock.
func commitWithDates(t *testing.T, dir, subject string, authored, committed time.Time) {
	t.Helper()
	cmd := exec.CommandContext(context.Background(), "git", "commit", "-q", "--allow-empty", "--no-gpg-sign", "-m", subject)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_DATE="+authored.Format(time.RFC3339),
		"GIT_COMMITTER_DATE="+committed.Format(time.RFC3339),
	)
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
		authored, committed time.Time
	}
	tests := []struct {
		name     string
		commits  []fixtureCommit
		wantSkip bool
		wantDate string
	}{
		{"no dream commits", nil, false, ""},
		{"full dream 29h ago", []fixtureCommit{{"dream: 2026-12-01 (122 files)", hoursAgo(29), hoursAgo(29)}}, true, localDate(hoursAgo(29))},
		{"full dream outside window", []fixtureCommit{{"dream: 2026-11-28 (60 files)", hoursAgo(4 * 24), hoursAgo(4 * 24)}}, false, ""},
		{"hot dream only", []fixtureCommit{{"dream-hot domain=go: 2026-12-01 (4 files)", hoursAgo(5), hoursAgo(5)}}, false, ""},
		{"lease commits only", []fixtureCommit{
			{"dream: lease claim by host-a", hoursAgo(5), hoursAgo(5)},
			{"dream: lease release by host-a", hoursAgo(4), hoursAgo(4)},
		}, false, ""},
		// A rebase rewrites the committer date; the author date is when the dream ran.
		{"old dream rebased recently", []fixtureCommit{{"dream: 2026-11-24 (50 files)", hoursAgo(8 * 24), hoursAgo(1)}}, false, ""},
		// A machine with a fast clock must not stop the team's dreams.
		{"full dream dated in the future", []fixtureCommit{{"dream: 2027-01-01 (9 files)", now.Add(30 * 24 * time.Hour), now.Add(30 * 24 * time.Hour)}}, false, ""},
		{"full dream followed by later commits", []fixtureCommit{
			{"dream: 2026-12-01 (10 files)", hoursAgo(30), hoursAgo(30)},
			{"dream: lease release by host-a", hoursAgo(29), hoursAgo(29)},
			{"sync: 3 articles", hoursAgo(2), hoursAgo(2)},
		}, true, localDate(hoursAgo(30))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := initTestGitRepo(t, "Alice")
			commitWithDates(t, repo, "base", hoursAgo(30*24), hoursAgo(30*24))
			for _, c := range tt.commits {
				commitWithDates(t, repo, c.subject, c.authored, c.committed)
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

// The window plus one weekly slot must fit inside doctor's dream budget,
// or a skip can leave a working team warned as stale.
func TestTeamDreamWindowFitsFreshnessBudget(t *testing.T) {
	if teamDreamWindow <= 0 || teamDreamWindow+dreamScheduleInterval > fullDreamMaxGap {
		t.Fatalf("window %s + interval %s exceeds doctor budget %s", teamDreamWindow, dreamScheduleInterval, fullDreamMaxGap)
	}
}

// Machine A dreams and pushes; machine B's full dream pulls, sees A's
// commit and skips before it claims the lease or calls the LLM.
func TestDreamSkipsWhenTeammateDreamed(t *testing.T) {
	cloneA, cloneB, _ := setupLeaseTeam(t)
	gitRun(t, cloneA, "commit", "-q", "--allow-empty", "--no-gpg-sign", "-m", "dream: 2026-12-01 (122 files)")
	gitRun(t, cloneA, "push", "-q", "origin", "HEAD:main")

	t.Setenv("SCRIBE_KB", cloneB)
	t.Setenv("HOME", t.TempDir())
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

func TestCheckFreshnessCountsTeamDream(t *testing.T) {
	now := time.Now()
	repo := initTestGitRepo(t, "Bob")
	commitWithDates(t, repo, "dream: 2026-12-01 (5 files)", now.Add(-48*time.Hour), now.Add(-48*time.Hour))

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
