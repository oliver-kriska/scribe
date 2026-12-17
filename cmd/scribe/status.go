package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// StatusCmd is a single-shot scoreboard for the KB. Shows what's ingested,
// what's pending, where the pipeline is stuck, and which LLM provider the
// user is on. Deliberately read-only — it does NOT run fetchers, the LLM,
// or qmd. A user who's wondering "what's in my KB and what will sync do?"
// should be able to answer that in <1 second.
//
// Also exposed from `scribe doctor` so doctor acts as a superset.
type StatusCmd struct{}

// ReadOnly marks status as never writing KB state — main() skips the
// run-record append so the scoreboard stays a pure read.
func (s *StatusCmd) ReadOnly() bool { return true }

func (s *StatusCmd) Run() error {
	root, err := kbDir()
	if err != nil {
		return err
	}
	return renderStatus(os.Stdout, root)
}

// renderStatus prints the scoreboard. Broken out so `scribe doctor` can
// include it as a section without reinventing the queries. Takes io.Writer
// so tests can capture to a bytes.Buffer.
func renderStatus(w io.Writer, root string) error {
	return renderStatusWith(w, root, func() qmdLookup { return lookupQMDCollection(root) })
}

// renderStatusWith is renderStatus with the qmd lookup supplied, so
// doctor can share one lookup between this block and its freshness
// check instead of running qmd for it twice.
func renderStatusWith(w io.Writer, root string, qmd func() qmdLookup) error {
	cfg := loadConfig(root)

	// The two slow probes start first and run while the rest is
	// gathered: the backlog waits on a git diff per changed project (a
	// large one takes a third of a second) and the qmd lookup starts qmd
	// twice. Run back to back they were most of a doctor run (#178).
	var backlog bytes.Buffer
	var qmdDetail string
	var qmdOK bool
	var slow sync.WaitGroup
	slow.Go(func() { renderBacklog(&backlog, root, cfg) })
	slow.Go(func() { qmdDetail, qmdOK = qmdCollectionDetail(qmd()) })
	defer slow.Wait() // an early return must not leave them running

	fmt.Fprintln(w, "KB status")
	fmt.Fprintln(w, "─────────")
	fmt.Fprintf(w, "  root: %s\n", root)
	fmt.Fprintln(w)

	// --- raw articles by density ---
	rawDir := filepath.Join(root, "raw", "articles")
	counts := map[string]int{}
	total := 0
	noFrontmatter := 0
	entries, _ := os.ReadDir(rawDir)
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		total++
		data, err := os.ReadFile(filepath.Join(rawDir, e.Name()))
		if err != nil {
			continue
		}
		raw, err := parseFrontmatterRaw(data)
		if err != nil {
			noFrontmatter++
			continue
		}
		d, _ := raw["density"].(string)
		if d == "" {
			counts["unknown"]++
		} else {
			counts[d]++
		}
	}
	fmt.Fprintf(w, "  raw/articles:     %d files\n", total)
	if total > 0 {
		fmt.Fprintf(w, "    density: brief=%d standard=%d dense=%d unknown=%d\n",
			counts["brief"], counts["standard"], counts["dense"], counts["unknown"])
		if noFrontmatter > 0 {
			fmt.Fprintf(w, "    %d file(s) without frontmatter\n", noFrontmatter)
		}
	}

	// --- contextualize + absorb progress ---
	cxLog := loadJSONMap(filepath.Join(root, "wiki", "_contextualized_log.json"))
	absorbLog, _ := loadAbsorbLog(filepath.Join(root, "wiki", "_absorb_log.json"))
	unContext := len(unprocessedForContextualize(root))
	unAbsorb, held := absorbBacklog(root)
	fmt.Fprintf(w, "  contextualized:   %d done, %d pending\n", len(cxLog), unContext)
	fmt.Fprintf(w, "  absorbed:         %d done, %d pending\n", len(absorbLog), len(unAbsorb))
	if held > 0 {
		fmt.Fprintf(w, "                    %d held by absorb.strictness=high (opt in with `absorb: true` or a named domain)\n", held)
	}
	fmt.Fprintln(w)

	// --- backlog: projects + sessions ---
	slow.Wait()
	_, _ = w.Write(backlog.Bytes())

	// --- pending approvals (cron-invisible otherwise) ---
	if m, err := loadManifest(root); err == nil {
		if pending := m.pendingProjects(); len(pending) > 0 {
			fmt.Fprintf(w, "  pending approval: %d project(s) — run `scribe projects review`\n", len(pending))
		}
	}

	// --- contextualize provider ---
	cx := cfg.Absorb.Contextualize
	fmt.Fprintf(w, "  contextualize:    provider=%s  model=%s\n", cx.Provider, cx.Model)
	if strings.EqualFold(cx.Provider, "ollama") {
		if err := pingOllamaFast(cx.OllamaURL); err != nil {
			fmt.Fprintf(w, "                    ⚠ ollama unreachable at %s: %v\n", cx.OllamaURL, err)
		} else {
			fmt.Fprintf(w, "                    ✓ ollama up at %s\n", cx.OllamaURL)
		}
	} else {
		fmt.Fprintln(w, "                    tip: set provider=ollama for free local mode")
	}

	// --- proposal files (review queue) ---
	renderProposalQueue(w, root)

	// --- last sync ---
	runsDir := filepath.Join(root, "output", "runs")
	last := lastSyncSummary(runsDir)
	if last != "" {
		fmt.Fprintln(w)
		fmt.Fprintf(w, "  last sync:        %s\n", last)
	}

	// --- KB-first adoption (issue #23) — cached at sync time, read-only here ---
	if snaps, ok := loadLatestAdoptionStats(root); ok {
		fmt.Fprintln(w)
		fmt.Fprintln(w, "  KB-first adoption (queried KB before first edit):")
		for _, s := range snaps {
			fmt.Fprintf(w, "    %2dd: %5.0f%%  (%d/%d decision sessions)\n",
				s.Days, s.Ratio*100, s.Numerator, s.Denominator)
		}
	}

	// --- qmd collection (this KB) ---
	fmt.Fprintln(w)
	if detail, ok := qmdDetail, qmdOK; ok {
		fmt.Fprintf(w, "  qmd collection:   %s\n", detail)
	} else {
		fmt.Fprintln(w, "  qmd collection:   none covers this KB — register one: qmd collection add <kb> --name <name>")
	}

	// --- agent-skill pointer (issue: humans don't know an agent can drive this) ---
	fmt.Fprintln(w)
	fmt.Fprintln(w, "  tip: an agent with the scribe-cli skill can act on this — `scribe skill install`, then ask it in a session")

	return nil
}

// renderProposalQueue prints a one-line-per-file review queue so pending
// LLM proposals don't rot on disk. Pulled directly from the known
// proposal markdown paths — counts `###` section headers as the proxy
// for "items awaiting review".
func renderProposalQueue(w io.Writer, root string) {
	type qitem struct {
		label string
		path  string
	}
	items := []qitem{
		{"contradictions:  ", "wiki/_contradictions.md"},
		{"resolutions:     ", "wiki/_resolution-proposals.md"},
		{"identities:      ", "wiki/_identity-proposals.md"},
		{"unfetched-links: ", "wiki/_unfetched-links.md"},
	}
	printed := false
	for _, it := range items {
		abs := filepath.Join(root, it.path)
		data, err := os.ReadFile(abs)
		if err != nil {
			continue
		}
		n := countProposalItems(string(data), it.path)
		if n == 0 {
			continue
		}
		if !printed {
			fmt.Fprintln(w)
			fmt.Fprintln(w, "  review queue (hand-review, then clear the file):")
			printed = true
		}
		fmt.Fprintf(w, "    %s%3d pending   (%s)\n", it.label, n, it.path)
	}
}

// countProposalItems counts the per-entry blocks in a proposal file. Uses
// `###` as the proxy for resolve/identity files and `- ` bullets for
// contradictions/unfetched-links which are flat list format.
func countProposalItems(body, path string) int {
	if strings.Contains(path, "_contradictions.md") || strings.Contains(path, "_unfetched-links.md") {
		n := 0
		for line := range strings.SplitSeq(body, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "- ") {
				n++
			}
		}
		return n
	}
	n := 0
	for line := range strings.SplitSeq(body, "\n") {
		if strings.HasPrefix(line, "### ") {
			n++
		}
	}
	return n
}

// pingOllamaFast does a 2-second GET /api/tags. Separate from the Generate
// path's ensureReady because we don't want the scoreboard to auto-pull a
// model — it just reports.
func pingOllamaFast(baseURL string) error {
	if baseURL == "" {
		baseURL = defaultOllamaURL
	}
	o := &ollamaProvider{baseURL: baseURL, model: ""}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := o.listedModels(ctx)
	return err
}

// newestSyncRunLine returns the most recent JSONL line in runsDir whose
// command is "sync", or "" if none exists. Extracted from lastSyncSummary
// so status and digest can both read cached sync-time computations (e.g.
// the adoption metric, issue #23 plan D7) without re-querying ccrider.
func newestSyncRunLine(runsDir string) string {
	entries, err := os.ReadDir(runsDir)
	if err != nil {
		return ""
	}
	// Files are YYYY-MM-DD.jsonl — read the newest.
	var newest os.DirEntry
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		if newest == nil || e.Name() > newest.Name() {
			newest = e
		}
	}
	if newest == nil {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(runsDir, newest.Name()))
	if err != nil {
		return ""
	}
	// Walk lines backward to find the most recent sync entry.
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.Contains(lines[i], `"command":"sync"`) {
			return lines[i]
		}
	}
	return ""
}

// lastSyncSummary finds the most recent JSONL entry in output/runs/ whose
// command is "sync" and returns a one-line summary.
func lastSyncSummary(runsDir string) string {
	line := newestSyncRunLine(runsDir)
	if line == "" {
		return ""
	}
	return formatRunLine(line)
}

// adoptionSnapshot is one window's cached KB-first ratio, read back from
// the run record `sync` wrote (issue #23 plan D7 — computed once at sync
// time, never recomputed here).
type adoptionSnapshot struct {
	Days        int
	Ratio       float64
	Numerator   int
	Denominator int
}

// loadLatestAdoptionStats reads the adoption_kb_first_* fields from the
// most recent sync run record. ok=false when no sync has run this
// feature yet (fresh KB, or a KB whose last sync predates this feature
// or had no ccrider DB available) — callers must render nothing in that
// case rather than a misleading zero.
func loadLatestAdoptionStats(root string) ([]adoptionSnapshot, bool) {
	runsDir := filepath.Join(root, "output", "runs")
	line := newestSyncRunLine(runsDir)
	if line == "" {
		return nil, false
	}
	var out []adoptionSnapshot
	for _, days := range []int{7, 30} {
		prefix := fmt.Sprintf("adoption_kb_first_%dd", days)
		den := extractJSONField(line, prefix+"_den")
		if den == "" {
			continue // this window wasn't computed on that run (e.g. old record)
		}
		ratio := extractJSONField(line, prefix+"_ratio")
		num := extractJSONField(line, prefix+"_num")
		snap := adoptionSnapshot{Days: days}
		// Best-effort parse of a value this same code wrote — errors are
		// impossible in practice (extractJSONField already validated the
		// substring shape); a failed parse just leaves the zero value.
		_, _ = fmt.Sscanf(ratio, "%f", &snap.Ratio)
		_, _ = fmt.Sscanf(num, "%d", &snap.Numerator)
		_, _ = fmt.Sscanf(den, "%d", &snap.Denominator)
		out = append(out, snap)
	}
	if len(out) == 0 {
		return nil, false
	}
	return out, true
}

// formatRunLine extracts ts + status + key stats from a JSONL run record.
// We don't pull a full JSON parse because the record has variable shape;
// string scraping a few fields is faster and plenty for the scoreboard.
func formatRunLine(line string) string {
	ts := extractJSONField(line, "timestamp")
	status := extractJSONField(line, "status")
	if status == "skipped" {
		if reason := extractJSONField(line, "skip_reason"); reason != "" {
			status += ": " + reason
		}
	}
	abs := extractJSONField(line, "absorbed")
	ext := extractJSONField(line, "extracted")
	ses := extractJSONField(line, "sessions")
	return fmt.Sprintf("%s [%s] extracted=%s absorbed=%s sessions=%s",
		ts, status, defaultStr(ext, "0"), defaultStr(abs, "0"), defaultStr(ses, "0"))
}

func extractJSONField(line, key string) string {
	needle := fmt.Sprintf("%q:", key)
	_, after, ok := strings.Cut(line, needle)
	if !ok {
		return ""
	}
	rest := after
	// Value starts with " for strings, digit for numbers.
	if strings.HasPrefix(rest, `"`) {
		end := strings.Index(rest[1:], `"`)
		if end < 0 {
			return ""
		}
		return rest[1 : 1+end]
	}
	// Number or bool — read until , or }.
	end := strings.IndexAny(rest, ",}")
	if end < 0 {
		return ""
	}
	return strings.TrimSpace(rest[:end])
}

func defaultStr(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// qmdCollectionDetail renders the qmd collection that indexes THIS KB —
// file count and freshness — or ("", false) when no collection maps to
// this KB (so status prints "not indexed yet"). The old qmdIndexSize
// reported the GLOBAL qmd store size, which on a multi-collection install
// is every KB combined (issue #27 item 5). The collection is found by
// path (lookupQMDCollection), so one registered under another name is
// still this KB's.
func qmdCollectionDetail(l qmdLookup) (string, bool) {
	col, ok := l.Col, l.Found
	if !ok {
		return "", false
	}
	detail := col.Name
	if col.Files != "" {
		detail += " — " + col.Files + " files"
		if col.Updated != "" {
			detail += ", updated " + col.Updated
		}
	}
	return detail, true
}

// qmdField returns the value after the first "<label> ..." line in qmd's
// human-readable output (e.g. label "Path:"). Empty when absent.
func qmdField(out, label string) string {
	for line := range strings.SplitSeq(out, "\n") {
		trimmed := strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(trimmed, label); ok {
			return strings.TrimSpace(rest)
		}
	}
	return ""
}

// qmdCollectionFilesUpdated parses `qmd collection list` for the Files
// and Updated values of the named collection. The block is headed by
// "<name> (qmd://<name>/)" and its fields are indented beneath it until
// the next collection header; scanning stops there so one collection's
// numbers can't bleed into another's.
func qmdCollectionFilesUpdated(list, name string) (files, updated string) {
	header := name + " (qmd://"
	inBlock := false
	for line := range strings.SplitSeq(list, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, header):
			inBlock = true
		case inBlock && strings.Contains(trimmed, "(qmd://"):
			return files, updated // next collection's header — done
		case inBlock && strings.HasPrefix(trimmed, "Files:"):
			files = strings.TrimSpace(strings.TrimPrefix(trimmed, "Files:"))
		case inBlock && strings.HasPrefix(trimmed, "Updated:"):
			updated = strings.TrimSpace(strings.TrimPrefix(trimmed, "Updated:"))
		}
	}
	return files, updated
}

// renderBacklog prints "what's not yet processed" so the user can
// gauge how much work is left to bring the KB to a steady state.
// Three sources of pending work outside raw/articles:
//
//  1. Projects in the manifest whose git SHA has moved since the
//     last extraction (or that have never been extracted). Best-
//     effort — projects with missing directories are silently
//     skipped, matching projectsNeedingExtraction's behavior.
//  2. Sessions in the ccrider DB not yet listed in
//     wiki/_sessions_log.json. Counts only sessions that pass the
//     pre-filter ceiling so mechanical/short sessions don't inflate
//     the backlog.
//  3. Pending drop files staged inside other projects'
//     `.claude/<kb-name>/` directories — these get collected at
//     the start of `scribe sync` but show up here too so the user
//     can spot accumulated drops without running a full sync.
//
// "Pending" means the next sync will actually process it. Work a
// policy gate holds back forever — drop files without an absorb
// opt-in under strictness=high, projects over sync.max_extract_files
// — is reported separately as "held" so the backlog never promises
// work sync won't do. The classification reuses the same rules sync
// itself applies (strictnessHoldsFile, exceedsExtractFileCap), so
// status and the sync-time hold summary can't drift apart.
//
// Each subsection is silenced if the underlying state file is
// missing — a fresh KB shouldn't get a wall of "0 pending" lines.
func renderBacklog(w io.Writer, root string, cfg *ScribeConfig) {
	type backlog struct {
		label    string
		done     int
		todo     int
		held     int
		heldNote string
	}
	var rows []backlog

	// Projects.
	if manifest, err := loadManifest(root); err == nil {
		// Each project costs one or two git subprocesses, so they run a
		// few at a time; one after another they were half a second of
		// every doctor run on a 57-project manifest (#178).
		var (
			total, needing, capped int
			mu                     sync.Mutex
			wg                     sync.WaitGroup
		)
		sem := make(chan struct{}, 8)
		for _, entry := range manifest.Projects {
			if !dirExists(entry.Path) {
				continue
			}
			total++
			wg.Go(func() {
				sem <- struct{}{}
				defer func() { <-sem }()
				var needs bool
				switch {
				case entry.LastSHA == "":
					needs = true
				case hasGit(entry.Path):
					cur := gitSHA(entry.Path)
					needs = cur != "" && cur != entry.LastSHA
				default:
					// Non-git projects: stat-walk fallback, conservative.
					needs = entry.LastExtracted == ""
				}
				if !needs {
					return
				}
				// Same size gate sync applies: a project over
				// sync.max_extract_files is skipped every run until the user
				// runs `scribe deep`, so it's held, not pending.
				held := cfg.Sync.MaxExtractFiles > 0 &&
					exceedsExtractFileCap(cfg, len(gitChangedFiles(entry.Path, entry.LastSHA, extractScanPatterns)))
				mu.Lock()
				defer mu.Unlock()
				if held {
					capped++
				} else {
					needing++
				}
			})
		}
		wg.Wait()
		if total > 0 {
			rows = append(rows, backlog{
				label:    "projects (extract):",
				done:     total - needing - capped,
				todo:     needing,
				held:     capped,
				heldNote: ">max_extract_files — run `scribe deep`",
			})
		}
	}

	// Sessions. Scope to projects THIS KB has actually adopted (approved
	// manifest entries), not the whole global ccrider DB — counting the
	// DB minus this KB's mined log made a fresh KB with zero approved
	// projects report the machine's entire session pile as pending
	// (issue #27 item 4). Mirrors the manifest/approval gate sync's
	// preFilterSessions applies, so the backlog can't promise work sync
	// won't do.
	if cfg.CcriderDB != "" && fileExists(cfg.CcriderDB) {
		processed := loadProcessedSessionIDs(filepath.Join(root, "wiki", "_sessions_log.json"))
		processedSet := make(map[string]struct{}, len(processed))
		for _, id := range processed {
			processedSet[id] = struct{}{}
		}
		if pending, ok := countScopedPendingSessions(root, cfg, processedSet); ok {
			rows = append(rows, backlog{label: "sessions (mine):", done: len(processedSet), todo: pending})
		}
	}

	// Drop files staged in other projects, split by the same strictness
	// gate sync's absorb applies: under strictness=high a drop without
	// an opt-in (`absorb: true` or a named domain) never drains, so
	// it's held, not pending.
	if drops := pendingDropFiles(root); len(drops) > 0 {
		held := 0
		for _, f := range drops {
			if strictnessHoldsFile(cfg.Absorb.Strictness, f) {
				held++
			}
		}
		rows = append(rows, backlog{
			label:    "drop files:",
			todo:     len(drops) - held,
			held:     held,
			heldNote: "strictness=high — need opt-in",
		})
	}

	// Session queue (hook/watch) lane breakdown — undrained peek only,
	// exactly like the --dry-run peek. Mirrors the guard pattern already
	// used for the sessions row above (issue #22).
	hot, normalLane, aged, queueOK := pendingQueueSummary(cfg.PriorityLanes)
	hasQueue := queueOK && hot+normalLane > 0

	if len(rows) == 0 && !hasQueue {
		return
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, "  backlog (run `scribe sync` to process):")
	for _, r := range rows {
		parts := make([]string, 0, 3)
		if r.done > 0 {
			parts = append(parts, fmt.Sprintf("%d done", r.done))
		}
		if r.held > 0 {
			parts = append(parts, fmt.Sprintf("%d held (%s)", r.held, r.heldNote))
		}
		parts = append(parts, fmt.Sprintf("%d pending", r.todo))
		fmt.Fprintf(w, "    %-22s %s\n", r.label, strings.Join(parts, ", "))
	}
	if hasQueue {
		agedNote := ""
		if aged > 0 {
			agedNote = fmt.Sprintf(" (%d aged→hot)", aged)
		}
		fmt.Fprintf(w, "    %-22s %d hot, %d normal%s\n", "session queue (hooked):", hot, normalLane, agedNote)
	}
}

// pendingQueueSummary classifies the current (undrained) hook/watch
// queue into Hot/Normal for `scribe status` visibility (issue #22).
// Peek-only — never consumes the queue. ok=false when the queue file
// doesn't exist (nothing to report, not an error).
func pendingQueueSummary(cfg PriorityLanesConfig) (hot, normal, aged int, ok bool) {
	entries := peekPendingEntries()
	if entries == nil {
		return 0, 0, 0, false
	}
	now := time.Now()
	for _, e := range entries {
		isAged := e.LegacyUnknownAge || (e.HasEnqueuedAt && now.Sub(e.EnqueuedAt) >= time.Duration(cfg.AgeDays)*24*time.Hour)
		if e.Score >= cfg.HotThreshold || isAged {
			hot++
			if isAged && e.Score < cfg.HotThreshold {
				aged++
			}
		} else {
			normal++
		}
	}
	return hot, normal, aged, true
}

// countScopedPendingSessions counts ccrider sessions THIS KB would mine
// but hasn't — scoped to projects with an APPROVED manifest entry, the
// same gate sync's preFilterSessions applies (issue #27 item 4). The old
// whole-DB count made a KB with zero approved projects report the
// machine's entire session pile as pending. processed is the set of
// already-mined session IDs, excluded from the tally. Reads the DB
// read-only; returns (0, false) on any DB/manifest error so the caller
// drops the row rather than printing a wrong number.
//
// The approval check alone is necessary but not sufficient: it answers
// "does this path belong to an approved project", while admission asks
// sessionDropReason — in-a-KB, out-of-scope, pending-approval. A session
// can satisfy the first and fail the second, and then it is counted as
// pending forever while the miner refuses it on every run. That gap is
// what makes the backlog report a floor it can never reach, and a count
// that cannot reach zero is one people learn to ignore.
//
// Both gates are applied, not one: sessionDropReason is deliberately
// permissive about projects it has never seen (knowledge can be captured
// before formal enrollment), so using it alone would re-admit the whole
// machine's session pile on a KB with no approved projects — exactly the
// #27 regression the approval check exists to prevent. Composed, the
// count only ever narrows.
//
// The scan also applies triage's column gate (triageColumnGate), because
// the miner mines only what triage returns. No path mines a session with
// 5 or fewer messages, so without the gate those counted as pending
// forever (#182). Triage's keyword-hit gate is deliberately not applied:
// a session with no hits is still counted, because whether it is pending
// or "nothing to do" is still open (asked in PR #111). Hook-queued sessions
// skip triage's SQL, but the hook filters the same prefix and needs 10+
// messages by default (--min-messages); only a lower flag or a NULL
// summary differs, and ccrider always sets one.
func countScopedPendingSessions(root string, cfg *ScribeConfig, processed map[string]struct{}) (int, bool) {
	db, err := openSQLiteRO(cfg.CcriderDB)
	if err != nil {
		return 0, false
	}
	defer db.Close()

	manifest, err := loadManifest(root)
	if err != nil {
		return 0, false
	}
	//nolint:noctx // status command is short-lived
	rows, err := db.Query("SELECT s.session_id, COALESCE(s.project_path, '') FROM sessions s WHERE " + triageColumnGate)
	if err != nil {
		return 0, false
	}
	defer rows.Close()

	var candidates []string
	for rows.Next() {
		var sid, ppath string
		if err := rows.Scan(&sid, &ppath); err != nil {
			continue
		}
		if ppath == "" {
			continue
		}
		// entryForPath (not a keyed lookup) so a session run inside an
		// approved project's worktree still resolves to that project, and
		// a basename collision can't borrow another project's approval.
		entry := manifest.entryForPath(sessionScopePath(manifest, ppath))
		if entry == nil || !entry.IsApproved() {
			continue
		}
		// ...and the miner's own admission predicate, so "pending" means
		// "will actually be mined" rather than "lives somewhere approved".
		if sessionDropReason(cfg, manifest, root, ppath) != "" {
			continue
		}
		if _, done := processed[sid]; done {
			continue
		}
		candidates = append(candidates, sid)
	}
	if err := rows.Err(); err != nil {
		return 0, false
	}
	_ = rows.Close()

	// ...and the mechanical gate, which lives in preFilterSessions rather
	// than in sessionDropReason. Same query and verdict the miner uses, so
	// the two cannot drift (why #103 extracted the other predicate). A thin
	// session is normally marked processed when the miner meets it, but it
	// is never admitted, so that never fires and it would otherwise count
	// as pending forever. Stats run last, per surviving candidate: summing
	// every message's text over the whole DB took 7s cold on a 1.9 GB
	// ccrider DB, and status also runs at the end of `scribe doctor`.
	pending := 0
	for _, sid := range candidates {
		if querySessionStats(db, sid).filterVerdict() == "" {
			pending++
		}
	}
	return pending, true
}

// pendingDropFiles lists the unprocessed drop files staged inside
// other projects' `.claude/<kb-name>/` directories — the exact set the
// next sync's collect phase would pick up (same enumeration via
// unprocessedDropFiles: approved, source-allowed projects only, main
// checkout plus worktrees, newer than last_drop_processed, bytes not yet
// processed). Returns paths, not a count, so the caller can classify
// each file against the strictness gate.
func pendingDropFiles(root string) []string {
	manifest, err := loadManifest(root)
	if err != nil {
		return nil
	}
	kb := kbName(root)
	cfg := loadConfig(root)
	consumed := loadConsumedDrops(root)
	var files []string
	for _, entry := range manifest.Projects {
		if !entry.IsApproved() || !sourceAllowed(cfg, entry.Path) {
			continue
		}
		files = append(files, unprocessedDropFiles(kb, entry, consumed)...)
	}
	return files
}
