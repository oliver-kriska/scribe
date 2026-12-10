package main

import (
	"strings"
	"testing"
)

func TestCronSkipLargeRow(t *testing.T) {
	job := cronJob{Name: "sync-sessions", Command: "/usr/local/bin/scribe each -- sync --sessions --sessions-max 3"}
	old := cronJob{Name: "sync-sessions", Command: job.Command + " --skip-large"}

	cases := []struct {
		name    string
		plist   string // "" = no file
		wantRow bool
	}{
		{"no plist", "", false},
		{"current stamped", stampPlist(renderPlist(job)), false},
		{"old stamped (refresh rewrites it)", stampPlist(renderPlist(old)), false},
		{"old unstamped", renderPlist(old), true},
		{"unstamped without the flag", renderPlist(job), false},
		// Stamped for the current job, then the flag added by hand: the
		// digest no longer matches, so refreshes skip it too.
		{"stamped, flag added by hand", strings.Replace(stampPlist(renderPlist(job)), "--sessions-max 3", "--sessions-max 3 --skip-large", 1), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			mustMkAgentsDir(t)
			if tc.plist != "" {
				mustWritePlist(t, job.Name, tc.plist)
			}
			row, ok := cronSkipLargeRow([]cronJob{{Name: "lint", Command: "x"}, job})
			if ok != tc.wantRow {
				t.Fatalf("row = %v, want %v (%+v)", ok, tc.wantRow, row)
			}
			if ok && (row.Status != statusWarn || !strings.Contains(row.Detail, "--skip-large") || !strings.Contains(row.Fix, "--force")) {
				t.Errorf("row content wrong: %+v", row)
			}
		})
	}

	// The default job itself carrying --skip-large (a deliberate future
	// default) must never warn.
	t.Setenv("HOME", t.TempDir())
	mustMkAgentsDir(t)
	mustWritePlist(t, old.Name, renderPlist(old))
	if _, ok := cronSkipLargeRow([]cronJob{old}); ok {
		t.Error("warned although the expected job passes --skip-large")
	}
}
