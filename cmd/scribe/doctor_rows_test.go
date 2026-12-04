package main

import (
	"strings"
	"testing"
)

func TestTruncateErrorKeepsTail(t *testing.T) {
	msg := "pull skipped: " + strings.Repeat("x", 200) + " conflict in wiki/a.md needs manual resolution"
	got := truncateError(msg)
	if !strings.HasSuffix(got, "needs manual resolution") || !strings.HasPrefix(got, "pull skipped:") {
		t.Errorf("truncateError lost the head or the tail: %q", got)
	}
	if n := len([]rune(got)); n > 140 {
		t.Errorf("truncateError returned %d runes, want at most 140", n)
	}
	if got := truncateError("short"); got != "short" {
		t.Errorf("short message changed: %q", got)
	}
}

// The team-versions row is for team KBs only.
func TestTeamVersionsRowOnlyForTeamKBs(t *testing.T) {
	repo := newUnpushedFixture(t)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	// A teammate's commit from another version: a team KB warns on it.
	mustGit(t, repo, "-c", "user.name=Bob", "-c", "user.email=bob@test.local",
		"commit", "-q", "--allow-empty", "-m", "bob's run", "-m", "Scribe-Version: 0.0.1")
	hasRow := func(cfg *ScribeConfig) bool {
		for _, ck := range checkState(repo, cfg) {
			if ck.Name == "team-versions" {
				return true
			}
		}
		return false
	}
	if !hasRow(&ScribeConfig{Team: true}) {
		t.Fatal("team KB shows no team-versions row; the fixture does not exercise the gate")
	}
	if hasRow(&ScribeConfig{}) {
		t.Fatal("solo KB shows a team-versions row")
	}
}
