package main

import (
	"os"
	"path/filepath"
	"strings"
	"time"
)

// saveRefusedPages keeps the text of pages an envelope tried to create
// over an existing one. The refusal is right (the existing page may be
// curated), but the text used to be gone with it, so nobody could tell
// what was lost. Files land under output/ (gitignored) as .txt, so no KB
// walk or index picks them up as articles.
func saveRefusedPages(root string, refused []WikiAction) {
	if len(refused) == 0 {
		return
	}
	addRunStat("pages_refused_existing", len(refused))
	now := time.Now().UTC()
	rel := filepath.Join("output", "refused-pages", now.Format(time.DateOnly))
	dir := filepath.Join(root, rel)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		logMsg("envelope", "could not save %d refused page(s): %v", len(refused), err)
		return
	}
	saved := 0
	for _, a := range refused {
		name := now.Format("150405") + "-" + strings.ReplaceAll(filepath.ToSlash(a.Path), "/", "__") + ".txt"
		if err := writeFileAtomic(filepath.Join(dir, name), []byte(a.Content), 0o600); err != nil {
			logMsg("envelope", "could not save refused page %s: %v", a.Path, err)
			continue
		}
		saved++
	}
	if saved > 0 {
		logMsg("envelope", "%d page(s) already exist and were left as they are; the new text is in %s", saved, filepath.ToSlash(rel))
	}
}
