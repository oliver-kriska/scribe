package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	gosync "sync"
)

// absorbCheckpoint records which entities of a json-mode two-pass absorb
// already got their page. A run stopped partway through pass 2 (daily
// budget, rate limit, a crash) used to start the article over: pass 1, the
// facts pass and every page again. An article whose pass 2 cost more than
// one day's budget then never finished, and used the whole budget each day
// trying. With a checkpoint the next run reuses the plan and writes only the
// remaining pages.
//
// It is only valid for the same source content and the same plan: SHA is
// the raw article's content hash (absorbContentSHAs, so contextualize
// enrichment doesn't invalidate it) and PlanSHA the plan file's hash.
type absorbCheckpoint struct {
	SHA     string   `json:"sha"`
	PlanSHA string   `json:"plan_sha"`
	Done    []string `json:"done"`

	path string
	mu   gosync.Mutex
}

// absorbCheckpointPath is output/absorb-progress/<raw stem>.json.
func absorbCheckpointPath(root, rawName string) string {
	return filepath.Join(root, "output", "absorb-progress", strings.TrimSuffix(rawName, ".md")+".json")
}

// loadAbsorbCheckpoint returns the checkpoint at path, or nil when there is
// none or it doesn't parse.
func loadAbsorbCheckpoint(path string) *absorbCheckpoint {
	data, err := os.ReadFile(path) // #nosec G304 -- path is under the KB's output dir
	if err != nil {
		return nil
	}
	var cp absorbCheckpoint
	if json.Unmarshal(data, &cp) != nil {
		return nil
	}
	cp.path = path
	return &cp
}

// matches reports whether the checkpoint belongs to this source and plan.
func (cp *absorbCheckpoint) matches(sha string, planBytes []byte) bool {
	return cp != nil && sha != "" && cp.SHA == sha && cp.PlanSHA == sha256Hex(planBytes)
}

// remaining returns the plan's entities that have no page yet.
func (cp *absorbCheckpoint) remaining(entities []absorbEntity) []absorbEntity {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	out := make([]absorbEntity, 0, len(entities))
	for _, e := range entities {
		if !slices.Contains(cp.Done, e.Label) {
			out = append(out, e)
		}
	}
	return out
}

// markDone records label and saves the checkpoint. Best effort: a failed
// save only costs a redo of that page on the next run.
func (cp *absorbCheckpoint) markDone(label string) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	if slices.Contains(cp.Done, label) {
		return
	}
	cp.Done = append(cp.Done, label)
	data, err := json.Marshal(cp)
	if err != nil {
		return
	}
	if os.MkdirAll(filepath.Dir(cp.path), 0o755) != nil {
		return
	}
	// A unique temp name: a manual `scribe absorb` can race cron on the
	// same article, and neither holds the sync lock.
	tmp, err := os.CreateTemp(filepath.Dir(cp.path), filepath.Base(cp.path)+".*.tmp")
	if err != nil {
		return
	}
	_, werr := tmp.Write(data)
	cerr := tmp.Close()
	if werr != nil || cerr != nil || os.Rename(tmp.Name(), cp.path) != nil {
		_ = os.Remove(tmp.Name())
	}
}

// remove deletes the checkpoint once the absorb has finished.
func (cp *absorbCheckpoint) remove() {
	if cp != nil {
		_ = os.Remove(cp.path)
	}
}
