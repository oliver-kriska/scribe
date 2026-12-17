package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Drop-file staging. collectDropFiles copies each project's unprocessed
// `.claude/<kb>/*.md` handoffs into output/drops-<project>/; extraction
// feeds them to the model; finishDropStaging removes what the model saw.
//
// Two rules keep a drop from being lost:
//   - only drops the model actually received are removed from staging —
//     the envelope path caps its files block, and anything past the cap
//     stays staged for the next extraction (which projectsNeedingExtraction
//     schedules as long as the staging dir is non-empty);
//   - staged names are collision-safe, because a worktree and the main
//     checkout can each carry a same-named drop file.

// dropStagingDir is where a project's collected drops wait for extraction.
func dropStagingDir(root, pname string) string {
	return filepath.Join(root, "output", "drops-"+pname)
}

// stagedDrops lists the staged drop files in stable (name) order.
func stagedDrops(staging string) []string {
	drops, _ := filepath.Glob(filepath.Join(staging, "*.md"))
	sort.Strings(drops)
	return drops
}

// dropDigest identifies a drop by its bytes, wherever the file lives.
type dropDigest = [sha256.Size]byte

// dropDigestSet is a set of drop digests.
type dropDigestSet = map[dropDigest]struct{}

// stagedDropDigests hashes every staged drop once, keyed by staged path.
// Collection uses the values to skip a drop whose bytes are already
// staged without re-reading the whole staging dir per drop (the scan was
// quadratic: 85 drops against 65k leftover copies made one sync spend two
// minutes collecting). Extraction takes them before dispatch, because a
// drop parked in drops-unextracted/ is gone from staging by the time
// finishDropStaging records what the model consumed.
func stagedDropDigests(staging string) map[string]dropDigest {
	digests := map[string]dropDigest{}
	for _, p := range stagedDrops(staging) {
		if data, err := os.ReadFile(p); err == nil {
			digests[p] = sha256.Sum256(data)
		}
	}
	return digests
}

// consumedDropsLedger is the per-machine record (under output/, which
// is gitignored) of every drop digest the model has consumed. Content,
// not mtime, is what makes a drop processed: a new worktree copies the
// gitignored drop dir, so an old drop reappears with a fresh mtime.
// One ledger per KB, since the same bytes are the same handoff in any
// project. shortcut: grows by 65 bytes per consumed drop and is never
// compacted; prune it if it ever reaches megabytes.
const consumedDropsLedger = "consumed-drops.txt"

func consumedDropsLedgerPath(root string) string {
	return filepath.Join(root, "output", consumedDropsLedger)
}

// loadConsumedDrops reads the ledger. A missing or unreadable ledger is
// an empty set: the mtime stamp still covers drops whose original is
// still in a checkout. A parked drop is in the ledger too, so moving it
// back unchanged does not retry it; edit it to retry.
func loadConsumedDrops(root string) dropDigestSet {
	consumed := dropDigestSet{}
	path := consumedDropsLedgerPath(root)
	f, err := os.Open(path)
	if err != nil {
		if !os.IsNotExist(err) {
			logPhaseDegraded("sync", "drop ledger", " read %s: %v", path, err)
		}
		return consumed
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		raw, err := hex.DecodeString(strings.TrimSpace(scanner.Text()))
		if err != nil || len(raw) != sha256.Size {
			continue
		}
		consumed[dropDigest(raw)] = struct{}{}
	}
	if err := scanner.Err(); err != nil {
		logPhaseDegraded("sync", "drop ledger", " read %s: %v", path, err)
	}
	return consumed
}

// recordConsumedDrops appends digests to the ledger.
func recordConsumedDrops(root string, digests []dropDigest) error {
	if len(digests) == 0 {
		return nil
	}
	var sb strings.Builder
	for _, d := range digests {
		sb.WriteString(hex.EncodeToString(d[:]))
		sb.WriteByte('\n')
	}
	path := consumedDropsLedgerPath(root)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(sb.String()); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// stagedDropDest picks a destination name for src inside staging that
// does not clobber a file already there (a same-named drop from another
// worktree, or a leftover deferred from the previous run).
func stagedDropDest(staging, src string) string {
	base := filepath.Base(src)
	dest := filepath.Join(staging, base)
	if !fileExists(dest) {
		return dest
	}
	stem := strings.TrimSuffix(base, ".md")
	tag := shortHash(filepath.Dir(src))[:8]
	dest = filepath.Join(staging, fmt.Sprintf("%s-%s.md", stem, tag))
	for i := 2; fileExists(dest); i++ {
		dest = filepath.Join(staging, fmt.Sprintf("%s-%s-%d.md", stem, tag, i))
	}
	return dest
}

// finishDropStaging records the digests of the drops the model consumed,
// removes them from staging and stamps the manifest. digests maps each
// staged path to its digest, taken before dispatch (parked drops have
// moved by now). Drops still staged afterwards are logged and left for
// the next extraction. The stamp advances whenever anything was
// consumed: it gates *collection* (sources newer than it are copied
// again), and every staged file was already collected.
func finishDropStaging(root, pname, staging string, consumed []string, digests map[string]dropDigest, entry *ProjectEntry, timestamp string) {
	if !dirExists(staging) {
		return
	}
	var consumedDigests []dropDigest
	for _, p := range consumed {
		if d, ok := digests[p]; ok {
			consumedDigests = append(consumedDigests, d)
		}
	}
	// A failed write costs at most one re-extraction of a copy whose
	// original is gone; it must not block the cleanup below.
	if err := recordConsumedDrops(root, consumedDigests); err != nil {
		logPhaseDegraded("sync", "drop ledger", " [%s] record consumed drops: %v", pname, err)
	}
	for _, p := range consumed {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			logMsg("sync", " [%s] remove consumed drop %s: %v", pname, p, err)
		}
	}
	if len(consumed) > 0 {
		entry.LastDropProcessed = timestamp
	}
	left := stagedDrops(staging)
	if len(left) == 0 {
		os.RemoveAll(staging)
		return
	}
	logMsg("sync", " [%s] %d drop file(s) deferred to the next extraction (files budget) — still staged in %s", pname, len(left), staging)
}

// dropMergeTarget returns the KB page (root-relative) a staged drop asks
// to merge into, or "" when it asks for a new page or names no page that
// exists. A drop with `action: append|update` names its page by `target`
// or by `title`. The extract prompt allows `append` only on a path the
// model was shown, and extraction never shows existing pages, so the
// model answered such drops with `create`, which the executor refuses
// on an existing file: the update was lost (3 of 19 drops on 2026-11-13).
// titles is called only when a lookup by title is needed.
func dropMergeTarget(root string, data []byte, titles func() map[string]string) string {
	raw, err := parseFrontmatterRaw(data)
	if err != nil {
		return ""
	}
	action, _ := raw["action"].(string)
	if action != "append" && action != "update" {
		return ""
	}
	if t, _ := raw["target"].(string); t != "" {
		if abs, err := validateActionPath(root, t); err == nil && fileExists(abs) {
			return filepath.ToSlash(t)
		}
	}
	title, _ := raw["title"].(string)
	if title = strings.ToLower(strings.TrimSpace(title)); title == "" {
		return ""
	}
	return titles()[title]
}

// kbTitlePaths maps each lowercased article title to its root-relative
// path. A title shared by two pages maps to "" (ambiguous): merging a
// drop into the wrong one is worse than letting the model create.
func kbTitlePaths(root string) map[string]string {
	out := map[string]string{}
	_ = walkArticles(root, func(path string, content []byte) error {
		fm, err := parseFrontmatter(content)
		if err != nil || fm == nil || fm.Title == "" {
			return nil //nolint:nilerr // unparseable article: skip it, keep walking
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return nil //nolint:nilerr // outside root: skip
		}
		key := strings.ToLower(strings.TrimSpace(fm.Title))
		if _, dup := out[key]; dup {
			out[key] = ""
			return nil
		}
		out[key] = filepath.ToSlash(rel)
		return nil
	})
	return out
}
