package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCollectResearchFilesHonorsSourcesExclude(t *testing.T) {
	kb := t.TempDir()
	if err := os.MkdirAll(filepath.Join(kb, "raw", "articles"), 0o755); err != nil {
		t.Fatal(err)
	}
	src := t.TempDir()
	research := filepath.Join(src, ".claude", "research")
	for rel, body := range map[string]string{
		"keep.md":              "# Keep\n\nkept\n",
		"dump/ledger.md":       "# Ledger\n\nexcluded\n",
		"dump/nested/deep.md":  "# Deep\n\nexcluded\n",
		"dumpster/separate.md": "# Separate\n\nprefix match must stop at a path boundary\n",
	} {
		p := filepath.Join(research, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	yaml := "sources:\n  exclude:\n    - " + filepath.Join(research, "dump") + "\n"
	if err := os.WriteFile(filepath.Join(kb, "scribe.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}

	m := &Manifest{Projects: map[string]*ProjectEntry{"proj": {Path: src, Name: "proj", Domain: "general"}}}
	m.path = filepath.Join(kb, "scripts", "projects.json")
	if got := (&SyncCmd{}).collectResearchFiles(kb, m); got != 2 {
		t.Errorf("collected %d, want 2 (keep.md and dumpster/separate.md)", got)
	}
	entries, _ := os.ReadDir(filepath.Join(kb, "raw", "articles"))
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	joined := strings.Join(names, ",")
	if strings.Contains(joined, "ledger") || strings.Contains(joined, "deep") || !strings.Contains(joined, "keep") || !strings.Contains(joined, "separate") {
		t.Errorf("collected files = %v", names)
	}
}

func TestRawSourceExcluded(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	excluded := write("a.md", "---\ntitle: \"A\"\nsource_path: \"/repo/.claude/research/dump/x.md\"\ndomain: work\n---\n\nbody\n")
	kept := write("b.md", "---\ntitle: \"B\"\nsource_path: \"/repo/.claude/research/notes/y.md\"\n---\n\nbody\n")
	noSource := write("c.md", "---\ntitle: \"C\"\n---\n\nbody\n")
	noFM := write("d.md", "plain body\n")

	cfg := &ScribeConfig{Sources: SourcesConfig{Exclude: []string{"/repo/.claude/research/dump"}}}
	ex := rawExcluder{cfg: cfg}
	for path, want := range map[string]bool{excluded: true, kept: false, noSource: false, noFM: false} {
		if got := ex.excluded(path); got != want {
			t.Errorf("%s: got %v, want %v", filepath.Base(path), got, want)
		}
	}
	if (rawExcluder{cfg: &ScribeConfig{}}).excluded(excluded) || (rawExcluder{}).excluded(excluded) {
		t.Error("no exclude patterns must never exclude")
	}

	// status/estimate counts skip excluded articles too.
	kb := t.TempDir()
	raw := filepath.Join(kb, "raw", "articles")
	if err := os.MkdirAll(raw, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{excluded, kept} {
		data, _ := os.ReadFile(p)
		if err := os.WriteFile(filepath.Join(raw, filepath.Base(p)), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(kb, "scribe.yaml"), []byte("sources:\n  exclude:\n    - /repo/.claude/research/dump\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if n := len(unprocessedForAbsorb(kb)); n != 1 {
		t.Errorf("unprocessedForAbsorb = %d, want 1", n)
	}
	if n := len(unprocessedForContextualize(kb)); n != 1 {
		t.Errorf("unprocessedForContextualize = %d, want 1", n)
	}
}

// TestRawExcluderCollectedNameFallback: a copy collected from a file that
// had its own frontmatter carries no source_path; the hold falls back to the
// exact raw/articles names of the excluded files still on disk.
func TestRawExcluderCollectedNameFallback(t *testing.T) {
	kb := t.TempDir()
	src := t.TempDir()
	research := filepath.Join(src, ".claude", "research")
	for _, rel := range []string{"dump/ledger.md", "dump/nested/deep.md", "dump-notes.md", "dump-old/x.md", "notes.md"} {
		p := filepath.Join(research, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("# x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	m := &Manifest{Projects: map[string]*ProjectEntry{
		"proj":      {Path: src, Name: "proj", Domain: "work"},
		"proj-dump": {Path: t.TempDir(), Name: "proj-dump", Domain: "work"},
	}}
	m.path = filepath.Join(kb, "scripts", "projects.json")
	if err := m.save(); err != nil {
		t.Fatal(err)
	}
	raw := filepath.Join(kb, "raw", "articles")
	if err := os.MkdirAll(raw, 0o755); err != nil {
		t.Fatal(err)
	}
	ownFM := "---\ndomain: ops\n---\n\nbody\n"
	files := map[string]bool{
		"research-proj-dump-ledger.md":      true,
		"research-proj-dump-nested-deep.md": true,
		"research-proj-dump-notes.md":       false, // research/dump-notes.md is kept
		"research-proj-dump-old-x.md":       false, // research/dump-old/ is kept
		"research-proj-notes.md":            false,
		"research-proj-dump-ledger-2.md":    false, // no such excluded file
	}
	for name := range files {
		if err := os.WriteFile(filepath.Join(raw, name), []byte(ownFM), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// source_path decides when present, even against the name set.
	withSP := filepath.Join(raw, "research-proj-dump-ledger-copy.md")
	if err := os.WriteFile(withSP, []byte("---\nsource_path: \""+filepath.Join(research, "notes.md")+"\"\n---\nx\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &ScribeConfig{Sources: SourcesConfig{Exclude: []string{filepath.Join(research, "dump")}}}
	ex := newRawExcluder(kb, cfg)
	for name, want := range files {
		if got := ex.excluded(filepath.Join(raw, name)); got != want {
			t.Errorf("%s: got %v, want %v", name, got, want)
		}
	}
	if ex.excluded(withSP) {
		t.Error("source_path outside the excluded dir must win over the name set")
	}

	// Excluding the whole research dir covers every old copy of it.
	whole := newRawExcluder(kb, &ScribeConfig{Sources: SourcesConfig{Exclude: []string{research}}})
	if !whole.excluded(filepath.Join(raw, "research-proj-notes.md")) {
		t.Error("whole-research-dir exclude missed an old copy")
	}
}

func TestEnsureSourcePath(t *testing.T) {
	in := "---\ndomain: ops\n---\n\nbody\n"
	got := ensureSourcePath(in, "/r/.claude/research/x.md")
	if !strings.Contains(got, "source_path: \"/r/.claude/research/x.md\"\n") || !strings.HasSuffix(got, "\n---\n\nbody\n") {
		t.Errorf("source_path not added: %q", got)
	}
	if again := ensureSourcePath(got, "/other"); again != got {
		t.Errorf("existing source_path replaced: %q", again)
	}
	for _, c := range []string{"no frontmatter\n", "---\nunclosed: true\n"} {
		if out := ensureSourcePath(c, "/x"); out != c {
			t.Errorf("%q changed to %q", c, out)
		}
	}
}
