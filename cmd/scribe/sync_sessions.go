// sync_sessions.go — sync Phase 2.5: mine coding-agent sessions from
// ccrider's FTS5 index (triage, pre-filter, batched envelope mining).
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	gosync "sync"
	"sync/atomic"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

var sessionExecutable = os.Executable

// sessionFilterStats captures the per-session numbers the pre-filter looks at.
type sessionFilterStats struct {
	UserMsgs    int
	TotalChars  int
	ProjectPath string
	Found       bool
}

// filterVerdict returns "" (keep) or a reason string (skip).
// Keep in sync with preFilterSessions decision logic — this is the single
// source of truth for the pre-filter rule set.
func (st sessionFilterStats) filterVerdict() string {
	if !st.Found {
		return "" // keep on lookup error
	}
	// Skip truly empty sessions (<500 chars or no user turn at all).
	if st.UserMsgs < 1 || st.TotalChars < 500 {
		return "empty"
	}
	// Drop short back-and-forth with no depth: need at least 3 user
	// messages OR a rich one-shot assistant response (>=2000 chars).
	if st.UserMsgs < 3 && st.TotalChars < 2000 {
		return "thin"
	}
	return ""
}

// querySessionStats hits the ccrider DB for a single session.
func querySessionStats(db *sql.DB, sid string) sessionFilterStats {
	var st sessionFilterStats
	//nolint:noctx // CLI top-level
	err := db.QueryRow(`
		SELECT
			COALESCE(SUM(CASE WHEN type = 'user' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(LENGTH(text_content)), 0),
			COALESCE(MAX(s.project_path), '')
		FROM messages m
		JOIN sessions s ON s.id = m.session_id
		WHERE s.session_id = ?`, sid).Scan(&st.UserMsgs, &st.TotalChars, &st.ProjectPath)
	st.Found = (err == nil)
	return st
}

// projectScopeAllowed reports whether a session whose ccrider project_path
// is projectPath belongs in THIS KB. It enforces the same two gates the
// project-discovery lane already applies — the ignore list and the sources
// filter — so a project the user excluded from `sources` or `scribe
// projects ignore`d can't leak in through the parallel session-mining path.
//
// Deliberately permissive on the unknown cases: an undiscovered-but-allowed
// project passes (knowledge can be captured before formal enrollment — only
// ignored and source-excluded projects are dropped), and an empty
// projectPath (no provenance recorded) passes rather than over-filtering.
// isIgnored also folds in the shallow-path / within-a-KB / TCC guards, which
// is why this is safe to use on the large lane that skips sessionInKB.
func projectScopeAllowed(cfg *ScribeConfig, manifest *Manifest, projectPath string) bool {
	if projectPath == "" {
		return true
	}
	if manifest != nil && manifest.isIgnored(projectPath) {
		return false
	}
	return sourceAllowedBy(cfg, projectPath, sessionRemoteKey)
}

// filterSessionsByScope is the admission gate for the large-session lane:
// everything preFilterSessions drops for scope reasons, minus the
// mechanical/thin gate (a long session is never thin, and the gate's
// side effect of marking IDs processed does not belong here).
//
// It shares sessionDropReason with the other two sites deliberately. It
// used to call projectScopeAllowed alone, which checks ignore + sources
// but NOT manifest approval — so a >300-message session from a project
// still pending `scribe projects approve` was mined, while the same
// project's shorter sessions were correctly refused. Approval is a
// consent gate; the expensive lane was the one bypassing it.
//
// Fails open on DB-open error, matching preFilterSessions.
func filterSessionsByScope(root, dbPath string, sessionIDs []string) []string {
	if len(sessionIDs) == 0 {
		return sessionIDs
	}
	db, err := openSQLiteRO(dbPath)
	if err != nil {
		return sessionIDs
	}
	defer db.Close()

	manifest, _ := loadManifest(root)
	cfg := loadConfig(root)
	kept := sessionIDs[:0]
	kbSkipped, scopeSkipped, pendingSkipped := 0, 0, 0
	for _, sid := range sessionIDs {
		stats := querySessionStats(db, sid)
		if !stats.Found {
			kept = append(kept, sid) // On error, keep the session.
			continue
		}
		switch sessionDropReason(cfg, manifest, root, stats.ProjectPath) {
		case dropReasonKB:
			kbSkipped++
			continue
		case dropReasonScope:
			scopeSkipped++
			continue
		case dropReasonPending:
			pendingSkipped++
			continue
		}
		kept = append(kept, sid)
	}
	if kbSkipped > 0 {
		logMsg("sync", "pre-filter: dropped %d session(s) run inside the KB (never mine the KB into itself)", kbSkipped)
	}
	if scopeSkipped > 0 {
		logMsg("sync", "pre-filter: dropped %d session(s) from out-of-scope projects (ignored or excluded by sources)", scopeSkipped)
	}
	if pendingSkipped > 0 {
		logMsg("sync", "pre-filter: deferred %d session(s) from pending project(s) — approve via `scribe projects review`", pendingSkipped)
	}
	return kept
}

// Drop reasons returned by sessionDropReason. Empty string means the
// session is admissible.
const (
	dropReasonKB      = "kb"      // session was spent inside a scribe KB
	dropReasonScope   = "scope"   // ignored, too shallow, or excluded by sources
	dropReasonPending = "pending" // project exists but is not approved yet
)

// sessionDropReason is the single definition of "the miner cannot process
// a session from this project", covering every drop that leaves the
// session UNMARKED — i.e. still a candidate on the next run. The
// mechanical/thin gate is deliberately not here: those are marked
// processed and leave the pool for good.
//
// Two callers share it, and they must agree or the admission window
// starves. preFilterSessions applies it after triage has already picked
// the top N; `triage --in-scope` applies it while picking, so a session
// this returns non-empty for never consumes one of those N slots. When
// they disagreed, a project deep enough to be approved but shallow enough
// to be ignored (every repo directly under a mount root: /Volumes/X/repo
// is 3 segments, isIgnored wants 4) produced a permanent deadlock —
// status counted the sessions as pending, triage ranked them top, the
// pre-filter dropped them unmarked, and they ranked top again forever
// while admissible sessions never got a slot. See issue #86's sibling.
func sessionDropReason(cfg *ScribeConfig, manifest *Manifest, root, projectPath string) string {
	if sessionInKB(root, projectPath) {
		return dropReasonKB
	}
	// A deleted worktree is judged as its main checkout by every gate
	// below, so it inherits that project's ignore, sources and approval
	// state (#180). An exclude that names the worktree itself still wins.
	scopePath := sessionScopePath(manifest, projectPath)
	if !projectScopeAllowed(cfg, manifest, scopePath) || sourceExcluded(cfg, projectPath) {
		return dropReasonScope
	}
	// The ignore list names a checkout's root, and isIgnored matches it
	// exactly. A session run in a live worktree of an ignored repo, or in
	// one of its subfolders, has another path and used to be mined. And
	// like the exclude above, an ignore that names the removed worktree
	// (or a folder in it) still wins once the session is judged as its
	// main checkout.
	if manifest.explicitlyIgnoredBelow(projectPath, scopePath) || manifest.ignoresCheckoutOf(scopePath) {
		return dropReasonScope
	}
	// entryForPath rather than a keyed lookup: a session run inside a
	// pending project's WORKTREE must inherit the pending status (the
	// worktree's basename is not a manifest key), and a basename
	// collision must not let one project's approval state govern
	// another's sessions.
	if manifest != nil && scopePath != "" {
		if entry := manifest.entryForPath(scopePath); entry != nil && !entry.IsApproved() {
			return dropReasonPending
		}
	}
	return ""
}

// preFilterSessions removes sessions that are too mechanical to be worth
// extracting, and — independently — sessions that were spent inside the KB
// itself (mining those re-emits the wiki's own content). Queries ccrider DB
// directly for message stats + cwd. Returns filtered list + skipped IDs.
//
// The KB drop here is the chokepoint every *normal* session ID flows through
// (both triage picks and hook-queued pending IDs are merged before this
// call), so it also neutralizes any KB sessions queued before the hook-side
// guard shipped. Triage's SQL exclusion covers the large-session path that
// bypasses this filter.
func preFilterSessions(root, dbPath string, sessionIDs []string) (kept, skipped []string) {
	if len(sessionIDs) == 0 {
		return sessionIDs, nil
	}

	db, err := openSQLiteRO(dbPath)
	if err != nil {
		// If we can't open DB, keep all sessions (no filtering).
		return sessionIDs, nil
	}
	defer db.Close()

	// Approval gate: sessions spent in a pending (not yet approved)
	// project are dropped silently — not marked processed — so triage can
	// re-surface them once the user approves the project. Manifest load
	// failure fails open (no approval filtering), matching the DB-open
	// behavior above.
	manifest, _ := loadManifest(root)
	cfg := loadConfig(root)

	kbSkipped := 0
	scopeSkipped := 0
	pendingSkipped := 0
	for _, sid := range sessionIDs {
		stats := querySessionStats(db, sid)
		if !stats.Found {
			kept = append(kept, sid) // On error, keep the session.
			continue
		}
		// Every branch here drops SILENTLY (not into `skipped`): the
		// caller marks skipped IDs as mechanically processed, which
		// would be the wrong reason, and a scope/approval drop must stay
		// re-mineable if the KB's scope later widens. Because they stay
		// unmarked they also keep ranking, which is why `triage
		// --in-scope` applies the same predicate while picking — see
		// sessionDropReason.
		switch sessionDropReason(cfg, manifest, root, stats.ProjectPath) {
		case dropReasonKB:
			kbSkipped++
			continue
		case dropReasonScope:
			scopeSkipped++
			continue
		case dropReasonPending:
			pendingSkipped++
			continue
		}
		if stats.filterVerdict() != "" {
			skipped = append(skipped, sid)
			continue
		}
		kept = append(kept, sid)
	}
	if kbSkipped > 0 {
		logMsg("sync", "pre-filter: dropped %d session(s) run inside the KB (never mine the KB into itself)", kbSkipped)
	}
	if scopeSkipped > 0 {
		logMsg("sync", "pre-filter: dropped %d session(s) from out-of-scope projects (ignored or excluded by sources)", scopeSkipped)
	}
	if pendingSkipped > 0 {
		logMsg("sync", "pre-filter: deferred %d session(s) from pending project(s) — approve via `scribe projects review`", pendingSkipped)
	}
	return kept, skipped
}

// relatedSession is a nearby session surfaced to the extractor so it can
// reference or deduplicate against sibling work from the same project.
type relatedSession struct {
	SessionID string
	Date      string
	Summary   string
}

// queryRelatedSessions returns up to `limit` sessions from the same project
// whose updated_at is within `daysWindow` of the target session. The target
// session itself is excluded. Best effort — returns nil on any DB error.
func queryRelatedSessions(dbPath, sessionID string, daysWindow, limit int) []relatedSession {
	db, err := openSQLiteRO(dbPath)
	if err != nil {
		return nil
	}
	defer db.Close()

	// Fetch the target session's project + updated_at first.
	var projectPath string
	var updatedAt string
	//nolint:noctx // CLI top-level
	err = db.QueryRow(
		`SELECT project_path, updated_at FROM sessions WHERE session_id = ?`,
		sessionID,
	).Scan(&projectPath, &updatedAt)
	if err != nil || projectPath == "" {
		return nil
	}

	//nolint:noctx // CLI top-level; sync orchestrates its own cancellation via errgroup
	rows, err := db.Query(`
		SELECT session_id, date(updated_at),
		       COALESCE(NULLIF(llm_summary, ''), COALESCE(summary, ''))
		FROM sessions
		WHERE project_path = ?
		  AND session_id != ?
		  AND ABS(JULIANDAY(updated_at) - JULIANDAY(?)) < ?
		ORDER BY updated_at DESC
		LIMIT ?`,
		projectPath, sessionID, updatedAt, daysWindow, limit,
	)
	if err != nil {
		return nil
	}
	defer rows.Close()

	var out []relatedSession
	for rows.Next() {
		var rs relatedSession
		if err := rows.Scan(&rs.SessionID, &rs.Date, &rs.Summary); err == nil {
			if len(rs.Summary) > 140 {
				rs.Summary = rs.Summary[:140] + "…"
			}
			out = append(out, rs)
		}
	}
	if rows.Err() != nil {
		// Best-effort contract: a truncated iteration means the related
		// list can't be trusted — drop it rather than hint from partials.
		return nil
	}
	return out
}

// formatRelatedSessions turns a slice of related sessions into the bullet
// list injected into the prompt as the {{RELATED_SESSIONS}} variable.
func formatRelatedSessions(related []relatedSession) string {
	if len(related) == 0 {
		return "(none — this is the first or only recent session for this project)"
	}
	var sb strings.Builder
	for _, r := range related {
		summary := strings.ReplaceAll(r.Summary, "\n", " ")
		if summary == "" {
			summary = "(no summary)"
		}
		fmt.Fprintf(&sb, "- %s (%s): %s\n", r.SessionID, r.Date, summary)
	}
	return strings.TrimRight(sb.String(), "\n")
}

// triageSessionIDs calls scribe triage and returns session IDs.
func (s *SyncCmd) triageSessionIDs(top int, extraArgs ...string) []string {
	scribeExe, _ := os.Executable()
	if scribeExe == "" {
		scribeExe = "scribe"
	}
	args := make([]string, 0, 6+len(extraArgs))
	args = append(args, "triage", "--ids", "--top", strconv.Itoa(top), "--sort", s.SessionSort)
	args = append(args, extraArgs...)
	idsOutput, err := runCmdErr("", scribeExe, args...)
	if err != nil {
		return nil
	}
	var ids []string
	for line := range strings.SplitSeq(idsOutput, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			ids = append(ids, line)
		}
	}
	return ids
}

// triageSessionsScored calls `scribe triage --json` (not --ids) so the
// result carries score + message count, the two signals priority-lane
// classification and size-pool partitioning need. Mirrors
// triageSessionIDs exactly except for the --json flag and the parse.
func (s *SyncCmd) triageSessionsScored(top int, extraArgs ...string) []pendingEntry {
	scribeExe, _ := os.Executable()
	if scribeExe == "" {
		scribeExe = "scribe"
	}
	args := make([]string, 0, 7+len(extraArgs))
	args = append(args, "triage", "--json", "--top", strconv.Itoa(top), "--sort", s.SessionSort)
	args = append(args, extraArgs...)
	out, err := runCmdErr("", scribeExe, args...)
	if err != nil {
		return nil
	}
	var rows []triageResult
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		return nil
	}
	entries := make([]pendingEntry, 0, len(rows))
	for _, r := range rows {
		entries = append(entries, pendingEntry{
			ID: r.SessionID, Score: r.Score, HasScore: true, MsgCount: r.Msgs,
			// No queue history for a fresh triage discovery — sorts as
			// "now" in the intra-lane tiebreak (see sortWithinLane).
		})
	}
	return entries
}

// sessionResult captures the outcome of a single session extraction.
type sessionResult struct {
	sessionID   string
	success     bool
	rateLimited bool
	err         error
}

// recordBatchOutcome appends one entry to wiki/_extraction_outcomes.json
// summarizing what the last checkpoint commit contained. This is approximate
// (all sessions in a parallel checkpoint share credit) but gives Phase 4
// threshold-tuning a data feed without racing on per-goroutine writes.
// Called AFTER a successful commitAndPush — reads HEAD~1..HEAD shortstat.
func recordBatchOutcome(root, label string, sessionIDs []string) {
	if len(sessionIDs) == 0 {
		return
	}
	files, added, deleted := gitDiffShortstat(root, "HEAD~1", "HEAD")
	sha := gitSHA(root)
	outcomesPath := filepath.Join(root, "wiki", "_extraction_outcomes.json")
	if !fileExists(outcomesPath) {
		if err := os.WriteFile(outcomesPath, []byte(`{"entries": []}`+"\n"), 0o644); err != nil {
			logMsg("sync", "init %s: %v", outcomesPath, err)
			return
		}
	}
	if err := updateJSONFile(outcomesPath, func(data map[string]any) {
		entries, _ := data["entries"].([]any)
		entry := map[string]any{
			"timestamp":     time.Now().UTC().Format(time.RFC3339),
			"label":         label,
			"commit_sha":    sha,
			"session_ids":   sessionIDs,
			"files_changed": files,
			"lines_added":   added,
			"lines_deleted": deleted,
		}
		data["entries"] = append(entries, entry)
	}); err != nil {
		logPhaseDegraded("sync", "outcomes ledger", "could not update _extraction_outcomes.json: %v", err)
	}
}

// mineSessionBatches processes session IDs with bounded parallelism.
// Returns total mined and whether a rate limit was hit.
//
// Phase 4C: when cfg.SessionMine.Mode == "envelope" (auto-flipped for
// non-anthropic providers), each session goes through the Go
// orchestrator path: Go fetches the transcript, the LLM emits one
// EnvelopeV2, scribe applies it. Otherwise the legacy tools path runs
// (claude -p with ccrider MCP).
func (s *SyncCmd) mineSessionBatches(root string, sessionIDs []string, parallel int, timeout time.Duration, promptName string, label string) (int, bool) {
	tools := []string{
		"Read", "Write", "Edit", "Glob", "Grep",
		"mcp__ccrider__get_session_messages", "mcp__ccrider__generate_session_anchor",
	}

	cfg := loadConfig(root)
	checkpointInterval := cfg.Sync.CheckpointInterval
	if checkpointInterval <= 0 {
		checkpointInterval = 5
	}

	dbPath := cfg.CcriderDB

	// Phase 4C envelope dispatch: when configured for envelope mode,
	// route the whole batch through the Go orchestrator. The legacy
	// tools path stays in place so users can A/B with a config flip
	// rather than a deploy.
	if strings.EqualFold(cfg.SessionMine.Mode, "envelope") {
		return s.mineSessionBatchesEnvelope(root, sessionIDs, parallel, label, cfg)
	}

	if parallel <= 1 {
		// Serial mode for large sessions (avoids concurrent wiki writes).
		return s.mineSessionsSerial(root, sessionIDs, timeout, promptName, label, tools, checkpointInterval)
	}

	// Parallel mode: bounded concurrency via semaphore channel.
	sem := make(chan struct{}, parallel)
	results := make(chan sessionResult, len(sessionIDs))
	var wg gosync.WaitGroup
	// Set by the first goroutine that hits a rate limit; every goroutine
	// still waiting on the semaphore then returns without calling the
	// model, instead of queueing N more calls that fail the same way.
	var stop atomic.Bool

	logMsg("sync", "%s: processing %d sessions (parallel=%d)", label, len(sessionIDs), parallel)
	// Snapshot before any model call: messages added while the model runs
	// were not shown to it and must stay past the watermark.
	watermarks := toolsModeWatermarks(dbPath, sessionIDs, promptName)

	for i, sid := range sessionIDs {
		wg.Add(1)
		go func(idx int, sessionID string) {
			defer wg.Done()
			sem <- struct{}{}        // acquire
			defer func() { <-sem }() // release
			if stop.Load() {
				results <- sessionResult{sessionID, false, true, nil}
				return
			}

			logMsg("sync", "%s [%d/%d] extracting %s", label, idx+1, len(sessionIDs), sessionID)

			related := queryRelatedSessions(dbPath, sessionID, 7, 10)
			vars := map[string]string{
				"KB_DIR":           root,
				"SESSION_ID_LIST":  sessionID,
				"RELATED_SESSIONS": formatRelatedSessions(related),
			}
			prompt, err := loadPrompt(promptName, vars)
			if err != nil {
				results <- sessionResult{sessionID, false, false, err}
				return
			}

			ctx := context.Background()
			_, err = runClaude(withOpLabel(ctx, "session-mine"), root, prompt, s.Model, tools, timeout)
			if err != nil {
				// Treat the daily-budget ceiling like a rate-limit so
				// the session-mine batch stops gracefully and the next
				// day's cron picks up where this run left off.
				rl := errors.Is(err, ErrRateLimit) || errors.Is(err, ErrDailyBudgetExhausted)
				if rl {
					stop.Store(true)
				}
				results <- sessionResult{sessionID, false, rl, err}
				return
			}
			results <- sessionResult{sessionID, true, false, nil}
		}(i, sid)
	}

	// Close results channel when all goroutines complete.
	go func() {
		wg.Wait()
		close(results)
	}()

	// Collect results and checkpoint periodically.
	totalMined := 0
	rateLimited := false
	sinceCheckpoint := 0
	var batchIDs []string // session IDs rolled into the next checkpoint commit

	for r := range results {
		if r.rateLimited {
			if r.err == nil {
				logMsg("sync", "%s: %s not started (rate limit hit by a sibling) — will resume next run", label, r.sessionID)
			} else {
				logMsg("sync", "%s: rate limited on %s — will resume next run", label, r.sessionID)
			}
			rateLimited = true
			// Don't break — let in-flight goroutines finish, just stop launching new ones would be ideal
			// but with the channel approach, already-launched goroutines will complete.
			continue
		}
		if r.err != nil {
			logPhaseDegraded("sync", "session mining", "%s: %s failed: %v", label, r.sessionID, r.err)
			continue
		}

		totalMined++
		sinceCheckpoint++
		batchIDs = append(batchIDs, r.sessionID)
		recordSessionProcessed(root, r.sessionID, watermarks[r.sessionID]) // Go owns the _sessions_log write, not the model
		logMsg("sync", "%s: %s complete (%d/%d mined)", label, r.sessionID, totalMined, len(sessionIDs))

		// Checkpoint after every N successful extractions.
		if sinceCheckpoint >= checkpointInterval && totalMined < len(sessionIDs) {
			sinceCheckpoint = 0
			if err := s.rebuildAndReindex(root); err != nil {
				logPhaseFailure("sync", "checkpoint reindex", err)
			}
			committed, err := s.commitAndPush(root, fmt.Sprintf("sync: %s checkpoint (%d sessions)", label, totalMined))
			if err != nil {
				logPhaseFailure("sync", "checkpoint commit", err)
			} else if committed {
				// Only attribute the batch when a commit actually
				// happened — on the debounce/nothing-staged paths the
				// shortstat would describe the PREVIOUS commit. Unrecorded
				// IDs stay in batchIDs and ride into the next checkpoint.
				recordBatchOutcome(root, label, batchIDs)
				batchIDs = nil
			}
		}
	}

	return totalMined, rateLimited
}

// mineSessionsSerial processes sessions one at a time (for large sessions).
func (s *SyncCmd) mineSessionsSerial(root string, sessionIDs []string, timeout time.Duration, promptName string, label string, tools []string, checkpointInterval int) (int, bool) {
	totalMined := 0
	cfg := loadConfig(root)
	var batchIDs []string
	watermarks := toolsModeWatermarks(cfg.CcriderDB, sessionIDs, promptName)

	for i, sid := range sessionIDs {
		logMsg("sync", "%s [%d/%d] extracting %s", label, i+1, len(sessionIDs), sid)

		related := queryRelatedSessions(cfg.CcriderDB, sid, 7, 10)
		vars := map[string]string{
			"KB_DIR":           root,
			"SESSION_ID":       sid,
			"SESSION_ID_LIST":  sid,
			"MESSAGE_COUNT":    "large",
			"RELATED_SESSIONS": formatRelatedSessions(related),
		}
		prompt, err := loadPrompt(promptName, vars)
		if err != nil {
			logPhaseFailure("sync", "session mining", err)
			continue
		}

		ctx := context.Background()
		_, err = runClaude(withOpLabel(ctx, "session-mine-batch"), root, prompt, s.Model, tools, timeout)
		if err != nil {
			if errors.Is(err, ErrRateLimit) {
				logMsg("sync", "%s: rate limited — will resume next run (%d mined)", label, totalMined)
				return totalMined, true
			}
			logPhaseDegraded("sync", "session mining", "%s: %s failed: %v", label, sid, err)
			continue
		}

		totalMined++
		batchIDs = append(batchIDs, sid)
		recordSessionProcessed(root, sid, watermarks[sid]) // Go owns the _sessions_log write, not the model
		logMsg("sync", "%s [%d/%d] complete (%d mined)", label, i+1, len(sessionIDs), totalMined)

		// Checkpoint.
		if totalMined%checkpointInterval == 0 && i < len(sessionIDs)-1 {
			if err := s.rebuildAndReindex(root); err != nil {
				logPhaseFailure("sync", "checkpoint reindex", err)
			}
			committed, err := s.commitAndPush(root, fmt.Sprintf("sync: %s checkpoint (%d sessions)", label, totalMined))
			if err != nil {
				logPhaseFailure("sync", "checkpoint commit", err)
			} else if committed {
				recordBatchOutcome(root, label, batchIDs)
				batchIDs = nil
			}
		}
	}
	return totalMined, false
}

// recordSessionProcessed marks a session as processed in
// wiki/_sessions_log.json, via Go, under sessionsLogMu (through
// appendSessionsLogEntry). The legacy tools prompt used to delegate
// this to the model's own Write/Edit tool call — but with parallel=N that
// meant N uncoordinated `claude -p` subprocesses read-modify-writing one
// JSON file, a cross-process lost-update race that left sessions
// permanently unrecorded and re-mined every run. Go owns the write now
// (idempotent, keyed on session_id); the prompt no longer touches the file.
//
// A failed mark is degraded, not a warning: the session stays in the
// candidate pool and is re-mined next run, so a unit of work is repeated
// at full LLM cost. Phase name matches the pre-filter skip-marker write
// so `scribe doctor` groups both writes to this file under one phase.
//
// mark is the sequence of the last message the model was shown, and
// whether older content lies past it (session_watermark.go); zero when
// unknown.
func recordSessionProcessed(root, sessionID string, mark mineMark) {
	// Direct call, not applyMetaAction: the meta op is a no-op for model
	// output on purpose (Go is the only writer of the sessions log).
	if err := appendSessionsLogEntry(root, MetaAction{Op: "sessions_log_append", SessionID: sessionID}, mark, ApplyOptions{}); err != nil {
		logPhaseDegraded("sync", "session log update",
			"could not record session %s as processed (it will be re-mined): %v", sessionID, err)
	}
}

// updateSessionsLog serializes a Go write to wiki/_sessions_log.json through
// sessionsLogMu — the same mutex appendSessionsLogEntry holds — so the
// several in-process writers (per-session record, mechanical skip-mark,
// last_scan bump) can't interleave their read-modify-writes and drop each
// other's updates. Do NOT call this from a path that already holds
// sessionsLogMu (e.g. inside appendSessionsLogEntry); the mutex is not
// reentrant.
func updateSessionsLog(sessionsLog string, fn func(data map[string]any)) error {
	sessionsLogMu.Lock()
	defer sessionsLogMu.Unlock()
	return updateJSONFile(sessionsLog, fn)
}

// largeSessionBudget is the separate large-session (>300 msgs) lane cap.
// It rides ON TOP of SessionsMax rather than inside it: the floor of 1
// keeps deep sessions from starving behind a busy normal queue, at the
// cost of `--sessions-max N` admitting up to N+max(1,N/3) total.
func (s *SyncCmd) largeSessionBudget() int {
	if s.SkipLarge {
		return 0
	}
	return max(1, s.SessionsMax/3)
}

func dryRunTriageArgs(top int, sortBy string, large bool) []string {
	// --in-scope matches the real run (mineSessions passes it too). The
	// preview exists to show what sync *would* mine, so it must not list
	// candidates the admission path now drops. Plain `scribe triage`
	// still shows everything — seeing the blockers ranked first is how a
	// stalled queue gets diagnosed in the first place (#102).
	args := []string{"triage", "--top", strconv.Itoa(top), "--sort", sortBy, "--in-scope"}
	if large {
		return append(args, "--min-messages", "301")
	}
	return append(args, "--message-limit", "300")
}

// backfillMsgCounts fills MsgCount for entries whose queue line didn't
// carry one (the 3-column legacy timestamp shape, or bare-ID lines) via
// one ccrider lookup per unknown entry — cheap and rare (only exists
// for leftovers queued before this upgrade shipped; see
// docs/issue-22-priority-lanes-plan.md §2.2). On DB-open or per-row
// lookup failure, MsgCount stays -1, which partitionBySize treats as
// "normal" — fail open toward the cheaper, more-parallel pool rather
// than the expensive serial one.
func backfillMsgCounts(dbPath string, entries []pendingEntry) []pendingEntry {
	needsLookup := false
	for _, e := range entries {
		if e.MsgCount == -1 {
			needsLookup = true
			break
		}
	}
	if !needsLookup {
		return entries
	}
	db, err := openSQLiteRO(dbPath)
	if err != nil {
		return entries
	}
	defer db.Close()
	for i := range entries {
		if entries[i].MsgCount != -1 {
			continue
		}
		if n, ok := queryMessageCount(db, entries[i].ID); ok {
			entries[i].MsgCount = n
		}
	}
	return entries
}

// largeSessionMinMessages is where the large-session lane (and its
// first-50/last-50 tools prompt) starts.
const largeSessionMinMessages = 301

// partitionBySize splits entries into the normal (<=300 msgs, or
// unknown — fail open) and large (>300 msgs) size pools that carry
// largeSessionBudget's wall-clock safety cap forward (see
// docs/issue-22-priority-lanes-plan.md §2.3).
func partitionBySize(entries []pendingEntry) (normal, large []pendingEntry) {
	for _, e := range entries {
		if e.MsgCount >= largeSessionMinMessages {
			large = append(large, e)
		} else {
			normal = append(normal, e)
		}
	}
	return normal, large
}

// splitBudgetByLane reserves floor(budget * normalRatio), rounded to the
// nearest integer, for the Normal lane, so Normal always gets *some* slots
// on a run whose budget is nonzero — never zero slots just because Hot had
// enough candidates to fill the whole run. Ties round up (0.5 -> 1) so a
// budget of 1 or 2 with a nonzero ratio still occasionally favors Normal
// rather than deterministically starving it every single run.
func splitBudgetByLane(budget int, normalRatio float64) (hotSlots, normalSlots int) {
	normalSlots = int(math.Round(float64(budget) * normalRatio))
	if normalSlots > budget {
		normalSlots = budget
	}
	return budget - normalSlots, normalSlots
}

// admitByLaneFloor returns up to `budget` entries, reserving normalSlots
// for the Normal lane per splitBudgetByLane, backfilling any shortfall
// from whichever lane still has spare candidates. Input slices must
// already be sorted highest-priority-first (see sortWithinLane).
func admitByLaneFloor(hot, normal []pendingEntry, budget int, normalRatio float64) []pendingEntry {
	hotSlots, normalSlots := splitBudgetByLane(budget, normalRatio)
	admitted := make([]pendingEntry, 0, budget)
	hi, ni := 0, 0
	for hi < len(hot) && hi < hotSlots {
		admitted = append(admitted, hot[hi])
		hi++
	}
	for ni < len(normal) && ni < normalSlots {
		admitted = append(admitted, normal[ni])
		ni++
	}
	// Backfill leftover budget: Hot's unused overflow first, then Normal's.
	for len(admitted) < budget && hi < len(hot) {
		admitted = append(admitted, hot[hi])
		hi++
	}
	for len(admitted) < budget && ni < len(normal) {
		admitted = append(admitted, normal[ni])
		ni++
	}
	return admitted
}

// classifyLanes buckets candidates into Hot/Normal. An entry is forced
// into Hot if its own score clears the bar OR it has been waiting long
// enough that it should stop waiting on score alone (age promotion) OR
// its age is entirely unknown (the single-column legacy queue format —
// treated as maximally old so any leftover from before this upgrade
// clears on the very next drain instead of silently rotting forever).
func classifyLanes(entries []pendingEntry, cfg PriorityLanesConfig, now time.Time) (hot, normal []pendingEntry) {
	for _, e := range entries {
		forceHot := e.Score >= cfg.HotThreshold || e.LegacyUnknownAge ||
			(e.HasEnqueuedAt && now.Sub(e.EnqueuedAt) >= time.Duration(cfg.AgeDays)*24*time.Hour)
		if forceHot {
			hot = append(hot, e)
		} else {
			normal = append(normal, e)
		}
	}
	sortWithinLane(hot)
	sortWithinLane(normal)
	return hot, normal
}

// mergeCandidates unions pending-queue and live-triage candidates for
// one size pool, deduped by ID. The pending-queue entry wins a
// collision: it carries real EnqueuedAt/Score history the triage
// rediscovery of the same ID doesn't have (see
// docs/issue-22-priority-lanes-plan.md §2.5).
func mergeCandidates(pending, triaged []pendingEntry) []pendingEntry {
	seen := make(map[string]bool, len(pending)+len(triaged))
	out := make([]pendingEntry, 0, len(pending)+len(triaged))
	for _, e := range pending {
		if !seen[e.ID] {
			seen[e.ID] = true
			out = append(out, e)
		}
	}
	for _, e := range triaged {
		if !seen[e.ID] {
			seen[e.ID] = true
			out = append(out, e)
		}
	}
	return out
}

// sortWithinLane orders a classified lane for processing: score desc,
// then EnqueuedAt asc (oldest first) as the tiebreak. LegacyUnknownAge
// sorts as oldest (epoch); an entry with no queue history at all
// (fresh triage discovery) sorts as newest. See
// docs/issue-22-priority-lanes-plan.md §2.4.
func sortWithinLane(entries []pendingEntry) {
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].Score != entries[j].Score {
			return entries[i].Score > entries[j].Score
		}
		return entryAge(entries[i]).Before(entryAge(entries[j]))
	})
}

// entryAge returns a sortable proxy for "how long has this been
// waiting": the real timestamp when known, epoch (oldest) for the
// legacy bare-ID shape, or "now" (newest) when there's no queue
// history to speak of.
func entryAge(e pendingEntry) time.Time {
	switch {
	case e.LegacyUnknownAge:
		return time.Time{}
	case e.HasEnqueuedAt:
		return e.EnqueuedAt
	default:
		return time.Now()
	}
}

// admitForPool runs one size pool's full pipeline: merge pending +
// live-triage candidates, classify into Hot/Normal, admit up to
// budget by floor-reservation, and return the final processing-order
// ID list. scopeFilter is preFilterSessions for the normal pool or
// filterSessionsByScope for the large pool — kept as a parameter so
// each pool's existing scope-gate call (with its existing side
// effects, e.g. preFilterSessions marking skipped IDs processed) is
// untouched; only the ORDERING feeding into it changes.
func admitForPool(pending, triaged []pendingEntry, budget int, cfg PriorityLanesConfig, scopeFilterIDs func([]string) []string) []string {
	merged := mergeCandidates(pending, triaged)
	ids := make([]string, len(merged))
	byID := make(map[string]pendingEntry, len(merged))
	for i, e := range merged {
		ids[i] = e.ID
		byID[e.ID] = e
	}
	kept := scopeFilterIDs(ids)
	filtered := make([]pendingEntry, 0, len(kept))
	for _, id := range kept {
		filtered = append(filtered, byID[id])
	}
	hot, normal := classifyLanes(filtered, cfg, time.Now())
	admitted := admitByLaneFloor(hot, normal, budget, 0.3)
	sortWithinLane(admitted)
	out := make([]string, len(admitted))
	for i, e := range admitted {
		out[i] = e.ID
	}
	return out
}

// mineSessions runs session mining: triage via FTS5 then extract via LLM.
// Two passes: normal sessions (<=300 msgs, batches of 3) then large sessions (>300 msgs, one at a time).
func (s *SyncCmd) mineSessions(root string) (int, error) {
	logMsg("sync", "session mining (triage + extract, %d normal + %d large)...", s.SessionsMax, s.largeSessionBudget())

	// Loaded early: the dry-run peek below needs cfg.PriorityLanes for the
	// hot/normal classification preview, same as the main path needs it
	// before size partitioning.
	cfg := loadConfig(root)

	if s.DryRun {
		// Peek at the hook queue without clearing it. Lets `sync --dry-run`
		// show the near-real-time capture pipeline is working without
		// actually consuming the queue (that belongs to the real sync run).
		if peeked := peekPendingEntries(); len(peeked) > 0 {
			hot, normal := classifyLanes(peeked, cfg.PriorityLanes, time.Now())
			logMsg("sync", "DRY RUN -- hook queue: %d pending session(s), %d hot / %d normal",
				len(peeked), len(hot), len(normal))
		}
		scribeExe, _ := sessionExecutable()
		if scribeExe == "" {
			scribeExe = "scribe"
		}
		logMsg("sync", "DRY RUN -- normal triage results (<=300 msgs):")
		out, _ := runCmdErr("", scribeExe, dryRunTriageArgs(s.SessionsMax, s.SessionSort, false)...)
		if out != "" {
			fmt.Println(out)
		}
		if largeMax := s.largeSessionBudget(); largeMax > 0 {
			logMsg("sync", "DRY RUN -- large triage results (>300 msgs):")
			out, _ = runCmdErr("", scribeExe, dryRunTriageArgs(largeMax, s.SessionSort, true)...)
			if out != "" {
				fmt.Println(out)
			}
		}
		return 0, nil
	}

	// Ensure ccrider DB is fresh before a real triage. Dry-run deliberately
	// previews the existing index so it does not mutate external state.
	if out := runCmd("", "ccrider", "sync"); out != "" {
		logMsg("sync", "ccrider sync: %s", lastLine(out))
	}

	// Ensure _sessions_log.json exists.
	sessionsLog := filepath.Join(root, "wiki", "_sessions_log.json")
	if !fileExists(sessionsLog) {
		if err := os.WriteFile(sessionsLog, []byte(`{"processed": {}, "last_scan": null}`+"\n"), 0o644); err != nil {
			return 0, fmt.Errorf("init sessions log: %w", err)
		}
	}

	totalMined := 0

	// Drain the hook queue first. The SessionEnd hook (see hook.go) and the
	// watch daemon (watch.go) drop high-value session IDs here as they
	// happen; draining before triage lets those entries compete for
	// priority-lane admission alongside fresh triage picks (issue #22) —
	// arrival order alone no longer decides what mines first. Already-
	// processed pending entries are filtered out below; the file itself is
	// cleared on read so entries are not reused.
	pendingEntries, err := readAndClearPendingEntries()
	if err != nil {
		logPhaseFailure("sync", "pending queue read", err)
	}
	// Whatever this run does not mine goes back into the queue with its
	// original enqueue time (see requeueUnprocessedPending). Deferred so
	// every exit — rate limit, error, normal completion — re-queues; the
	// closure reads pendingEntries after the filtering below.
	defer func() {
		if len(pendingEntries) == 0 {
			return
		}
		processed := map[string]bool{}
		for _, id := range loadProcessedSessionIDs(sessionsLog) {
			processed[id] = true
		}
		maxAge := time.Duration(cfg.PriorityLanes.AgeDays) * 24 * time.Hour * 4
		requeueUnprocessedPending(pendingSessionsFile(), pendingEntries, processed, maxAge, time.Now())
	}()
	if len(pendingEntries) > 0 {
		// Drop anything already extracted before. A hook might enqueue a
		// session that a previous sync already absorbed — don't waste a
		// slot on it.
		processedSet := make(map[string]bool)
		for _, id := range loadProcessedSessionIDs(filepath.Join(root, "wiki", "_sessions_log.json")) {
			processedSet[id] = true
		}
		filtered := pendingEntries[:0]
		for _, e := range pendingEntries {
			if !processedSet[e.ID] {
				filtered = append(filtered, e)
			}
		}
		pendingEntries = filtered
		if len(pendingEntries) > 0 {
			logMsg("sync", "hook queue: %d pending session(s) to prioritize", len(pendingEntries))
		}
	}

	pendingEntries = backfillMsgCounts(cfg.CcriderDB, pendingEntries)
	pendingNormal, pendingLarge := partitionBySize(pendingEntries)

	// Pass 1: Normal sessions (<=300 messages) — batches of 3, 10min timeout.
	// Over-fetch 3x the budget: the pre-filter below drops KB, pending-
	// project, and mechanical sessions AFTER triage, so trimming to the
	// budget first would let a noisy unapproved project's sessions occupy
	// every slot and starve approved projects indefinitely (they rank
	// N+1 forever). Priority-lane admission (admitForPool) handles the
	// trim to SessionsMax internally, after the filter below runs.
	triagedNormal := s.triageSessionsScored(s.SessionsMax*3, "--in-scope", "--message-limit", "300")
	normalIDs := admitForPool(pendingNormal, triagedNormal, s.SessionsMax, cfg.PriorityLanes,
		func(ids []string) []string {
			kept, skipped := preFilterSessions(root, cfg.CcriderDB, ids)
			if len(skipped) > 0 {
				logMsg("sync", "pre-filter: skipped %d mechanical sessions (<%d user msgs or <500 chars)", len(skipped), 3)
				// Mark skipped sessions so they're not re-triaged.
				if err := updateSessionsLog(sessionsLog, func(data map[string]any) {
					processed, _ := data["processed"].(map[string]any)
					if processed == nil {
						processed = make(map[string]any)
						data["processed"] = processed
					}
					for _, sid := range skipped {
						processed[sid] = map[string]any{
							"extracted": time.Now().UTC().Format(time.RFC3339),
							"skipped":   true,
							"reason":    "mechanical (low user messages or content)",
						}
					}
				}); err != nil {
					logPhaseDegraded("sync", "session log update", "could not update _sessions_log.json: %v", err)
				}
			}
			return kept
		})

	if len(normalIDs) > 0 {
		logMsg("sync", "priority lanes found %d normal sessions (<=300 msgs)", len(normalIDs))
		mined, rateLimited := s.mineSessionBatches(root, normalIDs, cfg.Sync.ParallelExtractions, 10*time.Minute, "session-extract.md", "session")
		totalMined += mined
		if rateLimited {
			logMsg("sync", "rate limited during normal session mining — skipping large sessions")
			s.updateScanTimestamp(sessionsLog)
			logMsg("sync", "session mining complete (%d sessions mined)", totalMined)
			return miningOutcome(totalMined, true, sessionStopReason(root, cfg.Sync))
		}
	} else {
		logMsg("sync", "no normal sessions to mine")
	}

	// Pass 2: Large sessions (>300 messages) — one at a time, 20min timeout.
	largeRateLimited := false
	if largeMax := s.largeSessionBudget(); largeMax > 0 {
		// Over-fetch 3x like the normal pool, matching sync_sessions.go's
		// normal-pool over-fetch rationale — otherwise the 70/30 split
		// silently collapses to 100% Normal whenever Hot's candidate pool
		// is thin (see docs/issue-22-priority-lanes-plan.md §3.5).
		triagedLarge := s.triageSessionsScored(largeMax*3, "--in-scope", "--min-messages", "301")
		largeIDs := admitForPool(pendingLarge, triagedLarge, largeMax, cfg.PriorityLanes,
			func(ids []string) []string { return filterSessionsByScope(root, cfg.CcriderDB, ids) })
		if len(largeIDs) > 0 {
			logMsg("sync", "priority lanes found %d large sessions (>300 msgs)", len(largeIDs))
			mined, rateLimited := s.mineSessionBatches(root, largeIDs, 1, 20*time.Minute, largeSessionPrompt, "large-session")
			totalMined += mined
			largeRateLimited = rateLimited
		}
	}

	// Pass 3: sessions that grew past their watermark since they were
	// mined (issue #146). After the first-mine passes so new sessions
	// keep priority; skipped when a pass already hit a rate limit.
	if !largeRateLimited {
		mined, rateLimited := s.mineGrownSessions(root, cfg)
		totalMined += mined
		largeRateLimited = rateLimited
	}

	s.updateScanTimestamp(sessionsLog)
	logMsg("sync", "session mining complete (%d sessions mined)", totalMined)
	return miningOutcome(totalMined, largeRateLimited, sessionStopReason(root, cfg.Sync))
}

// miningOutcome turns a mining pass's tally into its return value. A
// rate limit is recorded as a run stat either way; hitting it before a
// single session was mined means the queue is untouched — a stall, not
// a completed pass — so the phase reports itself as skipped and doctor
// can tell it from a quiet day.
func miningOutcome(totalMined int, rateLimited bool, reason func() string) (int, error) {
	if !rateLimited {
		return totalMined, nil
	}
	setRunStat("sessions_rate_limited", true)
	if totalMined == 0 {
		return 0, skipRun(reason() + " before any session was mined")
	}
	return totalMined, nil
}

// sessionStopReason names what stopped a mining pass. The miners fold a
// provider rate limit and the daily budget into one "stop" flag; the
// budget is still exhausted afterwards, so asking it again tells them
// apart, and doctor can call a budget stop a cap rather than a failure.
// Lazy, so a pass that was not stopped never reads the ledger. It is a
// guess after the fact: spend that crosses the ceiling between a rate
// limit and this check labels the rate limit a budget stop. That is
// harmless, since every later run that day really is a budget stop.
func sessionStopReason(root string, sc SyncConfig) func() string {
	return func() string {
		if errors.Is(checkBudgets(root, sc), ErrDailyBudgetExhausted) {
			return budgetStopReason
		}
		return "rate limited"
	}
}

// budgetStopReason is the skip text for a run the daily budget ceiling
// stopped, and the start of ErrDailyBudgetExhausted's own text, so a phase
// that logs the raw error matches too. doctor matches on it
// (loadRunErrors).
const budgetStopReason = "daily budget ceiling reached"

// updateScanTimestamp updates the last_scan field in _sessions_log.json.
func (s *SyncCmd) updateScanTimestamp(sessionsLog string) {
	if err := updateSessionsLog(sessionsLog, func(data map[string]any) {
		data["last_scan"] = time.Now().UTC().Format(time.RFC3339)
	}); err != nil {
		logPhaseDegraded("sync", "session log update", "could not update last_scan in _sessions_log.json: %v", err)
	}
}
