package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// gitmerge.go — semantic conflict resolution for the committed team
// coordination files.
//
// derivedRegenerable files (index, backlinks, digest) can take either
// side of a conflict because the content regenerates after the pull.
// The files here CANNOT: they accumulate state from every machine, so
// picking a side throws away a teammate's writes — and on a team KB
// where every member's cron fires at the same wall-clock slots,
// concurrent commits to these files are the normal case, not the edge.
// Without a semantic merge the first concurrent push leaves every
// other clone permanently failing its pulls (rebase aborts on the
// same conflict forever while local commits pile up).

// mergeFuncFor (special_files.go) maps repo-relative paths to
// functions that produce merged content from a conflict's two sides.
// `ours` is the upstream (remote) side during a rebase, `theirs` the
// local commit being replayed; either may be nil on a delete/modify
// conflict.

// semanticResolve merges one conflicted path during a rebase and stages
// the result. It fails, saying why, when the blobs can't be read or
// written, when the merger refuses (a nil result for non-empty sides: one
// side would not parse, and writing the other alone would drop its
// entries), or when the path is not a regular file inside the repo — the
// caller aborts the rebase so a human merges it, and the abort message
// carries the reason.
func semanticResolve(repoPath, rel string) error {
	merge := mergeFuncFor(rel)
	if merge == nil {
		return errors.New("no semantic merger for this path")
	}
	ours, oursErr := gitShowBytes(repoPath, ":2:"+rel)
	theirs, theirsErr := gitShowBytes(repoPath, ":3:"+rel)
	if oursErr != nil && theirsErr != nil {
		return errors.New("neither side of the conflict could be read from the index")
	}
	if oursErr != nil {
		ours = nil
	}
	if theirsErr != nil {
		theirs = nil
	}
	var merged []byte
	if spec, _ := specialFileFor(rel); spec.Class == classAppendOnly && ours != nil && theirs != nil {
		// Logs and rolling files merge three-way, like the merge driver
		// does: the base (stage 1) tells a deletion from an insert.
		base, _ := gitShowBytes(repoPath, ":1:"+rel)
		merged = mergeAppendOnly(base, ours, theirs, merge)
	} else {
		merged = merge(ours, theirs)
	}
	if merged == nil && (len(ours) > 0 || len(theirs) > 0) {
		return errors.New("one side does not parse, so merging would drop its entries")
	}
	// A teammate can commit the path (or a parent dir) as a symlink;
	// writing through it would land outside the KB. Refuse anything that
	// is not a regular file, and replace the file atomically.
	abs := filepath.Join(repoPath, rel)
	if fi, err := os.Lstat(abs); err == nil {
		if !fi.Mode().IsRegular() {
			return fmt.Errorf("the file is not a regular file (%s), refusing to write through it", fi.Mode().Type())
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("cannot stat the file: %w", err)
	}
	if symlinkEscapes(repoPath, abs) {
		return errors.New("a parent directory is a symlink leading outside the KB, refusing to write through it")
	}
	if err := writeFileAtomic(abs, merged, 0o644); err != nil {
		return fmt.Errorf("writing the merged file failed: %w", err)
	}
	if out, err := runCmdErr(repoPath, "git", "--literal-pathspecs", "add", "--", rel); err != nil {
		msg := redactGitOutput(firstLine(out))
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("git add of the merged file failed: %s", msg)
	}
	return nil
}

// mergeLedgerContent unions the extraction-ledger maps, keeping the
// newest entry per repo key. Safe by the ledger's own contract: it is
// an optimization (skip duplicate extraction), never a source of
// truth, so the worst possible merge outcome is one redundant
// extraction.
func mergeLedgerContent(ours, theirs []byte) []byte {
	// A side that does not parse refuses the merge (nil), like the
	// #154 mergers: treating it as empty would drop all its entries.
	parse := func(b []byte) (map[string]ledgerEntry, bool) {
		var l extractionLedger
		if len(bytes.TrimSpace(b)) == 0 {
			return map[string]ledgerEntry{}, true
		}
		if json.Unmarshal(b, &l) != nil {
			l = extractionLedger{}
			if json.NewDecoder(bytes.NewReader(b)).Decode(&l) != nil {
				return nil, false
			}
		}
		if l.Repos == nil {
			return map[string]ledgerEntry{}, true
		}
		return l.Repos, true
	}
	merged, okOurs := parse(ours)
	theirRepos, okTheirs := parse(theirs)
	if !okOurs || !okTheirs {
		return nil
	}
	for key, theirEntry := range theirRepos {
		ourEntry, ok := merged[key]
		switch {
		case !ok, ledgerEntryNewer(theirEntry, ourEntry):
			merged[key] = theirEntry
		case ledgerEntryNewer(ourEntry, theirEntry):
		default:
			// A tie: the larger encoding wins, so the merge driver
			// writes the same bytes whichever side git calls ours.
			tieKey := func(e ledgerEntry) string { return e.ExtractedAt + "\x00" + e.SHA + "\x00" + e.By }
			if tieKey(theirEntry) > tieKey(ourEntry) {
				merged[key] = theirEntry
			}
		}
	}
	data, err := json.MarshalIndent(&extractionLedger{Repos: merged}, "", "  ")
	if err != nil {
		return ours
	}
	return append(data, '\n')
}

// ledgerEntryNewer reports whether a was extracted after b.
func ledgerEntryNewer(a, b ledgerEntry) bool {
	ta, errA := time.Parse(time.RFC3339, a.ExtractedAt)
	tb, errB := time.Parse(time.RFC3339, b.ExtractedAt)
	if errA != nil || errB != nil {
		return a.ExtractedAt > b.ExtractedAt
	}
	return ta.After(tb)
}

// mergeSessionsLogContent merges a session-mining log
// ({"last_scan":…, "processed":{<id>:…}}) from both sides of a conflict.
// Serves wiki/_sessions_log.json and wiki/_codex_sessions_log.json, which
// share one on-disk shape by design (codex_log.go).
//
// Every machine mines its OWN sessions, so the two sides almost always
// carry disjoint `processed` keys and a union is exactly right. The line
// that actually collides is `last_scan`: updateScanTimestamp rewrites it
// on every `sync --sessions` run whether or not anything was mined, and
// cron fires that job at the same wall-clock slots on every machine.
// Without this merge the rebase aborts, and per the note at the top of
// this file every later pull then fails on the same conflict.
//
// Entries are kept as json.RawMessage rather than a typed struct: values
// are heterogeneously shaped (an early format stored a bare timestamp
// string, the current one an object) and unknown top-level keys must
// survive a round-trip.
func mergeSessionsLogContent(ours, theirs []byte) []byte {
	// A side (or its processed map) that does not parse refuses the
	// merge (nil) rather than count as empty and drop every entry.
	processed := func(doc map[string]json.RawMessage) (map[string]json.RawMessage, bool) {
		out := map[string]json.RawMessage{}
		if raw, ok := doc["processed"]; ok && string(bytes.TrimSpace(raw)) != "null" {
			if json.Unmarshal(raw, &out) != nil {
				return nil, false
			}
		}
		return out, true
	}

	ourDoc, okOurs := decodeJSONObjectLenient(ours)
	theirDoc, okTheirs := decodeJSONObjectLenient(theirs)
	if !okOurs || !okTheirs {
		return nil
	}
	merged, okOurs := processed(ourDoc)
	theirProcessed, okTheirs := processed(theirDoc)
	if !okOurs || !okTheirs {
		return nil
	}
	for id, theirEntry := range theirProcessed {
		ourEntry, ok := merged[id]
		if !ok {
			merged[id] = theirEntry
			continue
		}
		winner, loser := symmetricPick(ourEntry, theirEntry, sessionEntryNewer), theirEntry
		if bytes.Equal(winner, theirEntry) {
			loser = ourEntry
		}
		merged[id] = withRemineSkip(withHigherWatermark(winner, loser), loser)
	}

	// Union top-level keys so a field added by a newer scribe on one
	// machine is not dropped by an older one on the other.
	out := unionTopLevel(ourDoc, theirDoc)
	out["last_scan"] = newerTimestampField(ourDoc["last_scan"], theirDoc["last_scan"])
	if len(out["last_scan"]) == 0 {
		delete(out, "last_scan")
	}

	procData, err := json.Marshal(merged)
	if err != nil {
		return ours
	}
	out["processed"] = procData

	data, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return ours
	}
	return append(data, '\n')
}

// decodeJSONObjectLenient parses one side of a conflict as a JSON
// object. An empty side is an empty object, and a valid leading object
// followed by trailing garbage is recovered (the same salvage as
// loadAbsorbLog). ok is false only when a non-empty side yields no
// object: the merger must then refuse rather than drop that side.
func decodeJSONObjectLenient(b []byte) (map[string]json.RawMessage, bool) {
	if len(bytes.TrimSpace(b)) == 0 {
		return map[string]json.RawMessage{}, true
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(b, &m) != nil {
		m = nil
		if json.NewDecoder(bytes.NewReader(b)).Decode(&m) != nil {
			return nil, false
		}
	}
	if m == nil { // a literal null
		m = map[string]json.RawMessage{}
	}
	return m, true
}

// mergeTimestampMapContent merges a flat {name: entry} log whose
// entries are an RFC3339 string or an object with `at`/`extracted`
// (_contextualized_log.json, _contextualized_wiki_log.json,
// _absorb_log.json). Keys union; on a shared key the newer entry wins.
// Each machine processes its own files, so the sides are mostly
// disjoint. Returns nil (merge refused) when a non-empty side won't
// parse.
func mergeTimestampMapContent(ours, theirs []byte) []byte {
	merged, okOurs := decodeJSONObjectLenient(ours)
	theirMap, okTheirs := decodeJSONObjectLenient(theirs)
	if !okOurs || !okTheirs {
		return nil
	}
	for name, theirEntry := range theirMap {
		if ourEntry, ok := merged[name]; ok {
			merged[name] = symmetricPick(ourEntry, theirEntry, sessionEntryNewer)
		} else {
			merged[name] = theirEntry
		}
	}
	data, err := json.MarshalIndent(merged, "", "  ")
	if err != nil {
		return ours
	}
	return append(data, '\n')
}

// mergeOutcomesContent merges wiki/_extraction_outcomes.json, an
// append-only {"entries": [...]} list. Entries dedupe on their compacted
// JSON (the shared base appears on both sides, possibly indented
// differently) and sort oldest first. Unknown top-level keys survive.
// Returns nil (merge refused) when a non-empty side, or its entries
// list, won't parse.
func mergeOutcomesContent(ours, theirs []byte) []byte {
	parse := func(b []byte) (map[string]json.RawMessage, []json.RawMessage, bool) {
		doc, ok := decodeJSONObjectLenient(b)
		if !ok {
			return nil, nil, false
		}
		var entries []json.RawMessage
		if raw, present := doc["entries"]; present && json.Unmarshal(raw, &entries) != nil {
			return nil, nil, false
		}
		return doc, entries, true
	}
	ourDoc, ourEntries, okOurs := parse(ours)
	theirDoc, theirEntries, okTheirs := parse(theirs)
	if !okOurs || !okTheirs {
		return nil
	}

	seen := map[string]bool{}
	entries := []json.RawMessage{}
	for _, entry := range append(ourEntries, theirEntries...) {
		var compacted bytes.Buffer
		if json.Compact(&compacted, entry) != nil {
			continue
		}
		if !seen[compacted.String()] {
			seen[compacted.String()] = true
			entries = append(entries, compacted.Bytes())
		}
	}
	entryTime := func(raw json.RawMessage) string {
		var e struct {
			Timestamp string `json:"timestamp"`
		}
		_ = json.Unmarshal(raw, &e)
		return e.Timestamp
	}
	// Equal or missing timestamps fall back to the compacted JSON, so the
	// order never depends on which side was ours.
	sort.Slice(entries, func(i, j int) bool {
		ti, tj := entryTime(entries[i]), entryTime(entries[j])
		if ti != tj {
			return ti < tj
		}
		return bytes.Compare(entries[i], entries[j]) < 0
	})

	out := unionTopLevel(ourDoc, theirDoc)
	entriesData, err := json.Marshal(entries)
	if err != nil {
		return ours
	}
	out["entries"] = entriesData
	data, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return ours
	}
	return append(data, '\n')
}

// sessionEntryNewer reports whether processed entry a is newer than b.
// Handles both shapes: a bare RFC3339 string, or an object carrying an
// "extracted" timestamp. Unparseable entries never win, so `ours` stands.
func sessionEntryNewer(a, b json.RawMessage) bool {
	ta, okA := sessionEntryTime(a)
	tb, okB := sessionEntryTime(b)
	if !okA {
		return false
	}
	if !okB {
		return true
	}
	return ta.After(tb)
}

func sessionEntryTime(raw json.RawMessage) (time.Time, bool) {
	if len(raw) == 0 {
		return time.Time{}, false
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		t, err := time.Parse(time.RFC3339, s)
		return t, err == nil
	}
	var obj struct {
		Extracted string `json:"extracted"`
		At        string `json:"at"` // absorb-log entries
	}
	if json.Unmarshal(raw, &obj) == nil && obj.Extracted+obj.At != "" {
		stamp := obj.Extracted
		if stamp == "" {
			stamp = obj.At
		}
		t, err := time.Parse(time.RFC3339, stamp)
		return t, err == nil
	}
	return time.Time{}, false
}

// newerTimestampField picks the later of two RFC3339 JSON strings,
// falling back to whichever side is present.
func newerTimestampField(ours, theirs json.RawMessage) json.RawMessage {
	return symmetricPick(ours, theirs, sessionEntryNewer)
}

// symmetricPick returns the value that wins a key both sides hold: the
// newer one by newer, and on a tie (equal, missing or unparseable
// timestamps) the one whose compacted JSON sorts last. The merge driver
// passes the sides in git's order, which differs between the two
// machines; this keeps their merged bytes identical.
func symmetricPick(a, b json.RawMessage, newer func(x, y json.RawMessage) bool) json.RawMessage {
	switch {
	case newer(a, b):
		return a
	case newer(b, a):
		return b
	case bytes.Compare(compactJSON(a), compactJSON(b)) >= 0:
		return a
	default:
		return b
	}
}

// compactJSON is raw without insignificant whitespace (raw itself when it
// does not parse).
func compactJSON(raw json.RawMessage) []byte {
	var buf bytes.Buffer
	if json.Compact(&buf, raw) != nil {
		return raw
	}
	return buf.Bytes()
}

// unionTopLevel unions two documents' top-level keys; a key both sides
// set to different values keeps the one whose compacted JSON sorts last.
func unionTopLevel(a, b map[string]json.RawMessage) map[string]json.RawMessage {
	never := func(_, _ json.RawMessage) bool { return false }
	out := make(map[string]json.RawMessage, len(a)+len(b))
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		if cur, ok := out[k]; ok {
			out[k] = symmetricPick(cur, v, never)
		} else {
			out[k] = v
		}
	}
	return out
}

// mergeLeaseContent resolves a dream-lease conflict in the REMOTE's
// favor: the first claim to reach origin wins the race, and the loser's
// acquireDreamLease re-check then sees the winner's lease and backs
// off. (Latest-expiry semantics would let the racing loser keep its own
// claim and dream anyway.)
func mergeLeaseContent(ours, theirs []byte) []byte {
	if len(ours) > 0 {
		return ours
	}
	return theirs
}

// mergeUnionLines merges an append-only text file: the remote side's
// content followed by every local line not already present. For two
// machines that appended different tails to a common base this yields
// base + remote tail + local tail — nothing lost, order stable.
func mergeUnionLines(ours, theirs []byte) []byte {
	if len(ours) == 0 {
		return theirs
	}
	if len(theirs) == 0 {
		return ours
	}
	seen := map[string]bool{}
	for line := range strings.SplitSeq(strings.TrimRight(string(ours), "\n"), "\n") {
		seen[line] = true
	}
	var extra []string
	for line := range strings.SplitSeq(strings.TrimRight(string(theirs), "\n"), "\n") {
		if !seen[line] {
			extra = append(extra, line)
		}
	}
	out := strings.TrimRight(string(ours), "\n") + "\n"
	if len(extra) > 0 {
		out += strings.Join(extra, "\n") + "\n"
	}
	return []byte(out)
}

// withHigherWatermark returns winner, carrying other's through_seq when it
// is higher: a watermark never moves back on merge, whichever side's
// timestamp wins (session_watermark.go).
func withHigherWatermark(winner, other json.RawMessage) json.RawMessage {
	var winnerEntry, otherEntry any
	if json.Unmarshal(winner, &winnerEntry) != nil || json.Unmarshal(other, &otherEntry) != nil {
		return winner
	}
	otherSeq, ok := entryThroughSeq(otherEntry)
	winnerSeq, _ := entryThroughSeq(winnerEntry)
	if !ok || otherSeq <= winnerSeq {
		return winner
	}
	var carried any
	switch w := winnerEntry.(type) {
	case map[string]any:
		copied := maps.Clone(w)
		copied[sessionsLogThroughSeqKey] = otherSeq
		delete(copied, sessionsLogPartialKey)
		// The winner's mark was decided against its older watermark.
		delete(copied, sessionsLogRemineSkipKey)
		if entryPartial(otherEntry) {
			copied[sessionsLogPartialKey] = true
		}
		carried = copied
	case string:
		carried = sessionsLogEntry(nil, w, mineMark{ThroughSeq: otherSeq, Partial: entryPartial(otherEntry)})
	default:
		return winner
	}
	data, err := json.Marshal(carried)
	if err != nil {
		return winner
	}
	return data
}

// withRemineSkip carries other's remine skip mark onto winner when winner
// has none and both sit at the same watermark. Setting the mark does not
// change `extracted`, so on a tie the side without it could win and drop
// it. A stale mark is harmless (each run re-checks ccrider and clears it);
// a dropped one costs a repeat report, so the merge keeps it.
func withRemineSkip(winner, other json.RawMessage) json.RawMessage {
	var winnerEntry, otherEntry any
	if json.Unmarshal(winner, &winnerEntry) != nil || json.Unmarshal(other, &otherEntry) != nil {
		return winner
	}
	reason := entryRemineSkip(otherEntry)
	winnerMap, ok := winnerEntry.(map[string]any)
	if !ok || reason == "" || entryRemineSkip(winnerEntry) != "" {
		return winner
	}
	winnerSeq, winnerOK := entryThroughSeq(winnerEntry)
	otherSeq, otherOK := entryThroughSeq(otherEntry)
	if !winnerOK || !otherOK || winnerSeq != otherSeq {
		return winner
	}
	carried := maps.Clone(winnerMap)
	carried[sessionsLogRemineSkipKey] = reason
	data, err := json.Marshal(carried)
	if err != nil {
		return winner
	}
	return data
}
