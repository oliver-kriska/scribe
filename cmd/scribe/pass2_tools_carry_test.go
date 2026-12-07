package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// toolsCarryKB builds a git KB (optionally inside a parent repo, as a
// subdirectory) with one committed page and returns the KB root.
func toolsCarryKB(t *testing.T, sub string) (repo, root string) {
	t.Helper()
	repo = t.TempDir()
	root = filepath.Join(repo, sub)
	mustGit(t, repo, "init", "-q", "-b", "main")
	mustGit(t, repo, "config", "user.name", "Test")
	mustGit(t, repo, "config", "user.email", "test@example.com")
	mustGit(t, repo, "config", "commit.gpgsign", "false")
	writeFile(t, filepath.Join(mkdirAll(t, filepath.Join(root, "patterns")), "retry.md"), toolsCarryOld)
	writeFile(t, filepath.Join(root, "patterns", "clean.md"), "---\ntitle: Clean\nrelated: [\"[[A]]\"]\n---\n\nUntouched body.\n")
	mustGit(t, repo, "add", "-A")
	mustGit(t, repo, "commit", "-q", "-m", "seed")
	return repo, root
}

func mkdirAll(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

const toolsCarryOld = `---
title: Retry with Backoff
status: superseded
superseded_by: "[[Retry Budget]]"
related: ["[[Circuit Breaker]]", "[[Idempotency Keys]]"]
---

# Retry with Backoff

Intro.

## Jitter

Full jitter spreads retries across the window so synchronized clients do not
stampede the dependency the moment it recovers from an outage or a deploy.
`

// toolsCarryNew is what a tools-mode model writes: retitled, related cut
// to its own sibling, status dropped, the Jitter section gone.
const toolsCarryNew = `---
title: Retry Backoff Strategy
related: ["[[Rate Limiter]]"]
sources: ["raw/articles/src.md"]
---

# Retry Backoff Strategy

A rewritten intro with new claims from the source.
`

const toolsCarrySrc = "/kb/raw/articles/src.md"

func TestCarryToolsPass2Overwrites_MatchesEnvelopePath(t *testing.T) {
	for _, sub := range []string{"", "kb"} {
		t.Run("sub="+sub, func(t *testing.T) {
			_, root := toolsCarryKB(t, sub)
			page := filepath.Join(root, "patterns", "retry.md")
			snap := snapshotToolsPass2(root)
			if !snap.ok {
				t.Fatal("snapshot not ok in a git KB")
			}
			// The "model" rewrites one page and creates another.
			writeFile(t, page, toolsCarryNew)
			fresh := filepath.Join(root, "patterns", "fresh.md")
			writeFile(t, fresh, "---\ntitle: Fresh\n---\n\nNew page.\n")

			if n := carryToolsPass2Overwrites(snap, toolsCarrySrc, ApplyOptions{CarrySections: carrySectionsAlways}); n != 1 {
				t.Fatalf("changed %d page(s), want 1", n)
			}
			got := readFile(t, page)
			// Same result the envelope path produces for the same pair.
			want := carryOverwriteFrom("x", []byte(toolsCarryOld), toolsCarryNew, ApplyOptions{CarrySections: carrySectionsAlways})
			if got != want {
				t.Fatalf("tools-mode result differs from envelope path\n--- got\n%s\n--- want\n%s", got, want)
			}
			for _, s := range []string{"title: Retry with Backoff", "Retry Backoff Strategy", "status: superseded", "[[Circuit Breaker]]", "[[Idempotency Keys]]", "[[Rate Limiter]]", "## Jitter"} {
				if !strings.Contains(got, s) {
					t.Errorf("result lacks %q:\n%s", s, got)
				}
			}
			if got := readFile(t, fresh); got != "---\ntitle: Fresh\n---\n\nNew page.\n" {
				t.Errorf("a page the pass created must not change, got:\n%s", got)
			}
		})
	}
}

// A page an earlier absorb in the same sync already rewrote (dirty before
// the pass) is compared against that version, not HEAD: the earlier
// writer's changes are not this pass's to undo.
func TestCarryToolsPass2Overwrites_DirtyBaseline(t *testing.T) {
	_, root := toolsCarryKB(t, "")
	page := filepath.Join(root, "patterns", "retry.md")
	earlier := strings.Replace(toolsCarryOld, `related: ["[[Circuit Breaker]]", "[[Idempotency Keys]]"]`, `related: ["[[Circuit Breaker]]"]`, 1)
	writeFile(t, page, earlier)
	snap := snapshotToolsPass2(root)
	writeFile(t, page, toolsCarryNew)
	carryToolsPass2Overwrites(snap, toolsCarrySrc, ApplyOptions{})
	got := readFile(t, page)
	if strings.Contains(got, "Idempotency Keys") {
		t.Errorf("guard resurrected a link the earlier writer removed:\n%s", got)
	}
	if !strings.Contains(got, "[[Circuit Breaker]]") {
		t.Errorf("guard lost a link from the pre-pass version:\n%s", got)
	}
}

// Report mode (the default) logs dropped sections but writes none, as on
// the envelope path; unchanged pages and generated _-files are left alone.
func TestCarryToolsPass2Overwrites_ReportModeAndSkips(t *testing.T) {
	_, root := toolsCarryKB(t, "")
	page := filepath.Join(root, "patterns", "retry.md")
	gen := filepath.Join(mkdirAll(t, filepath.Join(root, "wiki")), "_index.md")
	writeFile(t, gen, "---\ntitle: Index\nstatus: x\n---\n\nbody\n")
	snap := snapshotToolsPass2(root)
	writeFile(t, page, toolsCarryNew)
	writeFile(t, gen, "---\ntitle: Index2\n---\n\nbody2\n")
	carryToolsPass2Overwrites(snap, toolsCarrySrc, ApplyOptions{})
	if got := readFile(t, page); strings.Contains(got, "## Jitter") {
		t.Errorf("report mode must not re-add sections:\n%s", got)
	}
	if got := readFile(t, gen); got != "---\ntitle: Index2\n---\n\nbody2\n" {
		t.Errorf("generated _-file must not be touched, got:\n%s", got)
	}
	if got := readFile(t, filepath.Join(root, "patterns", "clean.md")); !strings.Contains(got, "Untouched body.") {
		t.Errorf("unchanged page altered:\n%s", got)
	}
}

func TestCarryToolsPass2Overwrites_NoGit(t *testing.T) {
	root := t.TempDir()
	page := filepath.Join(mkdirAll(t, filepath.Join(root, "patterns")), "retry.md")
	writeFile(t, page, toolsCarryOld)
	snap := snapshotToolsPass2(root)
	writeFile(t, page, toolsCarryNew)
	if n := carryToolsPass2Overwrites(snap, toolsCarrySrc, ApplyOptions{}); n != 0 {
		t.Fatalf("no-git KB: changed %d, want 0", n)
	}
	if got := readFile(t, page); got != toolsCarryNew {
		t.Errorf("no-git KB page changed:\n%s", got)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestRunPass2_ToolsModeRunsOverwriteGuards drives runPass2 itself in tools
// mode with a stubbed claude that rewrites the page, as the real model does
// through its Write tool. Before #159 nothing ran after the call.
func TestRunPass2_ToolsModeRunsOverwriteGuards(t *testing.T) {
	_, root := toolsCarryKB(t, "")
	page := filepath.Join(root, "patterns", "retry.md")
	orig := runClaude
	runClaude = func(_ context.Context, _, _, _ string, _ []string, _ time.Duration) (string, error) {
		return "", os.WriteFile(page, []byte(toolsCarryNew), 0o644)
	}
	t.Cleanup(func() { runClaude = orig })

	run := pass2Run{root: root, rawFile: filepath.Join(root, "raw", "articles", "src.md"), planFile: filepath.Join(root, "plan.json"), domain: "general", parallel: 1, timeout: time.Minute}
	plan := absorbPlan{Entities: []absorbEntity{{Label: "Retry with Backoff", Type: "pattern"}}}
	if err := (&SyncCmd{}).runPass2(context.Background(), run, plan); err != nil {
		t.Fatalf("runPass2: %v", err)
	}
	got := readFile(t, page)
	for _, s := range []string{"title: Retry with Backoff", "status: superseded", "superseded_by:", "[[Retry Budget]]", "[[Circuit Breaker]]"} {
		if !strings.Contains(got, s) {
			t.Errorf("tools-mode pass-2 lost %q:\n%s", s, got)
		}
	}
}

// Only pages the pass rewrote from its source count as overwrites: a
// concurrent writer's retitle or prune (lint --fix, the user) is kept.
func TestCarryToolsPass2Overwrites_ForeignWriterLeftAlone(t *testing.T) {
	_, root := toolsCarryKB(t, "")
	page := filepath.Join(root, "patterns", "retry.md")
	snap := snapshotToolsPass2(root)
	userEdit := strings.Replace(toolsCarryNew, "sources: [\"raw/articles/src.md\"]\n", "", 1)
	writeFile(t, page, userEdit)
	if n := carryToolsPass2Overwrites(snap, toolsCarrySrc, ApplyOptions{}); n != 0 {
		t.Fatalf("changed %d page(s), want 0", n)
	}
	if got := readFile(t, page); got != userEdit {
		t.Errorf("a change not sourced from the raw article was rewritten:\n%s", got)
	}
}

// A page deleted before the pass and recreated by the model is new, not
// an overwrite of the HEAD version.
func TestCarryToolsPass2Overwrites_DeletedBeforeIsNew(t *testing.T) {
	_, root := toolsCarryKB(t, "")
	page := filepath.Join(root, "patterns", "retry.md")
	if err := os.Remove(page); err != nil {
		t.Fatal(err)
	}
	snap := snapshotToolsPass2(root)
	writeFile(t, page, toolsCarryNew)
	carryToolsPass2Overwrites(snap, toolsCarrySrc, ApplyOptions{})
	if got := readFile(t, page); got != toolsCarryNew {
		t.Errorf("recreated page was carried from HEAD:\n%s", got)
	}
}
