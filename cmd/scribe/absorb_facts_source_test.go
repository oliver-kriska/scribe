package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMergedFactsMatchesSource(t *testing.T) {
	dir := t.TempDir()
	raw := filepath.Join(dir, "doc.md")
	if err := os.WriteFile(raw, []byte("---\ntitle: Doc\n---\n\nBody v1.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, sha := absorbContentSHAs(raw)
	m := &MergedFacts{SourceSHA: sha}

	if !m.matchesSource(raw) {
		t.Fatal("facts from the current content must match")
	}
	if (&MergedFacts{}).matchesSource(raw) {
		t.Error("facts without a hash must count as stale")
	}
	var nilFacts *MergedFacts
	if nilFacts.matchesSource(raw) {
		t.Error("nil facts must not match")
	}

	if err := os.WriteFile(raw, []byte("---\ntitle: Doc\n---\n\nBody v2, rewritten.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if m.matchesSource(raw) {
		t.Error("facts from an older version must not match the edited article")
	}
}
