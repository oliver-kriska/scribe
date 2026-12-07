package main

import (
	"bytes"
	"path/filepath"
	"strings"
)

// Tools-mode pass-2 (the default absorb.pass2_mode) runs `claude -p` with
// Read/Write/Edit, so the model writes wiki pages itself and the overwrite
// guards in carryOnOverwrite never see the write (issue #159). The KB is a
// git repo and pass-2 runs in a known window, so the guards run after the
// fact instead: snapshot what the pages looked like before the pass, then
// for every page that existed before and changed, run the same guards with
// the old bytes as input and write the result back before the pass-2
// commit. Edits and whole-page rewrites are treated alike, exactly as the
// envelope path treats every create that replaces a page.

// toolsPass2Snapshot is the pre-pass state of the KB's wiki dirs.
type toolsPass2Snapshot struct {
	root string
	ok   bool
	// dirty holds the content of every changed or untracked wiki page
	// before the pass. A page here is compared against this content, not
	// HEAD: an earlier absorb in the same sync may have written it, and
	// those changes are not this pass's to undo. A page absent from dirty
	// was clean, so HEAD is its pre-pass content.
	dirty map[string][]byte
	// deleted holds pages already deleted before the pass. One the model
	// recreates is a new page, not an overwrite of the HEAD version.
	deleted map[string]bool
}

// toolsPass2Entry is one `git status` path under a wiki dir.
type toolsPass2Entry struct {
	rel        string
	untracked  bool
	deleted    bool
	renamedOld bool // the source side of a rename (no file on disk)
}

// wikiStatus lists changed and untracked paths under wikiDirs. ok=false
// when git is unavailable or root is not a work tree.
func wikiStatus(root string) ([]toolsPass2Entry, bool) {
	if !insideGitWorkTree(root) {
		return nil, false
	}
	// Porcelain paths are relative to the repository root; a KB that is a
	// subdirectory of its repo needs them relative to the KB.
	prefix := runCmd(root, "git", "rev-parse", "--show-prefix")
	// --no-optional-locks: a status run must not take index.lock and
	// collide with the user's own git client mid-sync.
	args := append([]string{"--no-optional-locks", "-C", root, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--"}, wikiDirs...)
	out, err := runCmdRaw("", "git", args...)
	if err != nil {
		return nil, false
	}
	var entries []toolsPass2Entry
	fields := bytes.Split(out, []byte{0})
	for j := 0; j < len(fields); j++ {
		f := string(fields[j])
		if len(f) < 4 {
			continue
		}
		xy, rel := f[:2], strings.TrimPrefix(f[3:], prefix)
		entries = append(entries, toolsPass2Entry{rel: rel, untracked: xy == "??", deleted: strings.Contains(xy, "D")})
		if xy[0] == 'R' || xy[0] == 'C' || xy[1] == 'R' || xy[1] == 'C' {
			// -z puts the rename source in the next field.
			if j+1 < len(fields) {
				j++
				entries = append(entries, toolsPass2Entry{rel: strings.TrimPrefix(string(fields[j]), prefix), renamedOld: true})
			}
		}
	}
	return entries, true
}

// toolsPass2Page reports whether rel is a page the guards apply to: a .md
// file the envelope path could also write (validateActionPath rejects
// raw/, output/, generated _-files and symlink escapes).
func toolsPass2Page(root, rel string) (string, bool) {
	if !strings.HasSuffix(strings.ToLower(rel), ".md") {
		return "", false
	}
	abs, err := validateActionPath(root, filepath.FromSlash(rel))
	return abs, err == nil
}

// snapshotToolsPass2 records the pre-pass content of every changed or
// untracked wiki page. Without git it returns ok=false and the post-pass
// logs that the guards did not run.
func snapshotToolsPass2(root string) toolsPass2Snapshot {
	snap := toolsPass2Snapshot{root: root, dirty: map[string][]byte{}, deleted: map[string]bool{}}
	entries, ok := wikiStatus(root)
	if !ok {
		return snap
	}
	snap.ok = true
	for _, e := range entries {
		if e.deleted || e.renamedOld {
			// git rm --cached lists a path as both "D " and "??" while the
			// file stays on disk; the file on disk wins.
			if !fileExists(filepath.Join(root, filepath.FromSlash(e.rel))) {
				snap.deleted[e.rel] = true
			}
			continue
		}
		abs, ok := toolsPass2Page(root, e.rel)
		if !ok {
			continue
		}
		if data, err := readRegularFile(abs); err == nil {
			snap.dirty[e.rel] = data
		}
	}
	return snap
}

// carryToolsPass2Overwrites runs the overwrite guards on every wiki page
// the pass rewrote from source (the raw article). Only pages whose
// sources: now name source count as the model's rewrite, the same test
// the envelope path's OverwriteSource applies: another writer's change
// during the pass (lint --fix, the user, an agent session) is not an
// overwrite and is left alone. A page created by the pass (untracked and
// absent from the snapshot, deleted before it, or not in HEAD) has
// nothing to carry. Returns how many pages it changed.
func carryToolsPass2Overwrites(snap toolsPass2Snapshot, source string, opts ApplyOptions) int {
	if !snap.ok {
		logMsg("sync", "pass2 tools: KB is not a git work tree; overwrite guards (related, title, status, sections) did not run")
		return 0
	}
	entries, ok := wikiStatus(snap.root)
	if !ok {
		logMsg("sync", "pass2 tools: git status failed; overwrite guards did not run")
		return 0
	}
	checked, changed, foreign := 0, 0, 0
	for _, e := range entries {
		if e.deleted || e.renamedOld || snap.deleted[e.rel] {
			continue
		}
		abs, ok := toolsPass2Page(snap.root, e.rel)
		if !ok {
			continue
		}
		old, had := snap.dirty[e.rel]
		if !had {
			if e.untracked {
				continue // new page
			}
			// --filters: the bytes as checked out (eol, smudge), which
			// is what the model read and what the new page is compared to.
			blob, err := runCmdRaw(snap.root, "git", "cat-file", "--filters", "HEAD:./"+e.rel)
			if err != nil {
				continue // not in HEAD: created since
			}
			old = blob
		}
		cur, err := readRegularFile(abs)
		if err != nil || bytes.Equal(cur, old) {
			continue
		}
		if !pageOwnedBySource(abs, source) {
			foreign++
			continue
		}
		checked++
		next := carryOverwriteFrom("pass2 tools "+e.rel, old, string(cur), opts)
		if next == string(cur) {
			continue
		}
		// Another writer may have saved the page since it was read; its
		// change wins over the guards.
		if again, err := readRegularFile(abs); err != nil || !bytes.Equal(again, cur) {
			logMsg("sync", "pass2 tools: %s changed while the overwrite guards ran; left as is", e.rel)
			continue
		}
		if err := writeFileAtomic(abs, []byte(next), 0o644); err != nil {
			logMsg("sync", "pass2 tools: write %s after overwrite guards: %v", e.rel, err)
			continue
		}
		changed++
	}
	if checked > 0 || foreign > 0 {
		logMsg("sync", "pass2 tools: overwrite guards checked %d rewritten page(s), changed %d; left alone %d changed page(s) without %s in sources:", checked, changed, foreign, filepath.Base(source))
	}
	return changed
}
