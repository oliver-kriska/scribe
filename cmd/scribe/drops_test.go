package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func writeDrop(t *testing.T, dir, name, body string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestGatherExtractFilesReportsConsumedDrops: with a files budget that
// fits two of three drops, the third must be reported as NOT consumed so
// the caller keeps it staged instead of deleting it unseen.
func TestGatherExtractFilesReportsConsumedDrops(t *testing.T) {
	root := t.TempDir()
	staging := dropStagingDir(root, "proj")
	body := strings.Repeat("knowledge ", 60) // ~600 bytes
	a := writeDrop(t, staging, "2026-09-01-a.md", body)
	b := writeDrop(t, staging, "2026-09-01-b.md", body)
	c := writeDrop(t, staging, "2026-09-01-c.md", body)
	entry := &ProjectEntry{Name: "proj", Path: t.TempDir()}

	got := gatherExtractFiles(root, extractJob{entry: entry}, staging, 10000, 1400)
	content, consumed := got.text, got.consumed
	if len(consumed) != 2 || consumed[0] != a || consumed[1] != b {
		t.Fatalf("want a,b consumed in name order, got %v", consumed)
	}
	if !strings.Contains(content, "2026-09-01-b.md") || strings.Contains(content, "2026-09-01-c.md") {
		t.Errorf("block should carry a+b and not c:\n%s", content)
	}
	_ = c

	// Everything fits → everything consumed.
	all := gatherExtractFiles(root, extractJob{entry: entry}, staging, 10000, 100000).consumed
	if len(all) != 3 {
		t.Errorf("want all 3 consumed under a big budget, got %v", all)
	}
	// No staging dir → nothing consumed, no panic.
	if none := gatherExtractFiles(root, extractJob{entry: entry}, filepath.Join(root, "nope"), 10000, 100000).consumed; none != nil {
		t.Errorf("want nil consumed without staging, got %v", none)
	}
}

// TestFinishDropStagingKeepsDeferred pins the cleanup contract: consumed
// drops go, deferred drops stay, the stamp advances, and the dir is
// removed only once it is empty.
func TestFinishDropStagingKeepsDeferred(t *testing.T) {
	root := t.TempDir()
	staging := dropStagingDir(root, "proj")
	a := writeDrop(t, staging, "a.md", "x")
	b := writeDrop(t, staging, "b.md", "x")
	c := writeDrop(t, staging, "c.md", "x")
	entry := &ProjectEntry{Name: "proj"}

	finishDropStaging(root, "proj", staging, []string{a, b}, stagedDropDigests(staging), entry, "2026-09-03T00:00:00Z")
	if entry.LastDropProcessed != "2026-09-03T00:00:00Z" {
		t.Errorf("stamp must advance when anything was consumed; got %q", entry.LastDropProcessed)
	}
	if left := stagedDrops(staging); len(left) != 1 || left[0] != c {
		t.Fatalf("deferred drop must stay staged; got %v", left)
	}

	// Nothing consumed (e.g. the model call failed before reading) →
	// nothing removed, stamp untouched.
	entry.LastDropProcessed = ""
	finishDropStaging(root, "proj", staging, nil, stagedDropDigests(staging), entry, "2026-09-04T00:00:00Z")
	if entry.LastDropProcessed != "" || len(stagedDrops(staging)) != 1 {
		t.Errorf("no-consumption call must be a no-op; stamp=%q left=%v", entry.LastDropProcessed, stagedDrops(staging))
	}

	finishDropStaging(root, "proj", staging, []string{c}, stagedDropDigests(staging), entry, "2026-09-05T00:00:00Z")
	if dirExists(staging) {
		t.Error("staging dir must be removed once empty")
	}
}

// TestProjectsNeedingExtractionSeesStagedDrops: an otherwise unchanged
// project with drops waiting in staging must be scheduled — both for a
// drop written into an idle project and for drops deferred by the budget.
func TestProjectsNeedingExtractionSeesStagedDrops(t *testing.T) {
	root := t.TempDir()
	idle := &ProjectEntry{
		Name:          "idle",
		Path:          t.TempDir(),
		LastSHA:       "deadbeef",
		LastExtracted: time.Now().UTC().Format(time.RFC3339),
	}
	m := &Manifest{Projects: map[string]*ProjectEntry{idle.Path: idle}}
	s := &SyncCmd{}
	if got := s.projectsNeedingExtraction(root, m); len(got) != 0 {
		t.Fatalf("unchanged project must not be scheduled; got %v", got)
	}
	writeDrop(t, dropStagingDir(root, "idle"), "2026-09-03-handoff.md", "---\nscribe: true\n---\nnote\n")
	if got := s.projectsNeedingExtraction(root, m); len(got) != 1 {
		t.Errorf("staged drop must schedule the project; got %v", got)
	}
}

// TestCollectDropFilesWorktreeCollision: the main checkout and a linked
// worktree each carry .claude/<kb>/note.md — both must reach staging.
func TestCollectDropFilesWorktreeCollision(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "scribe.yaml"), []byte("kb_name: testkb\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mainPath := t.TempDir()
	wt := t.TempDir()
	writeDrop(t, filepath.Join(mainPath, ".claude", "testkb"), "note.md", "from main")
	writeDrop(t, filepath.Join(wt, ".claude", "testkb"), "note.md", "from worktree")
	entry := &ProjectEntry{Name: "proj", Path: mainPath, Worktrees: []string{wt}}
	m := &Manifest{Projects: map[string]*ProjectEntry{mainPath: entry}}

	s := &SyncCmd{}
	if n := s.collectDropFiles(root, m); n != 2 {
		t.Fatalf("want 2 drops collected, got %d", n)
	}
	staged := stagedDrops(dropStagingDir(root, "proj"))
	if len(staged) != 2 {
		t.Fatalf("both same-named drops must be staged; got %v", staged)
	}
	bodies := make([]string, 0, len(staged))
	for _, p := range staged {
		data, _ := os.ReadFile(p)
		bodies = append(bodies, string(data))
	}
	joined := strings.Join(bodies, "|")
	if !strings.Contains(joined, "from main") || !strings.Contains(joined, "from worktree") {
		t.Errorf("one copy overwrote the other: %v", bodies)
	}
}

// TestCollectDropFilesDoesNotRestageSameDrop: a drop still staged from a
// failed or deferred extraction is collected again (the stamp has not
// advanced), but must not pile up as suffixed copies. scriptorium's
// articles project had 3 drops staged as 133 files.
func TestCollectDropFilesDoesNotRestageSameDrop(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "scribe.yaml"), []byte("kb_name: testkb\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	proj := t.TempDir()
	writeDrop(t, filepath.Join(proj, ".claude", "testkb"), "note.md", "same body")
	entry := &ProjectEntry{Name: "proj", Path: proj}
	m := &Manifest{Projects: map[string]*ProjectEntry{proj: entry}}

	s := &SyncCmd{}
	for range 3 {
		s.collectDropFiles(root, m)
	}
	if staged := stagedDrops(dropStagingDir(root, "proj")); len(staged) != 1 {
		t.Fatalf("want 1 staged copy after 3 collections, got %v", staged)
	}
}

// TestUnprocessedDropFilesSkipsWorktreeCopyOfProcessedDrop: a new
// worktree gets a copy of the gitignored drop dir, so an already
// processed drop reappears with a fresh mtime. Same bytes must not be
// collected (and LLM-extracted) again; a genuinely new drop still is.
// No ledger yet, so the stamp-based seed decides what is processed.
func TestUnprocessedDropFilesSkipsWorktreeCopyOfProcessedDrop(t *testing.T) {
	root, mainPath, wt := t.TempDir(), t.TempDir(), t.TempDir()
	processedAt := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	original := writeDrop(t, filepath.Join(mainPath, ".claude", "testkb"), "old.md", "already absorbed")
	if err := os.Chtimes(original, processedAt.Add(-time.Hour), processedAt.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	writeDrop(t, filepath.Join(wt, ".claude", "testkb"), "old.md", "already absorbed")
	fresh := writeDrop(t, filepath.Join(wt, ".claude", "testkb"), "new.md", "new insight")
	entry := &ProjectEntry{Name: "proj", Path: mainPath, Worktrees: []string{wt}, LastDropProcessed: processedAt.Format(time.RFC3339)}

	got := unprocessedDropFiles(root, "testkb", entry)
	if len(got) != 1 || got[0] != fresh {
		t.Fatalf("want only the new drop %s, got %v", fresh, got)
	}
}

// TestUnprocessedDropFilesContentRules covers the other content cases:
// the ledger stands in when the original is gone, identical new drops
// in two checkouts count once, and an unparseable stamp seeds every
// existing drop as processed (the stamp-only collector collected none).
func TestUnprocessedDropFilesContentRules(t *testing.T) {
	cases := []struct {
		name     string
		stamp    string
		ledger   []string // nil = no ledger file (not migrated)
		mainBody string   // "" = no drop in the main checkout
		wtBody   string
		want     int
	}{
		{"ledger covers a copy whose original is gone", "", []string{"absorbed, original deleted"}, "", "absorbed, original deleted", 0},
		{"identical new drop in main and worktree counts once", "", nil, "same new drop", "same new drop", 1},
		{"different new drops both count", "", nil, "from main", "from worktree", 2},
		{"unparseable stamp seeds every existing drop", "not-a-time", nil, "x", "y", 0},
		{"an empty ledger seeds nothing, whatever the stamp", "not-a-time", []string{}, "x", "y", 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root, mainPath, wt := t.TempDir(), t.TempDir(), t.TempDir()
			if tc.mainBody != "" {
				writeDrop(t, filepath.Join(mainPath, ".claude", "testkb"), "note.md", tc.mainBody)
			}
			writeDrop(t, filepath.Join(wt, ".claude", "testkb"), "note.md", tc.wtBody)
			var ds []dropDigest
			for _, b := range tc.ledger {
				ds = append(ds, sha256.Sum256([]byte(b)))
			}
			entry := &ProjectEntry{Name: "proj", Path: mainPath, Worktrees: []string{wt}, LastDropProcessed: tc.stamp}
			if tc.ledger != nil {
				writeDropLedger(t, root, entry, ds)
			}
			if got := unprocessedDropFiles(root, "testkb", entry); len(got) != tc.want {
				t.Errorf("want %d unprocessed, got %v", tc.want, got)
			}
		})
	}
}

// TestDropLedgerSeedsOnceThenContentDecides: the stamp is consulted once,
// when a real sync writes the ledger. A drop written later with an older
// mtime (mid-extraction, before that run moved the stamp) is collected
// then, as is its worktree copy's first sighting; a dry run writes no
// ledger.
func TestDropLedgerSeedsOnceThenContentDecides(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "scribe.yaml"), []byte("kb_name: testkb\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	proj := t.TempDir()
	dropDir := filepath.Join(proj, ".claude", "testkb")
	stamp := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	old := writeDrop(t, dropDir, "old.md", "absorbed long ago")
	if err := os.Chtimes(old, stamp.Add(-time.Hour), stamp.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	entry := &ProjectEntry{Name: "proj", Path: proj, LastDropProcessed: stamp.Format(time.RFC3339)}
	m := &Manifest{Projects: map[string]*ProjectEntry{proj: entry}}
	ledger := consumedDropsLedgerPath(root, entry)

	if n := (&SyncCmd{DryRun: true}).collectDropFiles(root, m); n != 0 {
		t.Fatalf("dry run: want 0 drops, got %d", n)
	}
	if fileExists(ledger) {
		t.Fatal("a dry run must not write the drop ledger")
	}
	if n := (&SyncCmd{}).collectDropFiles(root, m); n != 0 {
		t.Fatalf("seeding run: want 0 drops, got %d", n)
	}
	if !fileExists(ledger) {
		t.Fatal("a real sync must write the seeded ledger")
	}

	// Written after the seed but dated before the stamp.
	late := writeDrop(t, dropDir, "late.md", "written mid-extraction")
	if err := os.Chtimes(late, stamp.Add(-time.Minute), stamp.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := unprocessedDropFiles(root, "testkb", entry); len(got) != 1 || got[0] != late {
		t.Fatalf("want the late drop collected, got %v", got)
	}
}

// writeDropLedger stands in for a migrated project's ledger.
func writeDropLedger(t *testing.T, root string, entry *ProjectEntry, digests []dropDigest) {
	t.Helper()
	var sb strings.Builder
	for _, d := range digests {
		sb.WriteString(hex.EncodeToString(d[:]) + "\n")
	}
	if err := writeFileAtomic(consumedDropsLedgerPath(root, entry), []byte(sb.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestDropLedgerIsPerProject: bytes consumed in one project do not hide
// the same handoff in an unrelated project, even one enrolled later
// under the first project's old name after a rename.
func TestDropLedgerIsPerProject(t *testing.T) {
	root := t.TempDir()
	body := "shared template text"
	alpha, beta := t.TempDir(), t.TempDir()
	a := &ProjectEntry{Name: "alpha", Path: alpha}
	writeDropLedger(t, root, a, []dropDigest{sha256.Sum256([]byte(body))})
	writeDrop(t, filepath.Join(alpha, ".claude", "testkb"), "note.md", body)
	b := writeDrop(t, filepath.Join(beta, ".claude", "testkb"), "note.md", body)

	a.Name = "alpha-renamed"
	if got := unprocessedDropFiles(root, "testkb", a); len(got) != 0 {
		t.Errorf("alpha keeps its history across a rename: want 0, got %v", got)
	}
	if got := unprocessedDropFiles(root, "testkb", &ProjectEntry{Name: "alpha", Path: beta}); len(got) != 1 || got[0] != b {
		t.Errorf("beta under alpha's old name never consumed it: want %s, got %v", b, got)
	}
}

// TestDropLedgerSeedDeferredWhileCheckoutMissing: with the main checkout
// unmounted, the seed cannot see the old drops, so neither collection
// nor finishDropStaging may write a ledger that marks the project
// migrated; the old drop stays processed once the checkout is back.
func TestDropLedgerSeedDeferredWhileCheckoutMissing(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "scribe.yaml"), []byte("kb_name: testkb\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	parent := t.TempDir()
	proj := filepath.Join(parent, "proj")
	stamp := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	old := writeDrop(t, filepath.Join(proj, ".claude", "testkb"), "old.md", "absorbed long ago")
	if err := os.Chtimes(old, stamp.Add(-time.Hour), stamp.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	entry := &ProjectEntry{Name: "proj", Path: proj, LastDropProcessed: stamp.Format(time.RFC3339)}
	ledgerPath := consumedDropsLedgerPath(root, entry)
	offline := filepath.Join(parent, "offline")
	if err := os.Rename(proj, offline); err != nil {
		t.Fatal(err)
	}

	m := &Manifest{Projects: map[string]*ProjectEntry{proj: entry}}
	(&SyncCmd{}).collectDropFiles(root, m)
	staging := dropStagingDir(root, "proj")
	used := writeDrop(t, staging, "new.md", "new")
	finishDropStaging(root, "proj", staging, []string{used}, stagedDropDigests(staging), entry, time.Now().UTC().Format(time.RFC3339))
	if fileExists(ledgerPath) {
		t.Fatal("no ledger may be written while the seed cannot see the checkout")
	}
	if entry.LastDropProcessed != stamp.Format(time.RFC3339) {
		t.Fatalf("the stamp is the migration cutoff while the seed is deferred; moved to %s", entry.LastDropProcessed)
	}

	if err := os.Rename(offline, proj); err != nil {
		t.Fatal(err)
	}
	if got := unprocessedDropFiles(root, "testkb", entry); len(got) != 0 {
		t.Errorf("the old drop must stay processed after the checkout returns, got %v", got)
	}
}

// TestDropLedgerSeedDeferredWhileDropDirUnreadable: an unreadable drop
// dir (or an unreadable old drop) defers the seed and stages nothing, so
// no stamp moves and no drop written meanwhile is seeded as consumed;
// once access is back the old drop stays processed and the new one is
// collected.
func TestDropLedgerSeedDeferredWhileDropDirUnreadable(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs POSIX permissions enforced")
	}
	for _, which := range []string{"dir", "file"} {
		t.Run(which, func(t *testing.T) {
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, "scribe.yaml"), []byte("kb_name: testkb\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			proj := t.TempDir()
			dropDir := filepath.Join(proj, ".claude", "testkb")
			stamp := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
			old := writeDrop(t, dropDir, "old.md", "absorbed long ago")
			if err := os.Chtimes(old, stamp.Add(-time.Hour), stamp.Add(-time.Hour)); err != nil {
				t.Fatal(err)
			}
			entry := &ProjectEntry{Name: "proj", Path: proj, LastDropProcessed: stamp.Format(time.RFC3339)}
			m := &Manifest{Projects: map[string]*ProjectEntry{proj: entry}}
			locked := dropDir
			if which == "file" {
				locked = old
				writeDrop(t, dropDir, "ready.md", "ready now")
			}
			if err := os.Chmod(locked, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })

			(&SyncCmd{}).collectDropFiles(root, m)
			if fileExists(consumedDropsLedgerPath(root, entry)) {
				t.Fatal("no ledger may be published from an incomplete scan")
			}
			if staged := stagedDrops(dropStagingDir(root, "proj")); len(staged) != 0 {
				t.Fatalf("nothing may be staged before the ledger exists, got %v", staged)
			}

			if err := os.Chmod(locked, 0o755); err != nil {
				t.Fatal(err)
			}
			if which == "file" {
				_ = os.Chmod(old, 0o644)
			}
			// Written meanwhile: newer than the cutoff, which held still.
			fresh := writeDrop(t, dropDir, "late.md", "written while locked")
			(&SyncCmd{}).collectDropFiles(root, m)
			got := unprocessedDropFiles(root, "testkb", entry)
			for _, p := range got {
				if p == old {
					t.Errorf("the old drop replayed after access came back: %v", got)
				}
			}
			found := false
			for _, p := range got {
				found = found || p == fresh
			}
			if !found {
				t.Errorf("the drop written while locked must be collected, got %v", got)
			}
		})
	}
}

// TestDropLedgerUnreadableHoldsDropsAndKeepsLedger: a ledger that exists
// but cannot be read (here a directory in its place) is never replaced by
// a fresh seed, and nothing is staged until it is fixed.
func TestDropLedgerUnreadableHoldsDropsAndKeepsLedger(t *testing.T) {
	root := t.TempDir()
	proj := t.TempDir()
	writeDrop(t, filepath.Join(proj, ".claude", "testkb"), "new.md", "new")
	entry := &ProjectEntry{Name: "proj", Path: proj}
	ledger := consumedDropsLedgerPath(root, entry)
	if err := os.MkdirAll(ledger, 0o755); err != nil {
		t.Fatal(err)
	}
	if ensureDropLedger(root, "testkb", entry) {
		t.Fatal("an unreadable ledger must not count as ready")
	}
	if !dirExists(ledger) {
		t.Fatal("the unreadable ledger was replaced")
	}
}

// TestCollectDropFilesDryRunWritesNothing: --dry-run counts the drops it
// would collect but stages none, so a later real sync does not extract
// copies a dry run left behind.
func TestCollectDropFilesDryRunWritesNothing(t *testing.T) {
	tests := []struct {
		name       string
		dryRun     bool
		wantStaged int
	}{
		{name: "dry run stages nothing", dryRun: true, wantStaged: 0},
		{name: "real run stages the drop", dryRun: false, wantStaged: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, "scribe.yaml"), []byte("kb_name: testkb\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			proj := t.TempDir()
			writeDrop(t, filepath.Join(proj, ".claude", "testkb"), "note.md", "body")
			// Already extracted and unchanged, so only the drop can
			// schedule it.
			entry := &ProjectEntry{
				Name:          "proj",
				Path:          proj,
				LastSHA:       "deadbeef",
				LastExtracted: time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
			}
			m := &Manifest{Projects: map[string]*ProjectEntry{proj: entry}}

			s := &SyncCmd{DryRun: tc.dryRun}
			if n := s.collectDropFiles(root, m); n != 1 {
				t.Fatalf("want 1 drop counted, got %d", n)
			}
			staging := dropStagingDir(root, "proj")
			if got := len(stagedDrops(staging)); got != tc.wantStaged {
				t.Errorf("want %d staged, got %d", tc.wantStaged, got)
			}
			if tc.dryRun && dirExists(staging) {
				t.Errorf("dry run must not create %s", staging)
			}
			// The real run stages the drop before planning; the dry run
			// must plan the same extraction without staging it.
			if got := s.projectsNeedingExtraction(root, m); len(got) != 1 {
				t.Errorf("drop must schedule the project; got %v", got)
			}
		})
	}
}

// TestFinishDropStagingRecordsConsumedDigests: consumed drops — including
// one parked in drops-unextracted/ before finishDropStaging runs — go into
// the ledger; a deferred drop does not, so a later copy of it is collected.
func TestFinishDropStagingRecordsConsumedDigests(t *testing.T) {
	root := t.TempDir()
	staging := dropStagingDir(root, "proj")
	used := writeDrop(t, staging, "used.md", "used")
	parked := writeDrop(t, staging, "parked.md", "parked")
	writeDrop(t, staging, "deferred.md", "deferred")
	digests := stagedDropDigests(staging)
	parkUnextractedDrops(root, "proj", []string{parked})

	finishDropStaging(root, "proj", staging, []string{used, parked}, digests, &ProjectEntry{Name: "proj"}, "2026-09-03T00:00:00Z")

	ledger, ok, err := loadConsumedDrops(root, &ProjectEntry{Name: "proj"})
	if !ok || err != nil {
		t.Fatalf("finishDropStaging must write the ledger (exists %v, err %v)", ok, err)
	}
	for body, want := range map[string]bool{"used": true, "parked": true, "deferred": false} {
		if _, got := ledger[sha256.Sum256([]byte(body))]; got != want {
			t.Errorf("%s: in ledger = %v, want %v", body, got, want)
		}
	}
}
