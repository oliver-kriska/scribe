package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alecthomas/kong"
)

// mergeBothWays runs mergeKBFile in both argument orders and fails the
// test unless they agree: two machines merging the same conflict from
// opposite sides must converge on one result.
func mergeBothWays(t *testing.T, rel, base, a, b string) (string, specialFileClass, bool) {
	t.Helper()
	ab, class, okAB := mergeKBFile(rel, []byte(base), []byte(a), []byte(b))
	ba, _, okBA := mergeKBFile(rel, []byte(base), []byte(b), []byte(a))
	if okAB != okBA {
		t.Fatalf("%s: resolved differs by order: ab=%v ba=%v", rel, okAB, okBA)
	}
	if okAB && !bytes.Equal(ab, ba) {
		t.Fatalf("%s: merge is not symmetric\n--- a,b ---\n%s\n--- b,a ---\n%s", rel, ab, ba)
	}
	return string(ab), class, okAB
}

func TestSpecialFileFor_Classes(t *testing.T) {
	cases := []struct {
		rel  string
		want specialFileClass
		ok   bool
	}{
		{"decisions/x.md", classArticle, true},
		{"wiki/sub/deep.md", classArticle, true},
		{"projects/alpha/overview.md", classArticle, true},
		{"projects/alpha/learnings.md", classAppendOnly, true},
		{"projects/alpha/decisions-log.md", classAppendOnly, true},
		{"wiki/_unfetched-links.md", classAppendOnly, true},
		{"log.md", classAppendOnly, true},
		{"raw/articles/2026-11-09-x.md", classRawArticle, true},
		{"wiki/_index.md", classDerivedRegenerable, true},
		{"scripts/extraction-ledger.json", classSemanticMerge, true},
		{"scripts/projects.json", classMachineLocal, true},
		{"README.md", "", false},
		{"decisions/x.json", "", false},
		{"raw/articles/sub/x.md", "", false},
	}
	for _, c := range cases {
		spec, ok := specialFileFor(c.rel)
		if ok != c.ok || (ok && spec.Class != c.want) {
			t.Errorf("specialFileFor(%q) = (%q, %v), want (%q, %v)", c.rel, spec.Class, ok, c.want, c.ok)
		}
	}
}

func TestMergeArticle(t *testing.T) {
	base := "---\ntitle: X\nupdated: 2026-11-01\nrelated: [\"[[A]]\"]\n---\n# X\n\nline one\nline two\n"
	cases := []struct {
		name, base, a, b string
		want             []string // substrings that must appear
		absent           []string
	}{
		{
			name: "related lists union, base order first, wikilinks deduped",
			base: base,
			a:    "---\ntitle: X\nupdated: 2026-11-01\nrelated: [\"[[A]]\", \"[[B]]\"]\n---\n# X\n\nline one\nline two\n",
			b:    "---\ntitle: X\nupdated: 2026-11-01\nrelated: [\"[[A]]\", \"[[c]]\", \"[[b]]\"]\n---\n# X\n\nline one\nline two\n",
			want: []string{"[[A]]", "[[B]]", "[[c]]"},
		},
		{
			name: "later updated wins",
			base: base,
			a:    strings.Replace(base, "2026-11-01", "2026-11-09", 1),
			b:    strings.Replace(base, "2026-11-01", "2026-11-12", 1) + "extra\n",
			want: []string{"updated: 2026-11-12", "extra"},
		},
		{
			name: "scalar changed on one side wins",
			base: base,
			a:    strings.Replace(base, "title: X", "title: Y", 1),
			b:    base + "tail from b\n",
			want: []string{"title: Y", "tail from b"},
		},
		{
			name: "bodies edited in different places merge cleanly",
			base: base,
			a:    strings.Replace(base, "line one", "line ONE", 1),
			b:    strings.Replace(base, "line two", "line TWO", 1),
			want: []string{"line ONE", "line TWO"},
		},
		{
			name:   "same line edited both sides: keep one, append the other as a dated section",
			base:   base,
			a:      strings.Replace(base, "line one", "alice wrote this", 1),
			b:      strings.Replace(base, "line one", "bob wrote this", 1),
			want:   []string{"alice wrote this", "bob wrote this", "## Merged from another machine ("},
			absent: []string{"<<<<<<<", ">>>>>>>"},
		},
		{
			name:   "no frontmatter at all still merges bodies",
			base:   "base\n",
			a:      "alice version\n",
			b:      "bob version\n",
			want:   []string{"alice version", "bob version", "## Merged from another machine ("},
			absent: []string{"<<<<<<<"},
		},
		{
			name: "add/add with empty base",
			base: "",
			a:    "---\ntitle: X\n---\nsame\n",
			b:    "---\ntitle: X\n---\nsame\n",
			want: []string{"same"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, class, ok := mergeBothWays(t, "decisions/x.md", c.base, c.a, c.b)
			if !ok || class != classArticle {
				t.Fatalf("not resolved as article: ok=%v class=%q", ok, class)
			}
			for _, w := range c.want {
				if !strings.Contains(got, w) {
					t.Errorf("missing %q in:\n%s", w, got)
				}
			}
			for _, w := range c.absent {
				if strings.Contains(got, w) {
					t.Errorf("unexpected %q in:\n%s", w, got)
				}
			}
		})
	}
}

func TestMergeArticle_ListUnionDedupesNormalizedLinks(t *testing.T) {
	base := "---\nrelated:\n  - \"[[A]]\"\n---\nbody\n"
	a := "---\nrelated:\n  - \"[[A]]\"\n  - \"[[New One]]\"\n---\nbody\n"
	b := "---\nrelated:\n  - \"[[A]]\"\n  - \"[[new one]]\"\n  - \"[[Other]]\"\n---\nbody\n"
	got, _, _ := mergeBothWays(t, "decisions/x.md", base, a, b)
	if n := strings.Count(strings.ToLower(got), "[[new one]]"); n != 1 {
		t.Errorf("normalized duplicate kept %d times:\n%s", n, got)
	}
	if !strings.Contains(got, "[[Other]]") {
		t.Errorf("union lost [[Other]]:\n%s", got)
	}
	if strings.Index(got, "[[A]]") > strings.Index(strings.ToLower(got), "[[new one]]") {
		t.Errorf("base item must come first:\n%s", got)
	}
}

func TestMergeArticle_DatedSectionNotDuplicated(t *testing.T) {
	base := "base line\n"
	a := "alice line\n"
	b := "bob line\n"
	once, _, _ := mergeBothWays(t, "decisions/x.md", base, a, b)
	// Merging the merged result against b again must not append b twice.
	twice, _, _ := mergeBothWays(t, "decisions/x.md", base, once, b)
	if strings.Count(twice, "bob line") != 1 {
		t.Errorf("other side's text appended twice:\n%s", twice)
	}
}

// TestMergeArticle_DuplicateAbsorb: two machines absorbed the same raw
// article before either pulled (add/add, no base). Each page cites the raw
// file by its own machine's absolute path and has its own title, so the
// field merge would stop on title. One page is kept whole (#194).
func TestMergeArticle_DuplicateAbsorb(t *testing.T) {
	pageA := "---\ntitle: Alpha Wording\ncontributor: machine-a\nsources: [/home/a/kb/raw/articles/2026-12-01-topic.md]\nrelated: [\"[[One]]\"]\n---\nalpha body\n"
	pageB := "---\ntitle: Beta Wording\ncontributor: machine-b\nsources:\n  - /Users/b/kb/raw/articles/2026-12-01-topic.md\nrelated: [\"[[Two]]\"]\n---\nbeta body\n"
	got, class, ok := mergeBothWays(t, "wiki/topic.md", "", pageA, pageB)
	if !ok || class != classArticle {
		t.Fatalf("duplicate absorb not resolved: ok=%v class=%q", ok, class)
	}
	if got != pageA && got != pageB {
		t.Errorf("want one side kept whole, got:\n%s", got)
	}

	// Same path, but the pages came from different raw articles: not a
	// duplicate, so the human-owned title conflict stands.
	other := strings.Replace(pageB, "2026-12-01-topic.md", "2026-12-02-other.md", 1)
	if _, _, ok := mergeBothWays(t, "wiki/topic.md", "", pageA, other); ok {
		t.Error("pages from different raw articles must not resolve as a duplicate")
	}

	// A URL with a /raw/ segment is not a raw article: no match.
	urlA := strings.Replace(pageA, "/home/a/kb/raw/articles/2026-12-01-topic.md", "https://github.com/x/one/raw/main/README.md", 1)
	urlB := strings.Replace(pageB, "/Users/b/kb/raw/articles/2026-12-01-topic.md", "https://github.com/y/two/raw/main/README.md", 1)
	if _, _, ok := mergeBothWays(t, "wiki/topic.md", "", urlA, urlB); ok {
		t.Error("URL sources with a /raw/ segment must not match as a raw article")
	}

	// `sources` written as a single string still matches.
	scalar := strings.Replace(pageB, "sources:\n  - /Users/b/kb/raw/articles/2026-12-01-topic.md", "sources: raw/articles/2026-12-01-topic.md", 1)
	if _, _, ok := mergeBothWays(t, "wiki/topic.md", "", pageA, scalar); !ok {
		t.Error("a scalar sources entry must match the list entry")
	}

	// A raw article is never merged this way: only articles.
	if _, _, ok := mergeKBFile("raw/articles/2026-12-01-topic.md", nil, []byte(pageA), []byte(pageB)); ok {
		t.Error("raw articles must not take the duplicate-absorb path")
	}

	// A later local commit that edits machine A's page, replayed onto the
	// page that won, is an ordinary merge: it resolves (no stuck pull), but
	// A's text lands in a merged section. Accepted: once per backlog.
	winner, loser := lexOrder(pageA, pageB)
	if _, _, ok := mergeKBFile("wiki/topic.md", []byte(loser), []byte(winner), []byte(loser+"later edit\n")); !ok {
		t.Error("a later edit to the dropped page must still resolve")
	}

	// With a base it is an ordinary edit/edit merge, not a duplicate absorb.
	if _, _, ok := mergeBothWays(t, "wiki/topic.md", pageA, pageA+"x\n", strings.Replace(pageA, "Alpha", "Gamma", 1)); !ok {
		t.Error("an edit/edit merge with a base must still resolve")
	}
}

func TestMergeRawArticle(t *testing.T) {
	fm := "---\ntitle: R\nsource: https://example.com\n---\n"
	body := "# R\n\nraw body\n"
	withAuto := func(p string) string {
		out, err := insertRetrievalContext(fm+body, p)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	t.Run("only the auto block differs: block that sorts first wins", func(t *testing.T) {
		got, class, ok := mergeBothWays(t, "raw/articles/r.md", fm+body, withAuto("Zulu context."), withAuto("Alpha context."))
		if !ok || class != classRawArticle {
			t.Fatalf("not resolved as raw article: ok=%v class=%q", ok, class)
		}
		if got != withAuto("Alpha context.") {
			t.Errorf("got:\n%s\nwant:\n%s", got, withAuto("Alpha context."))
		}
	})
	t.Run("one side added the block, the other edited the body", func(t *testing.T) {
		edited := fm + "# R\n\nraw body, fixed\n"
		got, _, ok := mergeBothWays(t, "raw/articles/r.md", fm+body, withAuto("Ctx."), edited)
		want, _ := insertRetrievalContext(edited, "Ctx.")
		if !ok || got != want {
			t.Errorf("got:\n%s\nwant:\n%s", got, want)
		}
	})
}

func TestMergeAppendOnly(t *testing.T) {
	got, class, ok := mergeBothWays(t, "projects/alpha/learnings.md", "# L\n", "# L\n- alice\n", "# L\n- bob\n")
	if !ok || class != classAppendOnly {
		t.Fatalf("ok=%v class=%q", ok, class)
	}
	for _, w := range []string{"- alice", "- bob"} {
		if !strings.Contains(got, w) {
			t.Errorf("missing %q:\n%s", w, got)
		}
	}
}

func TestMergeKBFile_UnclassifiedIsUnresolved(t *testing.T) {
	if _, _, ok := mergeKBFile("README.md", []byte("b\n"), []byte("x\n"), []byte("y\n")); ok {
		t.Error("an unclassified path must stay unresolved")
	}
	if _, _, ok := mergeKBFile("scripts/projects.json", []byte("{}"), []byte("{\"a\":1}"), []byte("{\"b\":1}")); ok {
		t.Error("machine-local files are never merged")
	}
}

func TestMergeFileCmd_WritesResultAndLeavesMarkersWhenUnresolved(t *testing.T) {
	dir := t.TempDir()
	write := func(name, s string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	cmd := MergeFileCmd{Base: write("o", "base\n"), Current: write("a", "alice\n"), Other: write("b", "bob\n"), Path: "decisions/x.md"}
	if err := cmd.Run(); err != nil {
		t.Fatalf("article merge must resolve: %v", err)
	}
	got, _ := os.ReadFile(cmd.Current)
	if !strings.Contains(string(got), "bob") || !strings.Contains(string(got), "alice") {
		t.Errorf("current not overwritten with the merge:\n%s", got)
	}

	cmd = MergeFileCmd{Base: write("o2", "base\n"), Current: write("a2", "alice\n"), Other: write("b2", "bob\n"), Path: "README.md"}
	if err := cmd.Run(); err == nil {
		t.Fatal("unclassified path must return an error (exit 1)")
	}
	got, _ = os.ReadFile(cmd.Current)
	if firstConflictMarkerLine(got) == 0 {
		t.Errorf("unresolved merge must leave git's usual conflict markers:\n%s", got)
	}
}

func TestStripRetrievalContext_InvertsInsert(t *testing.T) {
	orig := "---\ntitle: R\n---\n# R\n\nbody\n"
	with, err := insertRetrievalContext(orig, "Some context.")
	if err != nil {
		t.Fatal(err)
	}
	para, stripped := splitRetrievalContext(with)
	if stripped != orig || para != "Some context." {
		t.Errorf("strip(insert(x)) != x\npara=%q\nstripped=%q", para, stripped)
	}
	if p, s := splitRetrievalContext(orig); p != "" || s != orig {
		t.Errorf("no block: got (%q, %q)", p, s)
	}
}

func TestAbsorbContentSHA_IgnoresAutoBlock(t *testing.T) {
	dir := t.TempDir()
	plain := filepath.Join(dir, "a.md")
	ctx := filepath.Join(dir, "b.md")
	orig := "---\ntitle: R\n---\nbody\n"
	with, _ := insertRetrievalContext(orig, "Ctx.")
	_ = os.WriteFile(plain, []byte(orig), 0o644)
	_ = os.WriteFile(ctx, []byte(with), 0o644)
	full, stripped := absorbContentSHAs(ctx)
	plainFull, plainStripped := absorbContentSHAs(plain)
	if stripped != plainFull || plainStripped != plainFull {
		t.Errorf("stripped sha must equal the sha of the file without the block")
	}
	if full == stripped {
		t.Errorf("full sha must include the block")
	}
	log := AbsorbLog{"b.md": {SHA: plainFull}}
	if d := checkAbsorbDecisionDual(log, "b.md", full, stripped); d != absorbDecisionSkipSameContent {
		t.Errorf("an added auto block must not trigger re-absorb, got %v", d)
	}
	log = AbsorbLog{"b.md": {SHA: full}}
	if d := checkAbsorbDecisionDual(log, "b.md", full, stripped); d != absorbDecisionSkipSameContent {
		t.Errorf("a legacy full-file sha must still match, got %v", d)
	}
}

func TestEnsureMergeDriver_Idempotent(t *testing.T) {
	repo := initTestGitRepo(t, "Tester")
	defer stubMergeDriverCommand("/opt/scribe merge-file %O %A %B %P")()
	for range 2 {
		if err := ensureMergeDriver(repo); err != nil {
			t.Fatal(err)
		}
	}
	if got := runCmd(repo, "git", "config", "--get-all", "merge.scribe.driver"); got != "/opt/scribe merge-file %O %A %B %P" {
		t.Errorf("driver config = %q", got)
	}
}

func TestEnsureGitattributes_Idempotent(t *testing.T) {
	root := t.TempDir()
	_ = os.WriteFile(filepath.Join(root, ".gitattributes"), []byte("*.png binary\n"), 0o644)
	for range 2 {
		if _, err := ensureGitattributes(root); err != nil {
			t.Fatal(err)
		}
	}
	data, _ := os.ReadFile(filepath.Join(root, ".gitattributes"))
	s := string(data)
	if !strings.HasPrefix(s, "*.png binary\n") {
		t.Errorf("existing lines must be kept:\n%s", s)
	}
	if strings.Count(s, "*.md merge=scribe") != 1 || !strings.Contains(s, "scripts/extraction-ledger.json merge=scribe") {
		t.Errorf("unexpected .gitattributes:\n%s", s)
	}
	if strings.Contains(s, "dream-lease.json") {
		t.Errorf("the dream lease must stay with the rebase fallback (remote wins):\n%s", s)
	}
	if strings.Contains(s, "projects.json") {
		t.Errorf("machine-local files must not get the driver:\n%s", s)
	}
}

func TestGitAddWiki_NeverStagesConflictMarkers(t *testing.T) {
	root := initTestGitRepo(t, "Tester")
	writeKBFile(t, root, "decisions/ok.md", "---\ntitle: ok\n---\nfine\n")
	writeKBFile(t, root, "decisions/bad.md", "<<<<<<< HEAD\na\n=======\nb\n>>>>>>> x\n")
	gitAddWiki(root)
	staged := runCmd(root, "git", "diff", "--cached", "--name-only")
	if !strings.Contains(staged, "decisions/ok.md") || strings.Contains(staged, "decisions/bad.md") {
		t.Errorf("staged = %q", staged)
	}
}

func TestMergeDriverCheck(t *testing.T) {
	defer stubMergeDriverCommand("/opt/scribe merge-file %O %A %B %P")()
	repo := initTestGitRepo(t, "Tester")
	if _, ok := mergeDriverCheck(repo, false); ok {
		t.Error("solo KB without merge=scribe lines gets no row")
	}
	if row, _ := mergeDriverCheck(repo, true); row.Status != statusWarn {
		t.Errorf("team KB without .gitattributes lines: %+v", row)
	}
	if _, err := ensureGitattributes(repo); err != nil {
		t.Fatal(err)
	}
	commitAll(t, repo, "attrs")
	if row, _ := mergeDriverCheck(repo, true); row.Status != statusWarn || !strings.Contains(row.Detail, "not set") {
		t.Errorf("driver not configured: %+v", row)
	}
	if err := ensureMergeDriver(repo); err != nil {
		t.Fatal(err)
	}
	if row, _ := mergeDriverCheck(repo, true); row.Status != statusOK {
		t.Errorf("configured: %+v", row)
	}
}

func TestRelayMergeDriverLines_ReturnsGitLines(t *testing.T) {
	in := "Rebasing (1/1)\rmerge-file: article x.md resolved\nerror: could not apply abc\n"
	if got := relayMergeDriverLines(in); got != "Rebasing (1/1)\nerror: could not apply abc" {
		t.Errorf("got %q", got)
	}
}

// --- review of #162 ---

func writeTemp(t *testing.T, dir, name, s string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestMergeFileCmd_CleanTextMergeSucceeds: a path no merger handles (or
// one whose merger gives up) still merges cleanly when the edits are in
// different places. Exit 1 there would abort every sync on, say, the
// KB-root CLAUDE.md.
func TestMergeFileCmd_CleanTextMergeSucceeds(t *testing.T) {
	cases := []struct{ name, path, base, a, b string }{
		{"unclassified", "CLAUDE.md", "l1\nl2\nl3\nl4\nl5\n", "l1 alice\nl2\nl3\nl4\nl5\n", "l1\nl2\nl3\nl4\nl5 bob\n"},
		{
			"merger gives up", "decisions/x.md",
			"---\nk: [\na: 1\nm1: x\nm2: y\nm3: z\nc: 1\n---\nl1\nl2\nl3\nl4\n",
			"---\nk: [\na: 2\nm1: x\nm2: y\nm3: z\nc: 1\n---\nl1\nl2\nl3\nl4\n",
			"---\nk: [\na: 1\nm1: x\nm2: y\nm3: z\nc: 2\n---\nl1\nl2\nl3\nl4 bob\n",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			cmd := MergeFileCmd{Base: writeTemp(t, dir, "o", c.base), Current: writeTemp(t, dir, "a", c.a), Other: writeTemp(t, dir, "b", c.b), Path: c.path}
			if err := cmd.Run(); err != nil {
				t.Fatalf("clean text merge must succeed: %v", err)
			}
			got, _ := os.ReadFile(cmd.Current)
			if firstConflictMarkerLine(got) != 0 {
				t.Errorf("markers in a clean merge:\n%s", got)
			}
			if !strings.Contains(string(got), "alice") && !strings.Contains(string(got), "a: 2") {
				t.Errorf("current side lost:\n%s", got)
			}
			if !strings.Contains(string(got), "bob") {
				t.Errorf("other side lost:\n%s", got)
			}
		})
	}
}

func hasMergeMarker(s string) bool {
	for _, m := range []string{"<<<<<<<", ">>>>>>>", "|||||||", strings.Repeat("=", conflictMarkerSize)} {
		if strings.Contains(s, m) {
			return true
		}
	}
	return false
}

// TestMergeArticle_CRLFConflict: git merge-file writes CRLF markers for
// CRLF files; the parser must still see them.
func TestMergeArticle_CRLFConflict(t *testing.T) {
	base := "# T\r\n\r\nline\r\n\r\ntail\r\n"
	a := "# T\r\n\r\nalice\r\n\r\ntail\r\n"
	b := "# T\r\n\r\nbob\r\n\r\ntail\r\n"
	got, _, ok := mergeBothWays(t, "decisions/x.md", base, a, b)
	if !ok {
		t.Fatal("CRLF conflict must resolve")
	}
	if hasMergeMarker(got) || !strings.Contains(got, "alice") || !strings.Contains(got, "bob") || !strings.Contains(got, "tail") {
		t.Errorf("bad CRLF merge:\n%q", got)
	}
}

// TestMergeArticle_IgnoresDiff3ConflictStyle: merge.conflictStyle=diff3
// in the repo (git runs the driver from the repo root) must not change
// what mergeBody parses.
func TestMergeArticle_IgnoresDiff3ConflictStyle(t *testing.T) {
	for _, style := range []string{"diff3", "zdiff3"} {
		t.Run(style, func(t *testing.T) {
			repo := initTestGitRepo(t, "Tester")
			gitRun(t, repo, "config", "merge.conflictStyle", style)
			t.Chdir(repo)
			base := "# T\n\nline\n\nmiddle\n\ntail\n"
			a := "# T\n\nalice\n\nmiddle\n\ntail\n"
			b := "# T\n\nbob\n\nmiddle\n\ntail\n"
			got, _, ok := mergeBothWays(t, "decisions/x.md", base, a, b)
			if !ok {
				t.Fatal("conflict must resolve")
			}
			for _, w := range []string{"alice", "bob", "middle", "tail"} {
				if !strings.Contains(got, w) {
					t.Errorf("lost %q:\n%s", w, got)
				}
			}
			if hasMergeMarker(got) {
				t.Errorf("markers left:\n%s", got)
			}
		})
	}
}

func TestSplitConflictHunks_RefusesUnbalancedMarkers(t *testing.T) {
	open := strings.Repeat("<", conflictMarkerSize) + " primary\n"
	if _, _, ok := splitConflictHunks("a\n" + open + "x\n"); ok {
		t.Error("an unterminated conflict must be refused")
	}
	mid := strings.Repeat("=", conflictMarkerSize) + "\n"
	if _, _, ok := splitConflictHunks("a\n" + mid + "b\n"); ok {
		t.Error("a stray marker line must be refused")
	}
}

// TestMergeArticle_ListRemovalSticks: a base item one side removed stays
// removed; the union only adds what is new.
func TestMergeArticle_ListRemovalSticks(t *testing.T) {
	base := "---\nrelated:\n  - \"[[A]]\"\n  - \"[[B]]\"\n---\nbody\n"
	a := "---\nrelated:\n  - \"[[A]]\"\n---\nbody\n"
	b := "---\nrelated:\n  - \"[[A]]\"\n  - \"[[B]]\"\n  - \"[[C]]\"\n---\nbody\n"
	got, _, ok := mergeBothWays(t, "decisions/x.md", base, a, b)
	if !ok {
		t.Fatal("must resolve")
	}
	if strings.Contains(got, "[[B]]") {
		t.Errorf("removed item came back:\n%s", got)
	}
	if !strings.Contains(got, "[[A]]") || !strings.Contains(got, "[[C]]") {
		t.Errorf("union lost an item:\n%s", got)
	}
}

// TestMergeArticle_BrokenFrontmatterFallsBack: a broken fence on one
// side must not read as "no frontmatter" and delete every key.
func TestMergeArticle_BrokenFrontmatterFallsBack(t *testing.T) {
	base := "---\ntitle: X\ntags: [a]\n---\nbody\n"
	b := "---\ntitle: X\ntags: [a, b]\n---\nbody\n"
	for name, a := range map[string]string{
		"no closing fence": "---\ntitle: X\ntags: [a]\nbody edited\n",
		"loose fence":      "---\ntitle: X\ntags: [a]\n----\nbody edited\n",
		"frontmatter gone": "body edited\n",
	} {
		t.Run(name, func(t *testing.T) {
			if got, _, ok := mergeBothWays(t, "decisions/x.md", base, a, b); ok {
				t.Errorf("must fall back to a conflict, got:\n%s", got)
			}
		})
	}
}

// TestMergeBody_SubstringIsNotAlreadyPresent: the other side's hunk is
// dropped only when it is already in the body as whole lines.
func TestMergeBody_SubstringIsNotAlreadyPresent(t *testing.T) {
	got, _, ok := mergeBothWays(t, "decisions/x.md", "x\n", "alpha bob\n", "bob\n")
	if !ok {
		t.Fatal("must resolve")
	}
	if !strings.Contains(got, "alpha bob") || !strings.Contains(got, "\nbob\n") {
		t.Errorf("an edit matching text elsewhere was dropped:\n%s", got)
	}
}

// TestMergeAppendOnly_RollingEntries: write --rolling prepends entries
// after the frontmatter on both machines; both entries survive whole
// (blank lines and --- separators included) and an archived entry
// stays gone.
func TestMergeAppendOnly_RollingEntries(t *testing.T) {
	fm := "---\ntitle: \"Alpha Learnings\"\nrolling: true\n---\n\n"
	entry := func(date, title, body string) string {
		return "## " + date + " | " + title + "\n\n" + body + "\n\n---\n\n"
	}
	old := entry("2026-01-01", "Old", "old body")
	archived := entry("2025-12-01", "Archived", "archived body")
	base := fm + old + archived
	alice := entry("2026-02-01", "Alice", "alice body\n\nsecond para")
	bob := entry("2026-02-02", "Bob", "bob body\n\nsecond para")
	a := fm + alice + old + archived
	b := fm + bob + old // bob's side archived the oldest entry
	got, class, ok := mergeBothWays(t, "projects/alpha/learnings.md", base, a, b)
	if !ok || class != classAppendOnly {
		t.Fatalf("ok=%v class=%q", ok, class)
	}
	for _, w := range []string{alice, bob, old} {
		if !strings.Contains(got, w) {
			t.Errorf("entry not kept whole:\n%q\nin:\n%s", w, got)
		}
	}
	if strings.Contains(got, "Archived") {
		t.Errorf("archived entry came back:\n%s", got)
	}
	if strings.Count(got, "title:") != 1 || !strings.HasPrefix(got, fm) {
		t.Errorf("frontmatter mangled:\n%s", got)
	}
}

func TestMergeAppendOnly_LogKeepsRepeatedLines(t *testing.T) {
	base := "# log\n\nsync ok\n"
	a := base + "sync ok\n"
	b := base + "dream ok\n"
	got, _, ok := mergeBothWays(t, "log.md", base, a, b)
	if !ok {
		t.Fatal("must resolve")
	}
	if strings.Count(got, "sync ok") != 2 || !strings.Contains(got, "dream ok") || !strings.Contains(got, "# log\n\n") {
		t.Errorf("log merge lost lines:\n%q", got)
	}
}

func TestMergeDriverCommand_ShellFallback(t *testing.T) {
	cmd := mergeDriverCommandFor("/opt/my scribe/scribe")
	for _, w := range []string{"[ -x '/opt/my scribe/scribe' ]", "'/opt/my scribe/scribe' merge-file -- %O %A %B %P; rc=$?", "git merge-file"} {
		if !strings.Contains(cmd, w) {
			t.Errorf("driver %q lacks %q", cmd, w)
		}
	}
}

// TestMergeDriverCommand_MissingBinaryFallsBackToGit: with the binary
// gone, git still gets a real merge (clean, or with markers), never a
// silently untouched %A.
func TestMergeDriverCommand_MissingBinaryFallsBackToGit(t *testing.T) {
	repo := initTestGitRepo(t, "Tester")
	defer stubMergeDriverCommand(mergeDriverCommandFor(filepath.Join(t.TempDir(), "gone", "scribe")))()
	if err := ensureMergeDriver(repo); err != nil {
		t.Fatal(err)
	}
	writeKBFile(t, repo, ".gitattributes", "*.txt merge=scribe\n")
	writeKBFile(t, repo, "clean.txt", "l1\nl2\nl3\nl4\nl5\n")
	writeKBFile(t, repo, "clash.txt", "base\n")
	commitAll(t, repo, "base")
	gitRun(t, repo, "checkout", "-q", "-b", "side")
	writeKBFile(t, repo, "clean.txt", "l1\nl2\nl3\nl4\nl5 side\n")
	writeKBFile(t, repo, "clash.txt", "side\n")
	commitAll(t, repo, "side")
	gitRun(t, repo, "checkout", "-q", "-")
	writeKBFile(t, repo, "clean.txt", "l1 main\nl2\nl3\nl4\nl5\n")
	writeKBFile(t, repo, "clash.txt", "main\n")
	commitAll(t, repo, "main")
	cmd := exec.Command("git", "merge", "side") //nolint:noctx // test fixture, expected to conflict
	cmd.Dir = repo
	_ = cmd.Run()
	if got := readKB(t, repo, "clean.txt"); got != "l1 main\nl2\nl3\nl4\nl5 side\n" {
		t.Errorf("clean merge through the fallback = %q", got)
	}
	if got := conflictedFiles(repo); len(got) != 1 || got[0] != "clash.txt" {
		t.Errorf("unmerged = %v, want [clash.txt]", got)
	}
	if firstConflictMarkerLine([]byte(readKB(t, repo, "clash.txt"))) == 0 {
		t.Errorf("fallback left no markers in clash.txt")
	}
}

func TestMergeFileCmd_ParsesDashPath(t *testing.T) {
	var cli CLI
	parser, err := kong.New(&cli, kongOptions()...)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parser.Parse([]string{"merge-file", "--", "o", "a", "b", "-odd.md"}); err != nil {
		t.Fatalf("parse: %v", err)
	}
	if cli.MergeFile.Path != "-odd.md" || cli.MergeFile.Base != "o" {
		t.Errorf("parsed %+v", cli.MergeFile)
	}
}

func TestEnsureGitattributes_RefusesSymlink(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "host-file")
	if err := os.WriteFile(outside, []byte("host\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, ".gitattributes")); err != nil {
		t.Fatal(err)
	}
	if _, err := ensureGitattributes(root); err == nil {
		t.Error("a symlinked .gitattributes must be refused")
	}
	if data, _ := os.ReadFile(outside); string(data) != "host\n" {
		t.Errorf("wrote through the symlink: %q", data)
	}
}

func TestMergeDriverCheck_SymlinkedGitattributesDoesNotHang(t *testing.T) {
	repo := initTestGitRepo(t, "Tester")
	if err := os.Symlink("/dev/zero", filepath.Join(repo, ".gitattributes")); err != nil {
		t.Fatal(err)
	}
	done := make(chan check, 1)
	go func() { row, _ := mergeDriverCheck(repo, true); done <- row }()
	select {
	case row := <-done:
		if row.Status != statusWarn {
			t.Errorf("row = %+v", row)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("mergeDriverCheck hung reading a symlinked .gitattributes")
	}
}

func TestMergeDriverCheck_NeedsEveryLineAndTrackedFile(t *testing.T) {
	defer stubMergeDriverCommand("/opt/scribe merge-file -- %O %A %B %P")()
	repo := initTestGitRepo(t, "Tester")
	if err := ensureMergeDriver(repo); err != nil {
		t.Fatal(err)
	}
	writeKBFile(t, repo, ".gitattributes", "# was merge=scribe once\n")
	commitAll(t, repo, "attrs")
	if row, _ := mergeDriverCheck(repo, true); row.Status != statusWarn {
		t.Errorf("a comment mentioning merge=scribe is not a mapping: %+v", row)
	}
	if _, err := ensureGitattributes(repo); err != nil {
		t.Fatal(err)
	}
	if row, _ := mergeDriverCheck(repo, true); row.Status != statusWarn || !strings.Contains(row.Detail, "commit") {
		t.Errorf("uncommitted .gitattributes lines: %+v", row)
	}
	commitAll(t, repo, "attrs")
	if row, _ := mergeDriverCheck(repo, true); row.Status != statusOK {
		t.Errorf("complete and committed: %+v", row)
	}
}

// TestMergeKBFile_Files154 runs the files #154 registered through the
// merge driver path: the per-file logs union, the outcomes union, the two
// lint reports pick a side, and a side that will not parse is left to git
// (the mergers return nil) instead of being dropped.
func TestMergeKBFile_Files154(t *testing.T) {
	a := `{"x.md": {"timestamp": "2026-12-01T10:00:00Z"}}`
	b := `{"y.md": {"timestamp": "2026-12-02T10:00:00Z"}}`
	for _, rel := range []string{"wiki/_contextualized_log.json", "wiki/_contextualized_wiki_log.json", "wiki/_absorb_log.json"} {
		got, class, ok := mergeBothWays(t, rel, "{}", a, b)
		if !ok || class != classSemanticMerge || !strings.Contains(got, "x.md") || !strings.Contains(got, "y.md") {
			t.Errorf("%s: ok=%v class=%q\n%s", rel, ok, class, got)
		}
		if _, _, ok := mergeBothWays(t, rel, "{}", a, "not json"); ok {
			t.Errorf("%s: an unparseable side must be left to git", rel)
		}
	}
	got, _, ok := mergeBothWays(t, "wiki/_extraction_outcomes.json", `{"entries":[]}`,
		`{"entries":[{"project":"a","outcome":"ok","timestamp":"2026-12-01T10:00:00Z"}]}`, `{"entries":[{"project":"b","outcome":"ok","timestamp":"2026-12-02T10:00:00Z"}]}`)
	if !ok || !strings.Contains(got, `"a"`) || !strings.Contains(got, `"b"`) {
		t.Errorf("outcomes: ok=%v\n%s", ok, got)
	}
	for _, rel := range []string{"wiki/_duplicates.md", "wiki/_identity-proposals.md"} {
		if _, class, ok := mergeBothWays(t, rel, "base\n", "alice\n", "bob\n"); !ok || class != classDerivedRegenerable {
			t.Errorf("%s: ok=%v class=%q", rel, ok, class)
		}
	}
	attrs := strings.Join(gitattributesLines(), "\n")
	for _, rel := range []string{"wiki/_contextualized_log.json", "wiki/_contextualized_wiki_log.json", "wiki/_absorb_log.json", "wiki/_extraction_outcomes.json"} {
		if !strings.Contains(attrs, rel+" merge=scribe") {
			t.Errorf(".gitattributes lines lack %s", rel)
		}
	}
	dir := t.TempDir()
	cmd := MergeFileCmd{Base: writeTemp(t, dir, "o", "{}\n"), Current: writeTemp(t, dir, "a", a+"\n"), Other: writeTemp(t, dir, "b", "garbage\n"), Path: "wiki/_absorb_log.json"}
	if err := cmd.Run(); err == nil {
		t.Error("driver must leave an unparseable side to git")
	}
}

// --- round 2 review of #162 ---

// TestMergeArticle_BothChangedScalarConflicts: two different values for
// the same scalar (status, title…) go to a person, not a silent pick.
func TestMergeArticle_BothChangedScalarConflicts(t *testing.T) {
	base := "---\ntitle: X\nstatus: draft\nupdated: 2026-11-01\n---\nbody\n"
	a := strings.Replace(base, "status: draft", "status: active", 1)
	b := strings.Replace(base, "status: draft", "status: superseded", 1)
	if got, _, ok := mergeBothWays(t, "decisions/x.md", base, a, b); ok {
		t.Errorf("both sides changed status: must conflict, got:\n%s", got)
	}
	// The same updated date written two ways: a symmetric pick.
	a = strings.Replace(base, "updated: 2026-11-01", "updated: '2026-11-12'", 1)
	b = strings.Replace(base, "updated: 2026-11-01", "updated: \"2026-11-12\"", 1)
	if _, _, ok := mergeBothWays(t, "decisions/x.md", base, a, b); !ok {
		t.Error("equal updated dates must resolve")
	}
}

// TestMergeAppendOnly_AddAddSharedHeader: with no base the union must not
// concatenate both whole files.
func TestMergeAppendOnly_AddAddSharedHeader(t *testing.T) {
	fm := "---\ntitle: \"Alpha Learnings\"\nrolling: true\n---\n\n# Alpha learnings\n\n"
	got, _, ok := mergeBothWays(t, "projects/alpha/learnings.md", "", fm+"- alice\n", fm+"- bob\n")
	if !ok {
		t.Fatal("must resolve")
	}
	if strings.Count(got, "title:") != 1 || strings.Count(got, "# Alpha learnings") != 1 {
		t.Errorf("shared header duplicated:\n%s", got)
	}
	if !strings.Contains(got, "- alice") || !strings.Contains(got, "- bob") {
		t.Errorf("lost an entry:\n%s", got)
	}
}

// TestMergeDriverCheck_DoesNotWriteIndex: doctor is read-only; a plain
// git status refreshes and rewrites the index (taking index.lock).
func TestMergeDriverCheck_DoesNotWriteIndex(t *testing.T) {
	defer stubMergeDriverCommand("/opt/scribe merge-file -- %O %A %B %P")()
	repo := initTestGitRepo(t, "Tester")
	if _, err := ensureGitattributes(repo); err != nil {
		t.Fatal(err)
	}
	commitAll(t, repo, "attrs")
	if err := ensureMergeDriver(repo); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(time.Hour)
	if err := os.Chtimes(filepath.Join(repo, ".gitattributes"), future, future); err != nil {
		t.Fatal(err)
	}
	index := filepath.Join(repo, ".git", "index")
	before, _ := os.ReadFile(index)
	if row, _ := mergeDriverCheck(repo, true); row.Status != statusOK {
		t.Fatalf("row = %+v", row)
	}
	if after, _ := os.ReadFile(index); !bytes.Equal(before, after) {
		t.Error("mergeDriverCheck rewrote .git/index")
	}
}

// TestMergeArticle_MachineKeysPickHumanKeysConflict: a both-changed
// machine-maintained key (confidence, contributor, …) resolves to the
// value that sorts first, the same either way round, and is reported; a
// human-owned key (status, title) still conflicts.
func TestMergeArticle_MachineKeysPickHumanKeysConflict(t *testing.T) {
	base := "---\ntitle: X\nstatus: draft\nconfidence: low\n---\nbody\n"
	a := strings.Replace(base, "confidence: low", "confidence: high", 1)
	b := strings.Replace(base, "confidence: low", "confidence: medium", 1)
	got, _, ok := mergeBothWays(t, "decisions/x.md", base, a, b)
	if !ok || !strings.Contains(got, "confidence: high") {
		t.Fatalf("both changed confidence: ok=%v\n%s", ok, got)
	}
	var picked []string
	if _, ok := mergeArticle(base, a, b, &picked); !ok || strings.Join(picked, ",") != "confidence" {
		t.Errorf("picked keys = %v, want [confidence]", picked)
	}

	// add/add: each machine stamped its own contributor.
	fm := func(who string) string {
		return "---\ntitle: Y\ncontributor: " + who + "\n---\nbody\n"
	}
	if got, _, ok := mergeBothWays(t, "wiki/y.md", "", fm("alice"), fm("bob")); !ok || !strings.Contains(got, "contributor: alice") {
		t.Errorf("add/add contributor: ok=%v\n%s", ok, got)
	}

	for _, key := range []string{"status", "title", "superseded_by"} {
		a := strings.Replace(base, "status: draft", "status: active", 1)
		b := strings.Replace(base, "status: draft", "status: superseded", 1)
		switch key {
		case "title":
			a = strings.Replace(base, "title: X", "title: X1", 1)
			b = strings.Replace(base, "title: X", "title: X2", 1)
		case "superseded_by":
			a = strings.Replace(base, "status: draft", "superseded_by: \"[[A]]\"", 1)
			b = strings.Replace(base, "status: draft", "superseded_by: \"[[B]]\"", 1)
		}
		if got, _, ok := mergeBothWays(t, "decisions/x.md", base, a, b); ok {
			t.Errorf("both changed %s: must conflict, got:\n%s", key, got)
		}
	}
}

// TestMergeAppendOnly_AddAddMultiLineEntries: with no base, each side's
// multi-line entries (blank lines, --- separators) must stay whole after
// one copy of the shared head, not be merged line by line.
func TestMergeAppendOnly_AddAddMultiLineEntries(t *testing.T) {
	head := "---\ntitle: \"Alpha Learnings\"\nrolling: true\n---\n\n# Alpha learnings\n\n"
	entry := func(date, title, line string) string {
		return "## " + date + " | " + title + "\n\n" + line + "\n\n---\n\n"
	}
	ea1, ea2 := entry("2026-12-01", "Alice one", "- same bullet"), entry("2026-12-02", "Alice two", "alice body")
	eb1, eb2 := entry("2026-12-01", "Bob one", "- same bullet"), entry("2026-12-03", "Bob two", "bob body")
	got, _, ok := mergeBothWays(t, "projects/alpha/learnings.md", "", head+ea1+ea2, head+eb1+eb2)
	if !ok {
		t.Fatal("must resolve")
	}
	if strings.Count(got, "# Alpha learnings") != 1 || strings.Count(got, "title:") != 1 {
		t.Errorf("shared head duplicated:\n%s", got)
	}
	for _, e := range []string{ea1, ea2, eb1, eb2} {
		if !strings.Contains(got, e) {
			t.Errorf("entry not kept whole: %q\n--- got ---\n%s", e, got)
		}
	}
}

func TestCommonLeadingLines(t *testing.T) {
	for _, c := range []struct{ a, b, want string }{
		{"x\ny\nz\n", "x\ny\nq\n", "x\ny\n"},
		{"x\ny", "x\nyz", "x\n"},
		{"a\n", "b\n", ""},
		{"", "a\n", ""},
	} {
		if got := string(commonLeadingLines([]byte(c.a), []byte(c.b))); got != c.want {
			t.Errorf("commonLeadingLines(%q, %q) = %q, want %q", c.a, c.b, got, c.want)
		}
	}
}

// TestBinaryHasMergeFile_ProbeTimesOut: a binary that hangs on
// "merge-file --help" must not hang the pull or doctor.
func TestBinaryHasMergeFile_ProbeTimesOut(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "scribe")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := mergeFileProbeTimeout
	mergeFileProbeTimeout = 200 * time.Millisecond
	t.Cleanup(func() { mergeFileProbeTimeout = old })
	start := time.Now()
	if binaryHasMergeFile(bin) {
		t.Error("a hanging binary must not count as having merge-file")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("probe took %v", d)
	}
}
