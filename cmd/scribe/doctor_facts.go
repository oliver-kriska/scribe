package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// The atomic-facts pass fails softly: a chapter whose reply holds no usable
// JSON is logged and the article is written without its facts. On a hosted
// reasoning model that can be most calls (hidden reasoning uses up the output
// cap) while every run still reports ok, so doctor counts the outcomes.
//
// Only the newest articles are read, up to factsYieldChapters chapters, so
// the row clears once a fix has produced enough good chapters instead of
// waiting for the bad ones to age out. A share of empty chapters is normal
// (reference lists, link dumps), hence the threshold.
const (
	factsYieldLookbackDays = 30
	factsYieldChapters     = 50
	factsYieldMinChapters  = 8
	factsYieldWarnPercent  = 25
)

// checkFactsYield warns when many recent chapters got nothing usable from the
// facts pass. No row when the pass is off or has not run lately.
func checkFactsYield(root string, cfg *ScribeConfig, now time.Time) []check {
	if cfg == nil || !shouldRunFactsPass(cfg.Absorb) {
		return nil
	}
	dir := filepath.Join(root, "output", "facts")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return []check{{
			Section: "telemetry", Name: "atomic facts", Status: statusWarn,
			Detail: err.Error(),
			Fix:    "check filesystem permissions on output/facts/",
		}}
	}
	type factsFile struct {
		name string
		mod  time.Time
	}
	cutoff := now.AddDate(0, 0, -factsYieldLookbackDays)
	var files []factsFile
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		if fi, err := e.Info(); err == nil && fi.ModTime().After(cutoff) {
			files = append(files, factsFile{e.Name(), fi.ModTime()})
		}
	}
	slices.SortFunc(files, func(a, b factsFile) int { return b.mod.Compare(a.mod) })

	var articles, chapters, empty int
	for _, f := range files {
		if chapters >= factsYieldChapters {
			break
		}
		data, err := os.ReadFile(filepath.Join(dir, f.name))
		if err != nil {
			continue
		}
		var m struct {
			Chapters []factsChapterEntry `json:"chapters"`
		}
		if json.Unmarshal(data, &m) != nil || len(m.Chapters) == 0 {
			continue
		}
		articles++
		chapters += len(m.Chapters)
		for _, ch := range m.Chapters {
			if ch.Failed || ch.Count == 0 {
				empty++
			}
		}
	}
	if chapters == 0 {
		return nil
	}
	detail := fmt.Sprintf("%d of %d chapters got no usable facts (newest %d article(s), last %dd)",
		empty, chapters, articles, factsYieldLookbackDays)
	if chapters < factsYieldMinChapters || empty*100 < chapters*factsYieldWarnPercent {
		return []check{{Section: "telemetry", Name: "atomic facts", Status: statusOK, Detail: detail}}
	}
	return []check{{
		Section: "telemetry", Name: "atomic facts", Status: statusWarn,
		Detail: detail + "; their pages were written without them",
		Fix: "look for `facts chapter` lines in the sync log. If replies are empty or truncated on a hosted reasoning model, " +
			"set absorb.facts_reasoning (off or low) in scribe.yaml; this clears as new articles are absorbed",
	}}
}
