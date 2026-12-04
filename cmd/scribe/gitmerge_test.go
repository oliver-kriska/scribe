package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// setupCloneWithConflict builds origin + two clones and produces a
// pull conflict in every `rels` path: clone A pushes one version, clone
// B commits a different one on the same base. Returns clone B's path,
// ready for pullRebase to hit the conflict.
func setupCloneWithConflict(t *testing.T, rels ...string) string {
	t.Helper()

	origin := filepath.Join(t.TempDir(), "origin.git")
	gitRun(t, t.TempDir(), "init", "-q", "--bare", origin)

	seed := initTestGitRepo(t, "Seeder")
	for _, rel := range rels {
		writeKBFile(t, seed, rel, "base content\n")
	}
	gitRun(t, seed, "add", ".")
	gitRun(t, seed, "commit", "-q", "-m", "base")
	gitRun(t, seed, "remote", "add", "origin", origin)
	gitRun(t, seed, "push", "-q", "-u", "origin", "HEAD:main")

	cloneA := filepath.Join(t.TempDir(), "a")
	gitRun(t, t.TempDir(), "clone", "-q", origin, cloneA)
	gitRun(t, cloneA, "config", "user.name", "Alice")
	gitRun(t, cloneA, "config", "user.email", "a@example.com")
	for _, rel := range rels {
		writeKBFile(t, cloneA, rel, "alice version\n")
	}
	gitRun(t, cloneA, "add", ".")
	gitRun(t, cloneA, "commit", "-q", "-m", "alice change")
	gitRun(t, cloneA, "push", "-q", "origin", "HEAD:main")

	// Clone B happens after A pushed, so rewind to the base commit and
	// commit conflicting changes there.
	cloneB := filepath.Join(t.TempDir(), "b")
	gitRun(t, t.TempDir(), "clone", "-q", origin, cloneB)
	gitRun(t, cloneB, "config", "user.name", "Bob")
	gitRun(t, cloneB, "config", "user.email", "b@example.com")
	gitRun(t, cloneB, "reset", "-q", "--hard", "HEAD~1")
	for _, rel := range rels {
		writeKBFile(t, cloneB, rel, "bob version\n")
	}
	gitRun(t, cloneB, "add", ".")
	gitRun(t, cloneB, "commit", "-q", "-m", "bob change")

	return cloneB
}

func TestPullRebaseAutoResolvesDerivedConflict(t *testing.T) {
	clone := setupCloneWithConflict(t, "wiki/_index.md")
	logs := captureSlog(t)

	ok, pulled, err := pullRebase(clone)
	if err != nil {
		t.Fatalf("pullRebase should auto-resolve a derived-file conflict, got: %v", err)
	}
	if !ok || !pulled {
		t.Errorf("pullRebase = (ok=%v, pulled=%v), want (true, true)", ok, pulled)
	}
	if rebaseInProgress(clone) {
		t.Error("rebase left in progress")
	}
	data, err := os.ReadFile(filepath.Join(clone, "wiki", "_index.md"))
	if err != nil {
		t.Fatal(err)
	}
	if firstConflictMarkerLine(data) != 0 {
		t.Errorf("conflict markers left in _index.md:\n%s", data)
	}
	if got := conflictedFiles(clone); len(got) != 0 {
		t.Errorf("unmerged files remain: %v", got)
	}
	if !strings.Contains(logs.String(), "pull conflict in wiki/_index.md: kept local side") {
		t.Errorf("log does not name the resolved file and how:\n%s", logs.String())
	}
}

// TestPullRebaseAutoResolvesAllDerivedFiles automates PR #1's manual
// verification #4 across the FULL derived set: two machines touching
// _index.md, _backlinks.json, and _digest.md concurrently must pull
// clean — every derived file resolves without manual intervention in a
// single rebase, not just the index.
func TestPullRebaseAutoResolvesAllDerivedFiles(t *testing.T) {
	derived := []string{"wiki/_index.md", "wiki/_backlinks.json", "wiki/_digest.md"}
	clone := setupCloneWithConflict(t, derived...)

	ok, pulled, err := pullRebase(clone)
	if err != nil {
		t.Fatalf("pullRebase must auto-resolve all derived files, got: %v", err)
	}
	if !ok || !pulled {
		t.Errorf("pullRebase = (ok=%v, pulled=%v), want (true, true)", ok, pulled)
	}
	if rebaseInProgress(clone) {
		t.Error("rebase left in progress")
	}
	if got := conflictedFiles(clone); len(got) != 0 {
		t.Errorf("unmerged files remain: %v", got)
	}
	for _, rel := range derived {
		data, err := os.ReadFile(filepath.Join(clone, filepath.FromSlash(rel)))
		if err != nil {
			t.Errorf("%s missing after auto-resolve: %v", rel, err)
			continue
		}
		if firstConflictMarkerLine(data) != 0 {
			t.Errorf("conflict markers left in %s:\n%s", rel, data)
		}
	}
}

func TestPullRebaseAbortsOnArticleConflict(t *testing.T) {
	clone := setupCloneWithConflict(t, "wiki/real-article.md")

	ok, _, err := pullRebase(clone)
	if err == nil {
		t.Fatal("pullRebase should fail on an article conflict")
	}
	if ok {
		t.Error("pullRebase reported ok despite conflict")
	}
	if !strings.Contains(err.Error(), "wiki/real-article.md") {
		t.Errorf("error %q does not name the conflicted file", err)
	}
	// The rebase must be aborted — a cron run must never leave the repo
	// mid-rebase with markers on disk.
	if rebaseInProgress(clone) {
		t.Error("rebase left in progress after abort path")
	}
	data, err := os.ReadFile(filepath.Join(clone, "wiki", "real-article.md"))
	if err != nil {
		t.Fatal(err)
	}
	if firstConflictMarkerLine(data) != 0 {
		t.Errorf("conflict markers left on disk after abort:\n%s", data)
	}
	if string(data) != "bob version\n" {
		t.Errorf("working tree not restored to local commit; got %q", data)
	}
}

func TestPullRebaseMixedConflictAborts(t *testing.T) {
	// Derived + article conflicting together: the article wins — abort,
	// never half-resolve.
	clone := setupCloneWithConflict(t, "wiki/_index.md", "wiki/real-article.md")

	ok, _, err := pullRebase(clone)
	if err == nil || ok {
		t.Fatalf("mixed conflict must fail, got (ok=%v, err=%v)", ok, err)
	}
	if rebaseInProgress(clone) {
		t.Error("rebase left in progress after mixed-conflict abort")
	}
	data, _ := os.ReadFile(filepath.Join(clone, "wiki", "real-article.md"))
	if string(data) != "bob version\n" {
		t.Errorf("working tree not restored; got %q", data)
	}
}

// setupCloneContentConflict is setupCloneWithConflict with explicit
// per-side content for a single path — needed for the semantic-merge
// tests where the merge result depends on what each side wrote.
func setupCloneContentConflict(t *testing.T, rel, base, alice, bob string) string {
	t.Helper()

	origin := filepath.Join(t.TempDir(), "origin.git")
	gitRun(t, t.TempDir(), "init", "-q", "--bare", origin)

	seed := initTestGitRepo(t, "Seeder")
	writeKBFile(t, seed, rel, base)
	gitRun(t, seed, "add", ".")
	gitRun(t, seed, "commit", "-q", "-m", "base")
	gitRun(t, seed, "remote", "add", "origin", origin)
	gitRun(t, seed, "push", "-q", "-u", "origin", "HEAD:main")

	cloneA := filepath.Join(t.TempDir(), "a")
	gitRun(t, t.TempDir(), "clone", "-q", origin, cloneA)
	gitRun(t, cloneA, "config", "user.name", "Alice")
	gitRun(t, cloneA, "config", "user.email", "a@example.com")
	writeKBFile(t, cloneA, rel, alice)
	gitRun(t, cloneA, "add", ".")
	gitRun(t, cloneA, "commit", "-q", "-m", "alice change")
	gitRun(t, cloneA, "push", "-q", "origin", "HEAD:main")

	cloneB := filepath.Join(t.TempDir(), "b")
	gitRun(t, t.TempDir(), "clone", "-q", origin, cloneB)
	gitRun(t, cloneB, "config", "user.name", "Bob")
	gitRun(t, cloneB, "config", "user.email", "b@example.com")
	gitRun(t, cloneB, "reset", "-q", "--hard", "HEAD~1")
	writeKBFile(t, cloneB, rel, bob)
	gitRun(t, cloneB, "add", ".")
	gitRun(t, cloneB, "commit", "-q", "-m", "bob change")

	return cloneB
}

// TestPullRebaseMergesLedgerConflict: the normal team case — two
// members extract different repos in the same cron slot. The pull must
// merge, not wedge, and keep BOTH entries.
func TestPullRebaseMergesLedgerConflict(t *testing.T) {
	clone := setupCloneContentConflict(t, "scripts/extraction-ledger.json",
		`{"repos":{}}`+"\n",
		`{"repos":{"github.com/org/alpha":{"sha":"aaa","extracted_at":"2026-06-10T10:00:00Z","by":"alice"}}}`+"\n",
		`{"repos":{"github.com/org/beta":{"sha":"bbb","extracted_at":"2026-06-10T11:00:00Z","by":"bob"}}}`+"\n")

	ok, _, err := pullRebase(clone)
	if err != nil {
		t.Fatalf("ledger conflict must merge, got: %v", err)
	}
	if !ok || rebaseInProgress(clone) {
		t.Fatalf("pull did not complete cleanly (ok=%v)", ok)
	}
	led := loadLedger(clone)
	if _, found := led.lookup("github.com/org/alpha"); !found {
		t.Error("remote side's ledger entry lost in merge")
	}
	if e, found := led.lookup("github.com/org/beta"); !found || e.SHA != "bbb" {
		t.Errorf("local side's ledger entry lost in merge: %+v", e)
	}
}

// TestPullRebaseLedgerSameKeyNewestWins: both sides re-extracted the
// SAME repo — the newer extraction wins deterministically on every
// machine, so the merged file converges.
func TestPullRebaseLedgerSameKeyNewestWins(t *testing.T) {
	clone := setupCloneContentConflict(t, "scripts/extraction-ledger.json",
		`{"repos":{}}`+"\n",
		`{"repos":{"github.com/org/x":{"sha":"older","extracted_at":"2026-06-10T10:00:00Z","by":"alice"}}}`+"\n",
		`{"repos":{"github.com/org/x":{"sha":"newer","extracted_at":"2026-06-10T11:30:00Z","by":"bob"}}}`+"\n")

	if _, _, err := pullRebase(clone); err != nil {
		t.Fatalf("same-key ledger conflict must merge, got: %v", err)
	}
	e, found := loadLedger(clone).lookup("github.com/org/x")
	if !found || e.SHA != "newer" || e.By != "bob" {
		t.Errorf("newest entry did not win: %+v", e)
	}
}

// TestPullRebaseLeaseRemoteWins: a lease claim race resolves in the
// remote's favor (first push wins); the loser's local file then shows
// the winner so the acquire re-check backs off. The loser's replayed
// commit becomes empty, which exercises the rebase --skip path.
func TestPullRebaseLeaseRemoteWins(t *testing.T) {
	now := time.Now()
	leaseJSON := func(host string) string {
		return `{"host":"` + host + `","acquired_at":"` + now.UTC().Format(time.RFC3339) +
			`","expires_at":"` + now.Add(time.Hour).UTC().Format(time.RFC3339) + `"}` + "\n"
	}
	clone := setupCloneContentConflict(t, "scripts/dream-lease.json",
		`{"host":"nobody","acquired_at":"2026-01-01T00:00:00Z","expires_at":"2026-01-01T00:00:00Z"}`+"\n",
		leaseJSON("alice-mb"), leaseJSON("bob-mb"))

	if _, _, err := pullRebase(clone); err != nil {
		t.Fatalf("lease conflict must merge, got: %v", err)
	}
	if rebaseInProgress(clone) {
		t.Fatal("rebase left in progress")
	}
	lease := readDreamLease(clone)
	if lease == nil || lease.Host != "alice-mb" {
		t.Errorf("remote claim did not win the race: %+v", lease)
	}
}

// TestPullRebaseLogUnion: log.md is append-only from every machine —
// the merge keeps both tails.
func TestPullRebaseLogUnion(t *testing.T) {
	clone := setupCloneContentConflict(t, "log.md",
		"## log\n",
		"## log\nalice did a sync\n",
		"## log\nbob did a dream\n")

	if _, _, err := pullRebase(clone); err != nil {
		t.Fatalf("log conflict must merge, got: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(clone, "log.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"alice did a sync", "bob did a dream"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("merged log lost %q:\n%s", want, data)
		}
	}
	if firstConflictMarkerLine(data) != 0 {
		t.Errorf("conflict markers in merged log:\n%s", data)
	}
}

func TestMergeUnionLines(t *testing.T) {
	got := string(mergeUnionLines([]byte("a\nb\n"), []byte("a\nc\n")))
	if got != "a\nb\nc\n" {
		t.Errorf("union = %q, want a/b/c", got)
	}
	if got := string(mergeUnionLines(nil, []byte("x\n"))); got != "x\n" {
		t.Errorf("nil ours = %q", got)
	}
	if got := string(mergeUnionLines([]byte("x\n"), nil)); got != "x\n" {
		t.Errorf("nil theirs = %q", got)
	}
	// Identical sides stay identical (no duplicated tail).
	if got := string(mergeUnionLines([]byte("a\nb\n"), []byte("a\nb\n"))); got != "a\nb\n" {
		t.Errorf("identical sides = %q", got)
	}
}

func TestLedgerEntryNewer(t *testing.T) {
	older := ledgerEntry{ExtractedAt: "2026-06-10T10:00:00Z"}
	newer := ledgerEntry{ExtractedAt: "2026-06-10T11:00:00Z"}
	if !ledgerEntryNewer(newer, older) || ledgerEntryNewer(older, newer) {
		t.Error("RFC3339 comparison wrong")
	}
	// Unparseable timestamps fall back to string compare, never panic.
	if ledgerEntryNewer(ledgerEntry{ExtractedAt: "bad"}, ledgerEntry{ExtractedAt: "worse"}) {
		t.Error("string fallback wrong")
	}
}

func TestAutoResolveNoopOnCleanRepo(t *testing.T) {
	if resolved, err := autoResolveDerivedConflicts(t.TempDir(), minRebaseRounds); resolved || err != nil {
		t.Errorf("auto-resolve on non-repo = (%v, %v), want (false, nil)", resolved, err)
	}
	repo := initTestGitRepo(t, "Clean")
	if resolved, err := autoResolveDerivedConflicts(repo, minRebaseRounds); resolved || err != nil {
		t.Errorf("auto-resolve on clean repo = (%v, %v), want (false, nil)", resolved, err)
	}
}

// TestPullRebaseMergesSessionsLogConflict: the case that wedged a
// two-machine KB. Both sides mined different sessions and both bumped
// last_scan; the union must keep every processed id and the later scan.
func TestPullRebaseMergesSessionsLogConflict(t *testing.T) {
	clone := setupCloneContentConflict(t, "wiki/_sessions_log.json",
		`{"last_scan":"2026-06-10T09:00:00Z","processed":{}}`+"\n",
		`{"last_scan":"2026-06-10T10:00:00Z","processed":{"sess-a":{"extracted":"2026-06-10T10:00:00Z","project":"alpha"}}}`+"\n",
		`{"last_scan":"2026-06-10T11:00:00Z","processed":{"sess-b":{"extracted":"2026-06-10T11:00:00Z","project":"beta"}}}`+"\n")
	logs := captureSlog(t)

	ok, _, err := pullRebase(clone)
	if err != nil {
		t.Fatalf("sessions-log conflict must merge, got: %v", err)
	}
	if !strings.Contains(logs.String(), "pull conflict in wiki/_sessions_log.json: merged both sides") {
		t.Errorf("log does not name the merged file:\n%s", logs.String())
	}
	if !ok || rebaseInProgress(clone) {
		t.Fatalf("pull did not complete cleanly (ok=%v)", ok)
	}
	v, err := loadSessionsLogView(clone)
	if err != nil {
		t.Fatalf("load merged sessions log: %v", err)
	}
	if _, found := v.processed["sess-a"]; !found {
		t.Error("remote side's session lost in merge")
	}
	if _, found := v.processed["sess-b"]; !found {
		t.Error("local side's session lost in merge")
	}
	if got, _ := v.raw["last_scan"].(string); got != "2026-06-10T11:00:00Z" {
		t.Errorf("last_scan = %q, want the later of the two sides", got)
	}
}

// The codex ledger shares the shape, so it shares the handler.
func TestPullRebaseMergesCodexSessionsLogConflict(t *testing.T) {
	clone := setupCloneContentConflict(t, "wiki/_codex_sessions_log.json",
		`{"processed":{}}`+"\n",
		`{"processed":{"cdx-a":{"extracted":"2026-06-10T10:00:00Z"}}}`+"\n",
		`{"processed":{"cdx-b":{"extracted":"2026-06-10T11:00:00Z"}}}`+"\n")

	if _, _, err := pullRebase(clone); err != nil {
		t.Fatalf("codex sessions-log conflict must merge, got: %v", err)
	}
	ids := loadProcessedCodexIDs(clone)
	if !ids["cdx-a"] || !ids["cdx-b"] {
		t.Errorf("codex merge lost an id: %v", ids)
	}
}

func TestMergeSessionsLogContent(t *testing.T) {
	t.Run("legacy bare-string entries survive", func(t *testing.T) {
		out := mergeSessionsLogContent(
			[]byte(`{"processed":{"old":"2026-01-01T00:00:00Z"}}`),
			[]byte(`{"processed":{"new":{"extracted":"2026-02-01T00:00:00Z"}}}`))
		var doc struct {
			Processed map[string]json.RawMessage `json:"processed"`
		}
		if err := json.Unmarshal(out, &doc); err != nil {
			t.Fatalf("merged output is not valid JSON: %v", err)
		}
		if len(doc.Processed) != 2 {
			t.Errorf("want both entries, got %d: %s", len(doc.Processed), out)
		}
	})

	t.Run("same id keeps the newer extraction", func(t *testing.T) {
		out := mergeSessionsLogContent(
			[]byte(`{"processed":{"x":{"extracted":"2026-01-01T00:00:00Z","project":"old"}}}`),
			[]byte(`{"processed":{"x":{"extracted":"2026-03-01T00:00:00Z","project":"new"}}}`))
		if !strings.Contains(string(out), `"new"`) {
			t.Errorf("newer entry did not win: %s", out)
		}
	})

	t.Run("unknown top-level keys are preserved", func(t *testing.T) {
		out := mergeSessionsLogContent(
			[]byte(`{"processed":{},"future_field":{"a":1}}`),
			[]byte(`{"processed":{}}`))
		if !strings.Contains(string(out), "future_field") {
			t.Errorf("unknown key dropped: %s", out)
		}
	})

	// A garbage side must not lose the other: the merge refuses (nil) and
	// the conflict goes to a person, instead of the garbage side's
	// entries being dropped as if it were empty.
	t.Run("garbage on one side refuses the merge", func(t *testing.T) {
		valid := []byte(`{"processed":{"keep":{"extracted":"2026-01-01T00:00:00Z"}}}`)
		for _, out := range [][]byte{
			mergeSessionsLogContent(valid, []byte(`not json at all`)),
			mergeSessionsLogContent([]byte(`not json at all`), valid),
			mergeSessionsLogContent(valid, []byte(`{"processed":"oops"}`)),
		} {
			if out != nil {
				t.Errorf("garbage side must refuse the merge, got %s", out)
			}
		}
	})

	t.Run("remine skip mark survives a tie on either side", func(t *testing.T) {
		plain := []byte(`{"processed":{"x":{"extracted":"2026-01-01T00:00:00Z","through_seq":10}}}`)
		marked := []byte(`{"processed":{"x":{"extracted":"2026-01-01T00:00:00Z","through_seq":10,"remine_skip":"ccrider_no_messages"}}}`)
		for _, out := range [][]byte{mergeSessionsLogContent(plain, marked), mergeSessionsLogContent(marked, plain)} {
			if !strings.Contains(string(out), `"remine_skip": "ccrider_no_messages"`) {
				t.Errorf("mark dropped: %s", out)
			}
		}
	})

	t.Run("remine skip mark for an older watermark is not carried", func(t *testing.T) {
		newer := []byte(`{"processed":{"x":{"extracted":"2026-02-01T00:00:00Z","through_seq":20}}}`)
		older := []byte(`{"processed":{"x":{"extracted":"2026-01-01T00:00:00Z","through_seq":10,"remine_skip":"ccrider_no_messages"}}}`)
		if out := mergeSessionsLogContent(older, newer); strings.Contains(string(out), "remine_skip") {
			t.Errorf("stale mark carried onto a newer mine: %s", out)
		}
		// Same, when the marked side wins on time but the other has the
		// higher watermark: withHigherWatermark must drop the old mark.
		laterMarked := []byte(`{"processed":{"x":{"extracted":"2026-03-01T00:00:00Z","through_seq":10,"remine_skip":"ccrider_no_messages"}}}`)
		if out := mergeSessionsLogContent(laterMarked, newer); strings.Contains(string(out), "remine_skip") {
			t.Errorf("mark kept after the watermark was raised: %s", out)
		}
	})

	t.Run("output is deterministic", func(t *testing.T) {
		a := []byte(`{"last_scan":"2026-01-01T00:00:00Z","processed":{"a":{"extracted":"2026-01-01T00:00:00Z"}}}`)
		b := []byte(`{"last_scan":"2026-02-01T00:00:00Z","processed":{"b":{"extracted":"2026-02-01T00:00:00Z"}}}`)
		first, second := mergeSessionsLogContent(a, b), mergeSessionsLogContent(a, b)
		if !bytes.Equal(first, second) {
			t.Errorf("merge is not deterministic:\n%s\n---\n%s", first, second)
		}
	})
}

func TestPullRebaseMergesTimestampMapConflict(t *testing.T) {
	for _, rel := range []string{"wiki/_contextualized_log.json", "wiki/_contextualized_wiki_log.json", "wiki/_absorb_log.json"} {
		t.Run(rel, func(t *testing.T) {
			clone := setupCloneContentConflict(t, rel,
				`{}`+"\n",
				`{"a.md":{"sha":"aa","at":"2026-06-10T10:00:00Z"}}`+"\n",
				`{"b.md":"2026-06-10T11:00:00Z"}`+"\n")

			ok, _, err := pullRebase(clone)
			if err != nil {
				t.Fatalf("%s conflict must merge, got: %v", rel, err)
			}
			if !ok || rebaseInProgress(clone) {
				t.Fatalf("pull did not complete cleanly (ok=%v)", ok)
			}
			merged := loadJSONMap(filepath.Join(clone, rel))
			if merged["a.md"] == nil || merged["b.md"] == nil {
				t.Errorf("merge lost an entry: %v", merged)
			}
		})
	}
}

func TestMergeTimestampMapContent(t *testing.T) {
	t.Run("same key keeps the newer string timestamp", func(t *testing.T) {
		out := mergeTimestampMapContent(
			[]byte(`{"x.md":"2026-01-01T00:00:00Z"}`),
			[]byte(`{"x.md":"2026-03-01T00:00:00Z"}`))
		if !strings.Contains(string(out), "2026-03-01") {
			t.Errorf("newer timestamp did not win: %s", out)
		}
	})

	// The newer entry is on theirs: with no `at` support both entries
	// are unparseable, ours stands, and this fails.
	t.Run("same key keeps the newer at field", func(t *testing.T) {
		out := mergeTimestampMapContent(
			[]byte(`{"x.md":{"sha":"old","at":"2026-01-01T00:00:00Z"}}`),
			[]byte(`{"x.md":{"sha":"new","at":"2026-03-01T00:00:00Z"}}`))
		if !strings.Contains(string(out), `"new"`) {
			t.Errorf("newer absorb entry did not win: %s", out)
		}
	})

	t.Run("trailing garbage after a valid object is recovered", func(t *testing.T) {
		out := mergeTimestampMapContent(
			[]byte(`{"ours.md":"2026-01-01T00:00:00Z"}`),
			[]byte("{\"theirs.md\":\"2026-02-01T00:00:00Z\"}\n}garbage"))
		var doc map[string]json.RawMessage
		if err := json.Unmarshal(out, &doc); err != nil || doc["ours.md"] == nil || doc["theirs.md"] == nil {
			t.Errorf("an entry was lost: %s (err %v)", out, err)
		}
	})

	t.Run("unparseable non-empty side refuses the merge", func(t *testing.T) {
		for _, sides := range [][2]string{
			{`{"keep.md":"2026-01-01T00:00:00Z"}`, `not json`},
			{`not json`, `{"keep.md":"2026-01-01T00:00:00Z"}`},
		} {
			if out := mergeTimestampMapContent([]byte(sides[0]), []byte(sides[1])); out != nil {
				t.Errorf("merge(%q, %q) = %s, want nil (refused)", sides[0], sides[1], out)
			}
		}
	})

	t.Run("empty side is an empty map", func(t *testing.T) {
		out := mergeTimestampMapContent(nil, []byte(`{"keep.md":"2026-01-01T00:00:00Z"}`))
		if !strings.Contains(string(out), "keep.md") {
			t.Errorf("valid side lost next to a missing one: %s", out)
		}
	})
}

func TestMergeOutcomesContent(t *testing.T) {
	shared := `{"timestamp":"2026-06-01T00:00:00Z","label":"session","commit_sha":"base"}`
	remote := `{"timestamp":"2026-06-03T00:00:00Z","label":"session","commit_sha":"remote"}`
	local := `{"timestamp":"2026-06-02T00:00:00Z","label":"session","commit_sha":"local"}`
	out := mergeOutcomesContent(
		[]byte(`{"entries":[`+shared+`,`+remote+`]}`),
		[]byte(`{"entries":[`+shared+`,`+local+`]}`))

	var doc struct {
		Entries []struct {
			CommitSHA string `json:"commit_sha"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatalf("merged output is not valid JSON: %v", err)
	}
	shas := make([]string, 0, len(doc.Entries))
	for _, e := range doc.Entries {
		shas = append(shas, e.CommitSHA)
	}
	if got, want := strings.Join(shas, ","), "base,local,remote"; got != want {
		t.Errorf("entries = %s, want %s (deduped, oldest first)", got, want)
	}
}

func TestMergeOutcomesContentEdgeCases(t *testing.T) {
	t.Run("shared entry indented differently is kept once", func(t *testing.T) {
		out := mergeOutcomesContent(
			[]byte(`{"entries":[{"timestamp":"2026-06-01T00:00:00Z","commit_sha":"base"}]}`),
			[]byte("{\n  \"entries\": [\n    {\n      \"timestamp\": \"2026-06-01T00:00:00Z\",\n      \"commit_sha\": \"base\"\n    }\n  ]\n}\n"))
		if n := strings.Count(string(out), `"base"`); n != 1 {
			t.Errorf("shared entry appears %d times, want 1: %s", n, out)
		}
	})

	t.Run("unknown top-level keys are preserved", func(t *testing.T) {
		out := mergeOutcomesContent([]byte(`{"entries":[],"future_field":1}`), []byte(`{"entries":[]}`))
		if !strings.Contains(string(out), "future_field") {
			t.Errorf("unknown key dropped: %s", out)
		}
	})

	t.Run("trailing garbage after a valid object is recovered", func(t *testing.T) {
		out := mergeOutcomesContent(
			[]byte(`{"entries":[{"commit_sha":"ours"}]}`),
			[]byte("{\"entries\":[{\"commit_sha\":\"theirs\"}]}\n]}garbage"))
		if !strings.Contains(string(out), `"ours"`) || !strings.Contains(string(out), `"theirs"`) {
			t.Errorf("an entry was lost: %s", out)
		}
	})

	t.Run("unparseable non-empty side refuses the merge", func(t *testing.T) {
		for _, sides := range [][2]string{
			{`not json`, `{"entries":[{"commit_sha":"keep"}]}`},
			{`{"entries":[{"commit_sha":"keep"}]}`, `not json`},
			{`{"entries":"not a list"}`, `{"entries":[{"commit_sha":"keep"}]}`},
		} {
			if out := mergeOutcomesContent([]byte(sides[0]), []byte(sides[1])); out != nil {
				t.Errorf("merge(%q, %q) = %s, want nil (refused)", sides[0], sides[1], out)
			}
		}
	})
}

// TestPullRebaseAbortsOnUnparseableLogSide: a side the merger can't
// parse must abort the rebase for a human merge, not commit the other
// side alone (which would drop every entry of the corrupt one).
func TestPullRebaseAbortsOnUnparseableLogSide(t *testing.T) {
	const rel = "wiki/_absorb_log.json"
	clone := setupCloneContentConflict(t, rel,
		`{}`+"\n",
		`{"a.md":{"sha":"aa","at":"2026-06-10T10:00:00Z"}}`+"\n",
		"not json\n")

	ok, _, err := pullRebase(clone)
	if err == nil || ok {
		t.Fatalf("pull must fail on an unmergeable %s, got ok=%v err=%v", rel, ok, err)
	}
	if !strings.Contains(err.Error(), "does not parse") {
		t.Errorf("abort message does not say why the merge failed: %v", err)
	}
	if rebaseInProgress(clone) {
		t.Fatal("rebase left in progress; it must be aborted")
	}
	if got, _ := os.ReadFile(filepath.Join(clone, rel)); string(got) != "not json\n" {
		t.Errorf("local file not restored after abort: %q", got)
	}
}

// TestSemanticResolveRefusesSymlink: a conflicted path that is a
// symlink (committable by any teammate) must not be written through.
func TestSemanticResolveRefusesSymlink(t *testing.T) {
	const rel = "wiki/_absorb_log.json"
	clone := setupCloneContentConflict(t, rel,
		`{}`+"\n",
		`{"a.md":"2026-06-10T10:00:00Z"}`+"\n",
		`{"b.md":"2026-06-10T11:00:00Z"}`+"\n")
	if _, err := runCmdErr(clone, "git", "pull", "--rebase"); err == nil || !rebaseInProgress(clone) {
		t.Fatalf("expected a conflicted rebase, got err=%v", err)
	}
	t.Cleanup(func() { _, _ = runCmdErr(clone, "git", "rebase", "--abort") })

	outside := filepath.Join(t.TempDir(), "outside.json")
	if err := os.WriteFile(outside, []byte("outside\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(clone, rel)
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}

	if err := semanticResolve(clone, rel); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("semanticResolve through a symlink = %v; want a refusal naming the reason", err)
	}
	if got, _ := os.ReadFile(outside); string(got) != "outside\n" {
		t.Errorf("symlink target was written: %q", got)
	}
}

// TestSemanticResolveRefusesSymlinkedParent: the file itself is regular,
// but its directory is a symlink leading out of the KB (symlinkEscapes).
// Lstat on the file follows the parent link, so only the escape check
// stands between the merge and a write outside the repo.
func TestSemanticResolveRefusesSymlinkedParent(t *testing.T) {
	const rel = "wiki/_absorb_log.json"
	clone := setupCloneContentConflict(t, rel,
		`{}`+"\n",
		`{"a.md":"2026-06-10T10:00:00Z"}`+"\n",
		`{"b.md":"2026-06-10T11:00:00Z"}`+"\n")
	if _, err := runCmdErr(clone, "git", "pull", "--rebase"); err == nil || !rebaseInProgress(clone) {
		t.Fatalf("expected a conflicted rebase, got err=%v", err)
	}

	outsideDir := filepath.Join(t.TempDir(), "wiki")
	wikiDir := filepath.Join(clone, "wiki")
	if err := os.Rename(wikiDir, outsideDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDir, wikiDir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.Remove(wikiDir)
		_ = os.Rename(outsideDir, wikiDir)
		_, _ = runCmdErr(clone, "git", "rebase", "--abort")
	})
	outside := filepath.Join(outsideDir, "_absorb_log.json")
	before, err := os.ReadFile(outside)
	if err != nil {
		t.Fatal(err)
	}

	if err := semanticResolve(clone, rel); err == nil || !strings.Contains(err.Error(), "symlink leading outside the KB") {
		t.Errorf("semanticResolve through a symlinked parent = %v; want a refusal naming the reason", err)
	}
	if got, _ := os.ReadFile(outside); !bytes.Equal(got, before) {
		t.Errorf("file behind the symlinked parent was written: %q", got)
	}
}

// TestPullRebaseRollsBackEarlierRoundLines: round one merges the log, round
// two stops on a file only a person can merge and aborts the rebase. The
// round-one merge is undone, so its line must not read as done.
func TestPullRebaseRollsBackEarlierRoundLines(t *testing.T) {
	const rel = "wiki/_absorb_log.json"
	clone := setupCloneContentConflict(t, rel,
		`{}`+"\n",
		`{"a.md":"2026-06-10T10:00:00Z"}`+"\n",
		`{"b.md":"2026-06-10T11:00:00Z"}`+"\n")
	origin := strings.TrimSpace(runCmd(clone, "git", "remote", "get-url", "origin"))
	mate := filepath.Join(t.TempDir(), "mate")
	gitRun(t, t.TempDir(), "clone", "-q", origin, mate)
	gitRun(t, mate, "config", "user.name", "Mate")
	gitRun(t, mate, "config", "user.email", "m@example.com")
	writeKBFile(t, mate, "README.md", "mate\n")
	gitRun(t, mate, "add", ".")
	gitRun(t, mate, "commit", "-q", "-m", "mate readme")
	gitRun(t, mate, "push", "-q", "origin", "HEAD:main")
	writeKBFile(t, clone, "README.md", "bob\n")
	gitRun(t, clone, "add", ".")
	gitRun(t, clone, "commit", "-q", "-m", "bob readme")
	logs := captureSlog(t)

	ok, _, err := pullRebase(clone)
	if err == nil || ok || !strings.Contains(err.Error(), "README.md needs manual resolution") {
		t.Fatalf("pull must abort on the README conflict, got ok=%v err=%v", ok, err)
	}
	if rebaseInProgress(clone) {
		t.Fatal("rebase left in progress; it must be aborted")
	}
	got := logs.String()
	if !strings.Contains(got, "pull conflict in "+rel+": merged both sides (rolled back)") {
		t.Errorf("log does not mark the round-one merge as rolled back:\n%s", got)
	}
	if strings.Contains(got, "merged both sides\"") || strings.Contains(got, "merged both sides\n") {
		t.Errorf("log reports the rolled-back merge as done:\n%s", got)
	}
}

// TestSemanticMergers_OrderIndependent: the merge driver hands a
// semantic merger the sides in git's order (ours = current), which the
// two machines see the other way round, so every merger the driver can
// reach must write the same bytes for (A, B) and (B, A) — including
// equal, missing and unparseable timestamps and colliding top-level keys.
func TestSemanticMergers_OrderIndependent(t *testing.T) {
	cases := []struct{ name, rel, a, b string }{
		{
			"outcomes equal timestamps", "wiki/_extraction_outcomes.json",
			`{"entries":[{"project":"a","timestamp":"2026-12-01T10:00:00Z"}],"version":1}`,
			`{"entries":[{"project":"b","timestamp":"2026-12-01T10:00:00Z"}],"version":2}`,
		},
		{
			"outcomes missing timestamps", "wiki/_extraction_outcomes.json",
			`{"entries":[{"project":"z"},{"project":"a","timestamp":"2026-12-01T10:00:00Z"}]}`,
			`{"entries":[{"project":"b"}],"note":"x"}`,
		},
		{
			"timestamp map tie", "wiki/_absorb_log.json",
			`{"x.md":{"at":"2026-12-01T10:00:00Z","sha":"aaa"},"bad.md":"junk-a"}`,
			`{"x.md":{"at":"2026-12-01T10:00:00Z","sha":"bbb"},"bad.md":"junk-b"}`,
		},
		{
			"contextualized log unparseable", "wiki/_contextualized_log.json",
			`{"r.md":"not a time"}`, `{"r.md":"also not"}`,
		},
		{
			"contextualized wiki log tie", "wiki/_contextualized_wiki_log.json",
			`{"w.md":"2026-12-01T10:00:00Z","only-a.md":"2026-11-01T10:00:00Z"}`,
			`{"w.md":"2026-12-01T10:00:00+00:00"}`,
		},
		{
			"sessions log tie and top-level", "wiki/_sessions_log.json",
			`{"last_scan":"2026-12-01T10:00:00Z","owner":"alice","processed":{"s1":{"extracted":"2026-12-01T10:00:00Z","n":1}}}`,
			`{"last_scan":"2026-12-01T10:00:00Z","owner":"bob","processed":{"s1":{"extracted":"2026-12-01T10:00:00Z","n":2}}}`,
		},
		{
			"codex sessions log missing last_scan", "wiki/_codex_sessions_log.json",
			`{"last_scan":"junk","processed":{"s1":"bad"}}`,
			`{"processed":{"s1":"worse"}}`,
		},
		{
			"ledger tie", "scripts/extraction-ledger.json",
			`{"repos":{"r":{"extracted_at":"2026-12-01T10:00:00Z","sha":"aaa"}}}`,
			`{"repos":{"r":{"extracted_at":"2026-12-01T10:00:00Z","sha":"bbb"}}}`,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			merge := mergeFuncFor(c.rel)
			if merge == nil {
				t.Fatalf("%s has no merger", c.rel)
			}
			ab, ba := merge([]byte(c.a), []byte(c.b)), merge([]byte(c.b), []byte(c.a))
			if ab == nil || !bytes.Equal(ab, ba) {
				t.Errorf("order-dependent merge of %s\n--- a,b ---\n%s\n--- b,a ---\n%s", c.rel, ab, ba)
			}
		})
	}
	// Every semantic file in .gitattributes (the driver's reach) is covered.
	covered := map[string]bool{}
	for _, c := range cases {
		covered[c.rel] = true
	}
	for _, line := range gitattributesLines() {
		rel := strings.TrimSuffix(line, " merge=scribe")
		if spec, ok := specialKBFiles[rel]; ok && spec.Class == classSemanticMerge && !covered[rel] {
			t.Errorf("%s reaches the merge driver but has no order-independence case", rel)
		}
	}
}

// TestMergeLedgerContent_RefusesUnparseableSide: treating a garbage side
// as empty would drop every repo it held.
func TestMergeLedgerContent_RefusesUnparseableSide(t *testing.T) {
	valid := []byte(`{"repos":{"r":{"sha":"a","extracted_at":"2026-12-01T10:00:00Z"}}}`)
	if out := mergeLedgerContent(valid, []byte("not json")); out != nil {
		t.Errorf("garbage theirs: %s", out)
	}
	if out := mergeLedgerContent([]byte("not json"), valid); out != nil {
		t.Errorf("garbage ours: %s", out)
	}
	if out := mergeLedgerContent(valid, nil); !bytes.Contains(out, []byte(`"r"`)) {
		t.Errorf("an empty side is still an empty ledger: %s", out)
	}
}
