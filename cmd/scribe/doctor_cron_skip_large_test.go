package main

import (
	"strings"
	"testing"
)

func TestCrontabSkipLargeRow(t *testing.T) {
	job := cronJob{Name: "sync-sessions", Command: "/usr/bin/scribe each -- sync --sessions --sessions-max 3"}
	block := func(lines ...string) string {
		return "MAILTO=\"\"\n# ---- scribe ----\n" + strings.Join(lines, "\n") + "\n# ---- end scribe ----\n"
	}
	cases := []struct {
		name string
		raw  string
		want bool
	}{
		{"current block", block("0 * * * * /usr/bin/scribe each -- sync --sessions --sessions-max 3"), false},
		{"old block", block("0 * * * * /usr/bin/scribe each -- sync --sessions --sessions-max 3 --skip-large"), true},
		{"tab-separated", block("0 * * * *\t/usr/bin/scribe each -- sync --sessions\t--skip-large"), true},
		{"commented out", block("# 0 * * * * scribe each -- sync --sessions --skip-large"), false},
		{"outside the block", "0 * * * * scribe sync --sessions --skip-large\n" + block("0 * * * * scribe each -- sync --sessions"), false},
		{"other job", block("0 * * * * scribe each -- sync --skip-large-files"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			row, ok := crontabSkipLargeRow(tc.raw, []cronJob{{Name: "lint", Command: "x"}, job})
			if ok != tc.want {
				t.Fatalf("row = %v, want %v (%+v)", ok, tc.want, row)
			}
			if ok && (row.Status != statusWarn || !strings.Contains(row.Fix, "crontab -e")) {
				t.Errorf("row content wrong: %+v", row)
			}
		})
	}
	old := cronJob{Name: job.Name, Command: job.Command + " --skip-large"}
	if _, ok := crontabSkipLargeRow(block(old.Command), []cronJob{old}); ok {
		t.Error("warned although the expected job passes --skip-large")
	}
}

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
