package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLatestVersionsByAuthor(t *testing.T) {
	cases := []struct {
		name   string
		gitLog string
		want   []committerVersion
		wantOK bool
	}{
		{name: "empty", gitLog: "", want: nil, wantOK: true},
		{
			name:   "newest wins per author",
			gitLog: "a@x\x1fv0.6.3\n\x00a@x\x1fv0.6.2\n\x00b@x\x1fv0.6.2\n\x00",
			want:   []committerVersion{{"a@x", "v0.6.3"}, {"b@x", "v0.6.2"}},
			wantOK: true,
		},
		{
			name:   "manual commit without trailer does not hide version",
			gitLog: "a@x\x1f\x00a@x\x1fv0.6.3\n\x00",
			want:   []committerVersion{{"a@x", "v0.6.3"}},
			wantOK: true,
		},
		{
			name:   "no trailer at all is pre-trailer",
			gitLog: "b@x\x1f\x00" + "b@x\x1f\x00",
			want:   []committerVersion{{"b@x", ""}},
			wantOK: true,
		},
		{
			name:   "two trailer lines keep the first",
			gitLog: "a@x\x1f0.6.3\n0.6.2\n\x00",
			want:   []committerVersion{{"a@x", "0.6.3"}},
			wantOK: true,
		},
		{
			name:   "old git prints the placeholder literally",
			gitLog: "a@x\x1f%(trailers:key=Scribe-Version,valueonly)\x00b@x\x1f%(trailers:key=Scribe-Version,valueonly)\x00",
			want:   nil,
			wantOK: false,
		},
		{
			// One teammate's value must not hide the whole row.
			name:   "a value starting with %( is just a value",
			gitLog: "a@x\x1f%(trailers:evil)\n\x00b@x\x1f0.6.3\n\x00",
			want:   []committerVersion{{"a@x", "%(trailers:evil)"}, {"b@x", "0.6.3"}},
			wantOK: true,
		},
		{
			// The old \x1e record separator inside a value must not split
			// the record or forge another author.
			name:   "record separator inside a value",
			gitLog: "a@x\x1f0.6.3\x1eevil@x\x1f9.9.9\n\x00",
			want:   []committerVersion{{"a@x", "0.6.3 evil@x 9.9.9"}},
			wantOK: true,
		},
		{
			name:   "ESC and CR are stripped",
			gitLog: "a@x\x1b[2K\r\x1f0.6.3\x1b]0;pwn\x07\r\n\x00",
			want:   []committerVersion{{"a@x [2K", "0.6.3 ]0;pwn"}},
			wantOK: true,
		},
		{
			name:   "huge values are capped",
			gitLog: strings.Repeat("e", 5000) + "\x1f" + strings.Repeat("9", 5000) + "\n\x00",
			want:   []committerVersion{{strings.Repeat("e", maxTeamEmailBytes), strings.Repeat("9", maxTeamVersionBytes)}},
			wantOK: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := latestVersionsByAuthor(tc.gitLog)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("got %q, want %q", got, tc.want)
				}
			}
		})
	}
}

func TestTeamVersionCheck(t *testing.T) {
	cases := []struct {
		name       string
		versions   []committerVersion
		binary     string
		wantStatus checkStatus
		wantDetail []string
		wantFix    []string
		notInFix   []string
	}{
		{
			name:       "all match, v prefix ignored",
			versions:   []committerVersion{{"me@x", "v0.6.3"}, {"b@x", "0.6.3"}},
			binary:     "0.6.3",
			wantStatus: statusOK,
		},
		{
			name:       "older teammates: upgrade them",
			versions:   []committerVersion{{"me@x", "0.6.2"}, {"c@x", "dev"}, {"d@x", "0.6.3"}, {"e@x", "0.5.10"}},
			binary:     "0.6.3",
			wantStatus: statusWarn,
			wantDetail: []string{"older than this binary: e@x: 0.5.10, me@x (you): 0.6.2", "other builds: c@x: dev build"},
			wantFix:    []string{"upgrade scribe on the machines listed as older", "(you) row clears"},
			notInFix:   []string{"upgrade scribe here"},
		},
		{
			name:       "newer teammate: this machine is behind",
			versions:   []committerVersion{{"b@x", "v0.10.0"}, {"d@x", "0.6.3"}},
			binary:     "v0.6.3",
			wantStatus: statusWarn,
			wantDetail: []string{"newer than this binary: b@x: v0.10.0"},
			wantFix:    []string{"this machine is behind: upgrade scribe here"},
			notInFix:   []string{"listed as older", "(you)"},
		},
		{
			name:       "dev binary gets neutral wording",
			versions:   []committerVersion{{"b@x", "0.6.3"}},
			binary:     "v0.6.3-4-gabc1234-dirty",
			wantStatus: statusWarn,
			wantDetail: []string{"other builds: b@x: 0.6.3"},
			wantFix:    []string{"dev build"},
			notInFix:   []string{"upgrade scribe here", "listed as older"},
		},
		{
			name:       "only pre-trailer rows are info, not a warning",
			versions:   []committerVersion{{"b@x", ""}, {"d@x", "0.6.3"}},
			binary:     "0.6.3",
			wantStatus: statusOK,
			wantDetail: []string{"no Scribe-Version trailer yet: b@x"},
		},
		{
			name:       "pre-trailer rows ride along on a warning",
			versions:   []committerVersion{{"b@x", ""}, {"d@x", "0.6.2"}},
			binary:     "0.6.3",
			wantStatus: statusWarn,
			wantDetail: []string{"older than this binary: d@x: 0.6.2", "no Scribe-Version trailer yet: b@x"},
		},
		{
			name:       "self email matches case-insensitively",
			versions:   []committerVersion{{"Me@X", "0.6.2"}},
			binary:     "0.6.3",
			wantStatus: statusWarn,
			wantDetail: []string{"Me@X (you): 0.6.2"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := teamVersionCheck(tc.versions, tc.binary, "me@x")
			if got.Status != tc.wantStatus {
				t.Fatalf("status = %s, want %s (%s)", got.Status, tc.wantStatus, got.Detail)
			}
			for _, want := range tc.wantDetail {
				if !strings.Contains(got.Detail, want) {
					t.Fatalf("detail %q missing %q", got.Detail, want)
				}
			}
			for _, want := range tc.wantFix {
				if !strings.Contains(got.Fix, want) {
					t.Fatalf("fix %q missing %q", got.Fix, want)
				}
			}
			for _, bad := range tc.notInFix {
				if strings.Contains(got.Fix, bad) {
					t.Fatalf("fix %q should not contain %q", got.Fix, bad)
				}
			}
			if strings.Contains(got.Detail, "d@x: 0.6.3") {
				t.Fatalf("matching member listed: %q", got.Detail)
			}
		})
	}
}

func TestCompareReleases(t *testing.T) {
	cases := []struct {
		a, b   string
		want   int // sign only
		wantOK bool
	}{
		{"0.6.3", "v0.6.3", 0, true},
		{"0.10.0", "0.9.9", 1, true},
		{"v0.6.2", "0.6.3", -1, true},
		{"dev", "0.6.3", 0, false},
		{"0.6.3", "v0.6.3-2-gabc", 0, false},
		{"0.6", "0.6.3", 0, false},
		{"0.+6.3", "0.6.3", 0, false},
	}
	for _, tc := range cases {
		got, ok := compareReleases(tc.a, tc.b)
		if ok != tc.wantOK || (got > 0) != (tc.want > 0) || (got < 0) != (tc.want < 0) {
			t.Errorf("compareReleases(%q, %q) = %d, %v; want sign %d, %v", tc.a, tc.b, got, ok, tc.want, tc.wantOK)
		}
	}
}

// TestCheckTeamVersionsRealGitHostileValues runs the real git log: a commit
// message carrying the old \x1e separator and a %( trailer value must neither
// split records nor hide the row, and showSignature must not leak in.
func TestCheckTeamVersionsRealGitHostileValues(t *testing.T) {
	root := t.TempDir()
	gitInitKB(t, root)
	gitRun(t, root, "config", "log.showSignature", "true")
	gitRun(t, root, "-c", "user.email=evil@x", "commit", "-q", "--allow-empty",
		"-m", "evil", "-m", "Scribe-Version: %(trailers:x)\x1eforged@x\x1f9.9.9")
	if err := os.WriteFile(filepath.Join(root, "a.md"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, root, "add", "a.md")
	if err := gitCommit(root, "sync: test"); err != nil {
		t.Fatal(err)
	}
	checks := checkTeamVersions(root)
	if len(checks) != 1 {
		t.Fatalf("doctor rows = %+v, want one row", checks)
	}
	if !strings.Contains(checks[0].Detail, "evil@x") || strings.Contains(checks[0].Detail, "forged@x:") {
		t.Fatalf("detail = %q", checks[0].Detail)
	}
	if strings.ContainsAny(checks[0].Detail, "\x1e\x1f\x00") {
		t.Fatalf("control bytes in detail %q", checks[0].Detail)
	}
}

func TestGitCommitAddsVersionTrailer(t *testing.T) {
	root := t.TempDir()
	gitInitKB(t, root)
	if err := os.WriteFile(filepath.Join(root, "a.md"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, root, "add", "a.md")
	if err := gitCommit(root, "sync: test"); err != nil {
		t.Fatal(err)
	}
	assertVersionTrailer(t, root)
	if subject := runCmd(root, "git", "log", "-1", "--format=%s"); subject != "sync: test" {
		t.Fatalf("subject = %q", subject)
	}

	checks := checkTeamVersions(root)
	if len(checks) != 1 || checks[0].Status != statusOK {
		t.Fatalf("doctor row = %+v, want one ok row", checks)
	}
}

func TestInitialScaffoldCommitAddsVersionTrailer(t *testing.T) {
	root := t.TempDir()
	gitRun(t, root, "init", "-q", "-b", "main")
	gitRun(t, root, "config", "commit.gpgsign", "false")
	if err := os.WriteFile(filepath.Join(root, "a.md"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := initialScaffoldCommit(root); err != nil {
		t.Fatal(err)
	}
	assertVersionTrailer(t, root)
}

// assertVersionTrailer checks that HEAD carries this binary's Scribe-Version.
func assertVersionTrailer(t *testing.T, root string) {
	t.Helper()
	got := runCmd(root, "git", "log", "-1", "--format=%(trailers:key="+scribeVersionTrailerKey+",valueonly)")
	if got != version {
		t.Fatalf("Scribe-Version trailer = %q, want %q", got, version)
	}
}
