package main

import (
	"bytes"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// conflictHit is one KB markdown file containing unresolved git
// merge-conflict markers.
type conflictHit struct {
	Rel  string // path relative to KB root
	Line int    // 1-based line of the first marker
}

// findConflictMarkers scans the wiki content dirs plus raw/articles for
// unresolved git merge-conflict markers. Team KBs auto-pull before sync,
// so a botched manual merge can land "<<<<<<< HEAD" blocks in articles
// where they poison search results and LLM context until someone
// notices. Only the "<<<<<<< " and ">>>>>>> " line prefixes count — a
// bare "=======" line is a legal setext-heading underline in markdown
// and can't be used as a signal on its own. One hit per file (first
// marker), sorted by path.
func findConflictMarkers(root string) []conflictHit {
	paths := conflictScanPaths(root)
	lines := make([]int, len(paths))
	readFilesParallel(paths, func(i int, content []byte) {
		lines[i] = firstConflictMarkerLine(content)
	})
	return conflictHits(root, paths, lines)
}

// conflictScanPaths lists the files findConflictMarkers scans, deduped
// by KB-relative path. Listing first and reading in parallel (or, in
// doctor, sharing one read with the secret scan) keeps the scan off
// doctor's critical path (#178).
func conflictScanPaths(root string) []string {
	var paths []string
	seen := map[string]bool{}
	add := func(path string) {
		rel := relPath(root, path)
		if !seen[rel] {
			seen[rel] = true
			paths = append(paths, path)
		}
	}
	_, _ = walkMarkdownPaths(root, false, func(path string) error {
		add(path)
		return nil
	})

	// raw/articles isn't part of wikiDirs but pulled merges land there
	// too (captured URLs, collected research).
	rawDir := filepath.Join(root, "raw", "articles")
	_ = filepath.Walk(rawDir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil //nolint:nilerr // skip unreadable, continue walk
		}
		if !strings.HasSuffix(path, ".md") || strings.HasPrefix(info.Name(), ".") {
			return nil
		}
		add(path)
		return nil
	})
	return paths
}

// conflictHits turns per-file first-marker lines (indexed like paths, 0
// for none) into hits sorted by path.
func conflictHits(root string, paths []string, lines []int) []conflictHit {
	var hits []conflictHit
	for i, line := range lines {
		if line > 0 {
			hits = append(hits, conflictHit{Rel: relPath(root, paths[i]), Line: line})
		}
	}
	sort.Slice(hits, func(i, j int) bool { return hits[i].Rel < hits[j].Rel })
	return hits
}

// firstConflictMarkerLine returns the 1-based line number of the first
// git conflict marker in content, or 0 when there is none. Manual line
// splitting instead of bufio.Scanner — articles can exceed Scanner's
// 64K default line limit.
//
// Two escapes, because articles about git legitimately show the
// markers: a fenced code block (``` or ~~~) is skipped entirely, and a
// line carrying "scribe:allow" is skipped on its own.
func firstConflictMarkerLine(content []byte) int {
	openMarker := []byte("<<<<<<< ")
	closeMarker := []byte(">>>>>>> ")
	// Every marker line starts with one of the two markers, so content
	// holding neither cannot have one; skip the line walk (#178).
	if !bytes.Contains(content, openMarker) && !bytes.Contains(content, closeMarker) {
		return 0
	}
	allow := []byte("scribe:allow")
	inFence := false
	lineNo := 1
	for start := 0; start < len(content); lineNo++ {
		end := bytes.IndexByte(content[start:], '\n')
		var line []byte
		if end < 0 {
			line = content[start:]
			start = len(content)
		} else {
			line = content[start : start+end]
			start += end + 1
		}
		trimmed := bytes.TrimLeft(line, " \t")
		if bytes.HasPrefix(trimmed, []byte("```")) || bytes.HasPrefix(trimmed, []byte("~~~")) {
			inFence = !inFence
			continue
		}
		if inFence || bytes.Contains(line, allow) {
			continue
		}
		if bytes.HasPrefix(line, openMarker) || bytes.HasPrefix(line, closeMarker) {
			return lineNo
		}
	}
	return 0
}
