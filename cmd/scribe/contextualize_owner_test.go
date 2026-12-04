package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

const ownerTestReply = "This article records the connection pool saturation incident, walking through the observed timeline, the database metrics inspected during triage, and the remediation the engineering team applied to restore stable throughput across services."

// isolateGitConfig keeps the developer's global/system git config (signing,
// identity) out of the test repos.
func isolateGitConfig(t *testing.T) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
}

func writeRawArticle(t *testing.T, root, name, body string) string {
	t.Helper()
	rawDir := filepath.Join(root, "raw", "articles")
	if err := os.MkdirAll(rawDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "wiki"), 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(rawDir, name)
	if err := os.WriteFile(path, []byte("---\ntitle: "+name+"\n---\n\n"+body+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func cloneAs(t *testing.T, remote, dir, email string) {
	t.Helper()
	gitRun(t, filepath.Dir(dir), "clone", "-q", remote, dir)
	gitRun(t, dir, "config", "user.email", email)
	gitRun(t, dir, "config", "user.name", email)
}

// writeTeamConfig marks root as a team KB and keeps trust records out of
// the shared test HOME.
func writeTeamConfig(t *testing.T, root string) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if err := os.WriteFile(filepath.Join(root, "scribe.yaml"), []byte("team: true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// initOwnerKB is a git KB whose machine identity is me@example.com.
func initOwnerKB(t *testing.T, team bool) string {
	t.Helper()
	isolateGitConfig(t)
	root := t.TempDir()
	gitRun(t, root, "init", "-q", "-b", "main")
	gitRun(t, root, "config", "user.email", "me@example.com")
	gitRun(t, root, "config", "user.name", "Me")
	if team {
		writeTeamConfig(t, root)
	} else if err := os.WriteFile(filepath.Join(root, "scribe.yaml"), []byte("default_model: sonnet\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, root, "add", "-A")
	gitRun(t, root, "commit", "-q", "-m", "init")
	return root
}

// commitAs commits the index as email, dated age ago.
func commitAs(t *testing.T, dir, email string, age time.Duration, msg string, extra ...string) {
	t.Helper()
	when := time.Now().Add(-age).Format(time.RFC3339)
	args := append([]string{"commit", "-q", "-m", msg}, extra...)
	cmd := exec.CommandContext(context.Background(), "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=x", "GIT_AUTHOR_EMAIL="+email, "GIT_AUTHOR_DATE="+when,
		"GIT_COMMITTER_NAME=x", "GIT_COMMITTER_EMAIL="+email, "GIT_COMMITTER_DATE="+when)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v\n%s", err, out)
	}
}

// runContextualize runs the raw pass with a fresh stub and returns the
// number of LLM calls.
func runContextualize(t *testing.T, root string) int {
	t.Helper()
	stub := &stubLLM{DefaultReply: ownerTestReply}
	installStubLLM(t, stub)
	if err := contextualizeRawArticles(root, 0, "haiku", false, false); err != nil {
		t.Fatal(err)
	}
	return len(stub.Calls())
}

// TestContextualizeRawArticles_OnlyOwnArticles: in a team KB the machine
// that added a raw article contextualizes it; a teammate's clone skips it
// after pulling, so the two machines never write competing auto blocks. A
// file not yet committed is always this machine's.
func TestContextualizeRawArticles_OnlyOwnArticles(t *testing.T) {
	isolateGitConfig(t)
	base := t.TempDir()
	remote := filepath.Join(base, "remote.git")
	gitRun(t, base, "init", "-q", "--bare", "-b", "main", remote)

	cloneA := filepath.Join(base, "a")
	cloneAs(t, remote, cloneA, "alice@example.com")
	writeTeamConfig(t, cloneA)
	pathA := writeRawArticle(t, cloneA, "from-a.md", "Alpha body.")
	gitRun(t, cloneA, "add", "-A")
	gitRun(t, cloneA, "commit", "-q", "-m", "add from-a")
	gitRun(t, cloneA, "push", "-q", "origin", "HEAD:main")

	cloneB := filepath.Join(base, "b")
	cloneAs(t, remote, cloneB, "Bob@Example.com")
	pathBShared := filepath.Join(cloneB, "raw", "articles", "from-a.md")
	pathBLocal := writeRawArticle(t, cloneB, "b-local.md", "Bravo body, not committed yet.")

	stub := &stubLLM{DefaultReply: ownerTestReply}
	installStubLLM(t, stub)

	// A (after its push) owns from-a.md.
	if err := contextualizeRawArticles(cloneA, 0, "haiku", false, false); err != nil {
		t.Fatal(err)
	}
	if n := len(stub.Calls()); n != 1 {
		t.Fatalf("clone A: LLM called %d times, want 1", n)
	}
	if !fileHasMarker(pathA, retrievalContextMarker) {
		t.Error("clone A did not contextualize the article it added")
	}

	// B skips A's article and contextualizes only its own uncommitted file.
	before, err := os.ReadFile(pathBShared)
	if err != nil {
		t.Fatal(err)
	}
	if err := contextualizeRawArticles(cloneB, 0, "haiku", false, false); err != nil {
		t.Fatal(err)
	}
	if n := len(stub.Calls()); n != 2 {
		t.Fatalf("after clone B: LLM called %d times in total, want 2", n)
	}
	after, err := os.ReadFile(pathBShared)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Error("clone B rewrote an article that clone A added")
	}
	if !fileHasMarker(pathBLocal, retrievalContextMarker) {
		t.Error("clone B did not contextualize its own uncommitted article")
	}
}

// TestContextualizeRawArticles_SoloKBContextualizesAll: only team KBs are
// gated. A solo KB has no teammate to conflict with, so an article
// committed under another email (an old identity, another of the owner's
// machines) is still contextualized.
func TestContextualizeRawArticles_SoloKBContextualizesAll(t *testing.T) {
	root := initOwnerKB(t, false)
	path := writeRawArticle(t, root, "old-identity.md", "Body under an old email.")
	gitRun(t, root, "add", "-A")
	commitAs(t, root, "old@example.com", 0, "add")

	if n := runContextualize(t, root); n != 1 {
		t.Fatalf("LLM called %d times, want 1", n)
	}
	if !fileHasMarker(path, retrievalContextMarker) {
		t.Error("solo KB skipped an article committed under another email")
	}
}

// TestContextualizeRawArticles_TakesOverOldArticles: a teammate's article
// left unmarked for over a week (they left, or changed email) is taken over;
// a fresh one stays theirs.
func TestContextualizeRawArticles_TakesOverOldArticles(t *testing.T) {
	root := initOwnerKB(t, true)
	oldPath := writeRawArticle(t, root, "old.md", "Added long ago by a teammate.")
	gitRun(t, root, "add", "-A")
	commitAs(t, root, "gone@example.com", 8*24*time.Hour, "add old")
	freshPath := writeRawArticle(t, root, "fresh.md", "Added today by a teammate.")
	gitRun(t, root, "add", "-A")
	commitAs(t, root, "mate@example.com", time.Hour, "add fresh")

	if n := runContextualize(t, root); n != 1 {
		t.Fatalf("LLM called %d times, want 1", n)
	}
	if !fileHasMarker(oldPath, retrievalContextMarker) {
		t.Error("an article unmarked for over 7 days was not taken over")
	}
	if fileHasMarker(freshPath, retrievalContextMarker) {
		t.Error("a teammate's fresh article was contextualized")
	}
}

// TestContextualizeRawArticles_AuthorEmailDecides: commits are authored with
// author.email when it is set, so ownership must compare against it rather
// than user.email.
func TestContextualizeRawArticles_AuthorEmailDecides(t *testing.T) {
	root := initOwnerKB(t, true)
	path := writeRawArticle(t, root, "mine.md", "Committed under my author email.")
	gitRun(t, root, "add", "-A")
	commitAs(t, root, "work@example.com", 0, "add")
	gitRun(t, root, "config", "author.email", "work@example.com")

	if n := runContextualize(t, root); n != 1 {
		t.Fatalf("LLM called %d times, want 1", n)
	}
	if !fileHasMarker(path, retrievalContextMarker) {
		t.Error("article authored with this machine's author.email was skipped")
	}
}

// TestContextualizeRawArticles_NoEmailContextualizesAll: without an author
// email there is no owner to compare, so today's behavior stays.
func TestContextualizeRawArticles_NoEmailContextualizesAll(t *testing.T) {
	isolateGitConfig(t)
	root := t.TempDir()
	writeTeamConfig(t, root)
	gitRun(t, root, "init", "-q", "-b", "main")
	gitRun(t, root, "config", "user.useConfigOnly", "true")
	path := writeRawArticle(t, root, "other.md", "Body from someone else.")
	gitRun(t, root, "add", "-A")
	commitAs(t, root, "other@example.com", 0, "add")

	if n := runContextualize(t, root); n != 1 {
		t.Fatalf("LLM called %d times, want 1", n)
	}
	if !fileHasMarker(path, retrievalContextMarker) {
		t.Error("article was not contextualized with no author email set")
	}
}

// TestContextualizeRawArticles_NoGitContextualizesAll: a KB that is not a
// git repo, or has no commit yet, shares no history, so every article is
// contextualized and the run is not marked degraded.
func TestContextualizeRawArticles_NoGitContextualizesAll(t *testing.T) {
	for _, tc := range []struct {
		name string
		git  bool
	}{{"not a repo", false}, {"no commits", true}} {
		t.Run(tc.name, func(t *testing.T) {
			isolateGitConfig(t)
			// An identity, so only the missing history can explain owning all.
			if err := os.WriteFile(os.Getenv("GIT_CONFIG_GLOBAL"), []byte("[user]\n\temail = me@example.com\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			resetRunOutcome()
			t.Cleanup(resetRunOutcome)
			root := t.TempDir()
			writeTeamConfig(t, root)
			if tc.git {
				gitRun(t, root, "init", "-q", "-b", "main")
			}
			path := writeRawArticle(t, root, "solo.md", "Body in a KB with no shared history.")

			if n := runContextualize(t, root); n != 1 {
				t.Fatalf("LLM called %d times, want 1", n)
			}
			if !fileHasMarker(path, retrievalContextMarker) {
				t.Error("article was not contextualized")
			}
			if phases, _ := degradedPhases(); len(phases) != 0 {
				t.Errorf("run marked degraded: %v", phases)
			}
		})
	}
}

// TestContextualizeRawArticles_UnrecordedAddNotOwned: a tracked file with no
// add record (here: introduced by a merge commit) is nobody's until the
// takeover age, while a staged file not yet in HEAD is still this machine's.
func TestContextualizeRawArticles_UnrecordedAddNotOwned(t *testing.T) {
	root := initOwnerKB(t, true)
	gitRun(t, root, "checkout", "-q", "-b", "side")
	writeRawArticle(t, root, "side.md", "From the side branch.")
	gitRun(t, root, "add", "-A")
	commitAs(t, root, "me@example.com", 0, "side")
	gitRun(t, root, "checkout", "-q", "main")
	gitRun(t, root, "merge", "-q", "--no-ff", "--no-commit", "side")
	mergedPath := writeRawArticle(t, root, "merged.md", "Introduced by the merge commit itself.")
	gitRun(t, root, "add", "-A")
	commitAs(t, root, "me@example.com", 0, "merge side")
	stagedPath := writeRawArticle(t, root, "staged.md", "Staged, not committed.")
	gitRun(t, root, "add", "-A")

	runContextualize(t, root)
	if fileHasMarker(mergedPath, retrievalContextMarker) {
		t.Error("a fresh file with no add record was contextualized")
	}
	if !fileHasMarker(stagedPath, retrievalContextMarker) {
		t.Error("a staged file not yet in HEAD was skipped")
	}
}

// TestContextualizeRawArticles_ShallowCloneNotOwned: in a shallow clone the
// boundary commit appears to add every file, so its author must not make
// this machine the owner of a teammate's article.
func TestContextualizeRawArticles_ShallowCloneNotOwned(t *testing.T) {
	isolateGitConfig(t)
	base := t.TempDir()
	src := filepath.Join(base, "src")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	gitRun(t, src, "init", "-q", "-b", "main")
	writeTeamConfig(t, src)
	writeRawArticle(t, src, "alice.md", "Alice added this.")
	gitRun(t, src, "add", "-A")
	commitAs(t, src, "alice@example.com", time.Hour, "alice")
	if err := os.WriteFile(filepath.Join(src, "note.txt"), []byte("bob\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, src, "add", "-A")
	commitAs(t, src, "bob@example.com", 0, "bob")

	clone := filepath.Join(base, "bob")
	gitRun(t, base, "clone", "-q", "--depth", "1", "file://"+src, clone)
	gitRun(t, clone, "config", "user.email", "bob@example.com")

	if n := runContextualize(t, clone); n != 0 {
		t.Fatalf("LLM called %d times in a shallow clone, want 0", n)
	}
}

func TestParseRawArticleAdders_NewestAddWins(t *testing.T) {
	out := "\x01new@example.com\x01200\x00\nre-added.md\x00\x01old@example.com\x01100\x00\nre-added.md\x00only old.md\x00"
	got := parseRawArticleAdders([]byte(out))
	if len(got) != 2 ||
		got["re-added.md"] != (rawArticleAdd{author: "new@example.com", at: time.Unix(200, 0)}) ||
		got["only old.md"] != (rawArticleAdd{author: "old@example.com", at: time.Unix(100, 0)}) {
		t.Errorf("got %v", got)
	}
}

// TestRawArticleOwners_CaseFold: on a case-insensitive filesystem the name
// on disk can differ in case from HEAD; it is still the committed file.
func TestRawArticleOwners_CaseFold(t *testing.T) {
	now := time.Now()
	o := &rawArticleOwners{
		email:      "me@example.com",
		now:        now,
		adds:       map[string]rawArticleAdd{"foo.md": {author: "mate@example.com", at: now}},
		firstTouch: func(string) time.Time { return now },
	}
	o.setCommitted([]string{"foo.md"})
	if o.owns("Foo.md") {
		t.Error("a case-variant of a teammate's committed file counted as uncommitted")
	}
	if !o.owns("new.md") {
		t.Error("an uncommitted file was not owned")
	}
}
