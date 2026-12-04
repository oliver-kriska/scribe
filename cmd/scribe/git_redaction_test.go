package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Credentials in a remote URL (user:pass@ or a bare token@) must never
// reach a log line, an error or a run record through git's output.

const (
	redactTestPass  = "s3cretPassw0rdQ"
	redactTestToken = "Zx9Yw8Vu7Ts6Rq5Po4Nm3L" // opaque: no known token shape
)

var redactTestURLs = []string{
	"https://alice:" + redactTestPass + "@git.example.com/team/kb.git",
	"https://" + redactTestToken + "@git.example.com/team/kb.git",
}

func assertNoRemoteSecret(t *testing.T, where, s string) {
	t.Helper()
	for _, secret := range []string{redactTestPass, redactTestToken} {
		if strings.Contains(s, secret) {
			t.Errorf("%s leaks %q:\n%s", where, secret, s)
		}
	}
}

func TestRedactGitOutputMasksURLUserinfo(t *testing.T) {
	for in, want := range map[string]string{
		"fatal: unable to access '" + redactTestURLs[0] + "/': 403": "fatal: unable to access 'https://REDACTED@git.example.com/team/kb.git/': 403",
		"fatal: unable to access '" + redactTestURLs[1] + "/': 403": "fatal: unable to access 'https://REDACTED@git.example.com/team/kb.git/': 403",
		"To git@github.com:org/kb.git":                              "To git@github.com:org/kb.git",
		"From https://github.com/org/kb":                            "From https://github.com/org/kb",
		"line one\x1b[2J\nline two":                                 "line one [2J line two",
	} {
		if got := redactGitOutput(in); got != want {
			t.Errorf("redactGitOutput(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMeaningfulGitLine(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"From /abs/path/remote\n * branch main -> FETCH_HEAD\nfatal: Could not read from remote repository.", "fatal: Could not read from remote repository."},
		{"From /abs/remote\n   1a2b3c4d..5e6f7a8b  main       -> origin/main\nRebasing (1/1)\rCONFLICT (content): Merge conflict in wiki/a.md\nerror: could not apply 1a2b3c4... local", "error: could not apply 1a2b3c4... local"},
		{"remote: Enumerating objects: 5, done.\nremote: rejected by policy\nTo /abs/remote.git\n ! [remote rejected] main -> main (pre-receive hook declined)\nerror: failed to push some refs to '/abs/remote.git'", "! [remote rejected] main -> main (pre-receive hook declined)"},
		{"Created autostash: 1234567\nsomething odd happened", "something odd happened"},
		{"From /abs/remote", ""},
	} {
		if got := meaningfulGitLine(tc.in); got != tc.want {
			t.Errorf("meaningfulGitLine(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestPullBeforePushFailedWording(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{gitTimeoutError("git pull", time.Minute), "the next sync tries again"},
		{&gitStoppedError{"git pull stopped by signal interrupt"}, "the next sync tries again"},
		{errString("conflict in wiki/a.md needs manual resolution (rebase aborted, working tree restored)"), "resolve it by hand"},
		{errString("fatal: Could not read from remote repository."), "the next sync tries again"},
	} {
		if got := pullBeforePushFailed(tc.err); !strings.Contains(got, tc.want) {
			t.Errorf("pullBeforePushFailed(%v) = %q, want it to say %q", tc.err, got, tc.want)
		}
	}
	if got := pullBeforePushFailed(gitTimeoutError("git pull", time.Minute)); strings.Contains(got, "by hand") {
		t.Errorf("a timeout must not ask for manual resolution: %q", got)
	}
}

type errString string

func (e errString) Error() string { return string(e) }

// A failing pull whose output names a credentialed remote URL: the error
// pullRebase returns, the sync log line and the run record are clean. The
// remote side is a fake upload-pack (remote.origin.uploadpack) that
// prints what a misbehaving server or credential helper might.
func TestPullFailureRedactsRemoteCredentials(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake upload-pack is a shell script")
	}
	for i, url := range redactTestURLs {
		clone := newUnpushedFixture(t)
		script := filepath.Join(t.TempDir(), "fake-upload-pack")
		body := "#!/bin/sh\necho 'fatal: unable to access " + url + "/: The requested URL returned error: 403' >&2\nexit 128\n"
		if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		mustGit(t, clone, "config", "remote.origin.uploadpack", script)
		forceGitMode(t, false)

		_, _, err := pullRebase(clone)
		if err == nil {
			t.Fatalf("url %d: pull through a failing upload-pack succeeded", i)
		}
		assertNoRemoteSecret(t, "pullRebase error", err.Error())
		if !strings.Contains(err.Error(), "git.example.com") || !strings.Contains(err.Error(), "403") {
			t.Errorf("url %d: error lost the host or the reason: %v", i, err)
		}

		// The sync seam: log line plus run record.
		logs := captureSlog(t)
		resetRunOutcome()
		t.Cleanup(resetRunOutcome)
		logPhaseDegraded("sync", "pull", "pull skipped: %s (continuing)", err)
		assertNoRemoteSecret(t, "sync log", logs.String())
		_, msgs := degradedPhases()
		assertNoRemoteSecret(t, "run record degraded_errors", msgs["pull"])
		t.Setenv("SCRIBE_KB", clone)
		writeRunRecord("sync", time.Now(), err)
		runs, _ := filepath.Glob(filepath.Join(clone, "output", "runs", "*.jsonl"))
		for _, f := range runs {
			b, _ := os.ReadFile(f)
			assertNoRemoteSecret(t, "run record", string(b))
		}
		if len(runs) == 0 {
			t.Errorf("url %d: no run record written", i)
		}
	}
}

// A push a server rejects with a credentialed URL in its message: the
// "push failed" log line and the returned error are clean and still
// name the cause.
func TestPushFailureRedactsRemoteCredentials(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("hook is a shell script")
	}
	for i, url := range redactTestURLs {
		clone := newUnpushedFixture(t)
		remote := strings.TrimSpace(mustGit(t, clone, "remote", "get-url", "origin"))
		hook := filepath.Join(remote, "hooks", "pre-receive")
		body := "#!/bin/sh\necho 'rejected: push to " + url + " needs a fresh token' >&2\nexit 1\n"
		if err := os.WriteFile(hook, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		commitAt(t, clone, time.Now())
		forceGitMode(t, false)
		logs := captureSlog(t)

		err := gitPush(clone)
		if err == nil {
			t.Fatalf("url %d: push through a rejecting hook succeeded", i)
		}
		assertNoRemoteSecret(t, "gitPush error", err.Error())
		assertNoRemoteSecret(t, "push log", logs.String())
		if !strings.Contains(logs.String(), "REDACTED@git.example.com") {
			t.Errorf("url %d: log lost the server's message:\n%s", i, logs.String())
		}
		if !strings.Contains(err.Error(), "pre-receive hook declined") {
			t.Errorf("url %d: push error does not name git's reason: %v", i, err)
		}
	}
}
