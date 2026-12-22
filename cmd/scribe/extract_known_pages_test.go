package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeKnownPage(t *testing.T, root, rel, front, body string) {
	t.Helper()
	abs := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte("---\n"+front+"\n---\n\n"+body+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeRepoFile(t *testing.T, repo, name, body string) {
	t.Helper()
	abs := filepath.Join(repo, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The model must see which pages exist: the closest ones by title, the
// project's own first, and nothing superseded or off topic.
func TestKnownPagesBlockListsClosestPages(t *testing.T) {
	root := t.TempDir()
	proj := t.TempDir()
	writeKnownPage(t, root, "solutions/macos-signing-tcc.md", "title: Developer ID signing preserves macOS TCC grants", "x")
	writeKnownPage(t, root, "solutions/macos-signing-tcc-own.md", "title: Developer ID signing preserves macOS TCC grants\nsources: [\""+proj+"/CLAUDE.md\"]", "x")
	writeKnownPage(t, root, "solutions/old-tcc.md", "title: macOS TCC grants\nstatus: superseded", "x")
	writeKnownPage(t, root, "patterns/oban-unique-jobs.md", "title: Oban unique jobs", "x")
	writeKnownPage(t, root, "projects/myproj/overview.md", "title: MyProj", "Current overview text.")

	got := knownPagesBlock(root, &ProjectEntry{Path: proj}, "MyProj",
		"Developer ID signing on macOS keeps the TCC grants.", 4000)
	own, other := strings.Index(got, "macos-signing-tcc-own.md"), strings.Index(got, "`solutions/macos-signing-tcc.md`")
	if own < 0 || other < 0 || own > other {
		t.Fatalf("want both signing pages, the project's own first:\n%s", got)
	}
	for _, bad := range []string{"old-tcc", "oban"} {
		if strings.Contains(got, bad) {
			t.Errorf("%s must not be listed:\n%s", bad, got)
		}
	}
	if !strings.Contains(got, "### EXISTING OVERVIEW: projects/myproj/overview.md") || !strings.Contains(got, "Current overview text.") {
		t.Errorf("overview missing:\n%s", got)
	}
	if small := knownPagesBlock(root, &ProjectEntry{Path: proj}, "MyProj", "Developer ID signing macOS TCC grants", 200); len(small) > 200 {
		t.Errorf("block must stay in its budget, got %d chars", len(small))
	}
}

// An incremental extraction sends the change, not the standing docs, and
// a long file as its diff: the edit in the middle must reach the model.
func TestGatherExtractFilesSendsTheChange(t *testing.T) {
	repo := t.TempDir()
	gitInitKB(t, repo)
	filler := strings.Repeat("old standing line\n", 400)
	writeRepoFile(t, repo, "README.md", filler+"MIDDLE\n"+filler)
	writeRepoFile(t, repo, "CLAUDE.md", "standing guide\n")
	writeRepoFile(t, repo, "docs/old.md", "old doc\n")
	gitRun(t, repo, "add", "-A")
	gitRun(t, repo, "commit", "-q", "-m", "one")
	entry := &ProjectEntry{Name: "p", Path: repo, LastSHA: gitSHA(repo), LastExtracted: time.Now().UTC().Format(time.RFC3339)}
	writeRepoFile(t, repo, "README.md", filler+"MIDDLE CHANGED\n"+filler)
	gitRun(t, repo, "add", "-A")
	gitRun(t, repo, "commit", "-q", "-m", "two")

	changed := projectChangedFiles(entry, extractScanPatterns)
	got := gatherExtractFiles(t.TempDir(), extractJob{entry: entry, changed: changed}, filepath.Join(repo, "no-drops"), 1000, 100000).text
	if !strings.Contains(got, "### CHANGED (diff): README.md") || !strings.Contains(got, "+MIDDLE CHANGED") {
		t.Fatalf("want the README diff:\n%.600s", got)
	}
	if strings.Contains(got, "standing guide") || strings.Contains(got, "old doc") {
		t.Fatalf("unchanged docs must stay out of an incremental extraction:\n%.600s", got)
	}
	full := gatherExtractFiles(t.TempDir(), extractJob{entry: entry, changed: changed, full: true}, filepath.Join(repo, "no-drops"), 1000, 100000).text
	for _, want := range []string{"### CLAUDE.md", "### README.md", "### DOC: docs/old.md"} {
		if !strings.Contains(full, want) {
			t.Errorf("full extraction misses %s", want)
		}
	}
	if strings.Contains(full, "CHANGED: README.md") {
		t.Error("README sent twice")
	}
}

// After a rebase last_sha is gone and git diff fails. That is not "no
// changes": the commits since the last extraction still count.
func TestProjectChangedFilesSurvivesLostCommit(t *testing.T) {
	repo := t.TempDir()
	gitInitKB(t, repo)
	writeRepoFile(t, repo, "notes.md", "a\n")
	gitRun(t, repo, "add", "-A")
	gitRun(t, repo, "commit", "-q", "-m", "one")
	entry := &ProjectEntry{
		Name: "p", Path: repo, LastSHA: strings.Repeat("ab", 20),
		LastExtracted: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339),
	}
	if got := projectChangedFiles(entry, extractScanPatterns); len(got) != 1 || filepath.Base(got[0]) != "notes.md" {
		t.Fatalf("want notes.md, got %v", got)
	}
	entry.LastExtracted = time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	if got := projectChangedFiles(entry, extractScanPatterns); len(got) != 0 {
		t.Fatalf("want nothing after the last extraction, got %v", got)
	}
}

// Commits that touch no scanned file cost no model call and move the
// marker on; first, forced and drop-carrying extractions still run.
func TestSettleUnchanged(t *testing.T) {
	root := t.TempDir()
	repo := t.TempDir()
	gitInitKB(t, repo)
	writeRepoFile(t, repo, "main.go", "package main\n")
	gitRun(t, repo, "add", "-A")
	gitRun(t, repo, "commit", "-q", "-m", "one")
	entry := &ProjectEntry{Name: "p", Path: repo, LastSHA: strings.Repeat("ab", 20)}
	m := &Manifest{path: filepath.Join(root, "projects.json"), Projects: map[string]*ProjectEntry{repo: entry}}
	jobs := []extractJob{{entry: entry}}

	if got := (&SyncCmd{Force: true}).settleUnchanged(root, m, jobs); len(got) != 1 || !got[0].full {
		t.Fatalf("a forced extraction must run in full, got %+v", got)
	}
	if got := (&SyncCmd{DryRun: true}).settleUnchanged(root, m, jobs); len(got) != 0 || entry.LastSHA == gitSHA(repo) {
		t.Fatalf("a dry run must not move the marker, got %+v sha %s", got, entry.LastSHA)
	}
	if got := (&SyncCmd{}).settleUnchanged(root, m, jobs); len(got) != 0 || entry.LastSHA != gitSHA(repo) {
		t.Fatalf("want the job settled and the marker at HEAD, got %+v sha %s", got, entry.LastSHA)
	}
	writeDrop(t, dropStagingDir(root, "p"), "a.md", "x")
	if got := (&SyncCmd{}).settleUnchanged(root, m, jobs); len(got) != 1 {
		t.Fatal("staged drops are work")
	}
	if got := (&SyncCmd{}).settleUnchanged(root, m, []extractJob{{entry: &ProjectEntry{Name: "new", Path: repo}}}); len(got) != 1 || !got[0].full {
		t.Fatalf("a first extraction must run in full, got %+v", got)
	}
}

// A refused page is kept, and an append to the shown page goes through.
func TestExtractEnvelope_RefusedPageIsSaved(t *testing.T) {
	root := stubHarnessKB(t, denseAbsorbYAML)
	writeKnownPage(t, root, "solutions/known.md", "title: Known Small Project", "Curated.")
	stub := &stubLLM{DefaultReply: `{"version":2,"entity":"extract-p","actions":[{"op":"create","path":"solutions/known.md","content":"---\ntitle: Known\n---\n\nNew text."},{"op":"append","path":"solutions/known.md","content":"## Update\n\nFresh fact."}],"meta":[{"op":"log_append","line":"x"}]}`}
	if _, _, err := runExtractInKB(t, stub, root); err != nil {
		t.Fatal(err)
	}
	if p := stub.Calls()[0].Prompt; !strings.Contains(p, "- `solutions/known.md`: Known Small Project") {
		t.Fatal("prompt must list the existing page")
	}
	page, _ := os.ReadFile(filepath.Join(root, "solutions", "known.md"))
	if !strings.Contains(string(page), "Curated.") || !strings.Contains(string(page), "Fresh fact.") || strings.Contains(string(page), "New text.") {
		t.Fatalf("page must keep its text and take only the append:\n%s", page)
	}
	saved, _ := filepath.Glob(filepath.Join(root, "output", "refused-pages", "*", "*solutions__known.md.txt"))
	if len(saved) != 1 {
		t.Fatalf("want the refused text saved once, got %v", saved)
	}
	if data, _ := os.ReadFile(saved[0]); !strings.Contains(string(data), "New text.") {
		t.Fatalf("saved file lacks the refused text: %s", data)
	}
	// A dry run writes nothing.
	dry := t.TempDir()
	writeKnownPage(t, dry, "solutions/known.md", "title: Known", "Curated.")
	opts := entityWriterApplyOptions()
	opts.DryRun = true
	env := WikiActionEnvelope{Actions: []WikiAction{{Op: "create", Path: "solutions/known.md", Content: "---\ntitle: Known\n---\n\nNew."}}}
	if _, err := applyWikiActions(dry, env, opts); err != nil {
		t.Fatal(err)
	}
	if dirExists(filepath.Join(dry, "output")) {
		t.Fatal("dry run must not save refused pages")
	}
}

func TestAppendToFileKeepsHeadingOnItsOwnLine(t *testing.T) {
	for _, tc := range []struct{ name, old, add, want string }{
		{"no final newline", "last line.", "## New\n", "last line.\n\n## New\n"},
		{"final newline", "last line.\n", "## New\n", "last line.\n\n## New\n"},
		{"blank line already there", "last line.\n\n", "## New\n", "last line.\n\n## New\n"},
		{"content brings its own blank line", "last line.\n", "\n## New\n", "last line.\n\n## New\n"},
		{"plain text", "- a\n", "- b\n", "- a\n- b\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "p.md")
			if err := os.WriteFile(p, []byte(tc.old), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := appendToFile(p, tc.add); err != nil {
				t.Fatal(err)
			}
			got, _ := os.ReadFile(p)
			if string(got) != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}
