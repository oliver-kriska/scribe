package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Regression tests for the 2026-12 hardening pass (Aikido SAST triage).

func TestStripRemoteCredentials(t *testing.T) {
	for in, want := range map[string]string{
		"https://user:ghp_secret@github.com/org/repo.git": "https://github.com/org/repo.git",
		"https://token@gitlab.com/org/repo":               "https://gitlab.com/org/repo",
		"https://github.com/org/repo.git":                 "https://github.com/org/repo.git",
		"git@github.com:org/repo.git":                     "git@github.com:org/repo.git",
		"":                                                "",
	} {
		if got := stripRemoteCredentials(in); got != want {
			t.Errorf("stripRemoteCredentials(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSanitizeLogLine(t *testing.T) {
	lineSep := string(rune(0x2028))
	in := "ok\r## forged\x1b[2Jline" + lineSep + "more\nend"
	got := sanitizeLogLine(in)
	if strings.ContainsAny(got, "\r\n\x1b"+lineSep) {
		t.Fatalf("control characters survived: %q", got)
	}
	if long := sanitizeLogLine(strings.Repeat("é", 2000)); len(long) > maxLogLineBytes {
		t.Fatalf("line not capped: %d bytes", len(long))
	}
}

func TestReadWithinKBRefusesEscapes(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "wiki"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "wiki", "ok.md"), []byte("fine"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "wiki", "link.md")); err != nil {
		t.Fatal(err)
	}
	if b, err := readWithinKB(root, "wiki/ok.md"); err != nil || string(b) != "fine" {
		t.Fatalf("in-KB read: %q %v", b, err)
	}
	for _, rel := range []string{"../" + filepath.Base(filepath.Dir(outside)) + "/secret", outside, "wiki/link.md", "wiki/../../x"} {
		if _, err := readWithinKB(root, rel); err == nil {
			t.Errorf("%q: read allowed", rel)
		}
	}
}

func TestWriteHotFileReplacesSymlink(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "wiki"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "wiki", "_hot.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := writeHotFile(root, "hot"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(outside); string(b) != "keep" {
		t.Fatalf("write went through the symlink: %q", b)
	}
	fi, err := os.Lstat(filepath.Join(root, "wiki", "_hot.md"))
	if err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("_hot.md should now be a regular file: %v %v", fi, err)
	}
}
