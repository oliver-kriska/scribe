package main

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
)

// extract_known_pages.go shows a project extraction which pages the KB
// already has. Without it the model wrote every page as new: a repeat of
// an existing path was refused (205 pages in three weeks on the reference
// KB, 84 of them project overviews), and a repeat under a fresh slug
// landed as a duplicate (seven pages on one macOS signing fact).

const (
	// knownPagesShare is the part of extract.max_total_chars (1/N) set
	// aside for the block, so showing pages never grows the prompt.
	knownPagesShare = 4
	// knownPagesMinCoverage is how much of a page's title (weighted by how
	// rare each word is) must occur in the gathered text to list the page.
	knownPagesMinCoverage = 0.5
	// knownPagesOwnBoost ranks pages written from this project first.
	knownPagesOwnBoost = 1.5
)

type knownPage struct {
	rel, title string
	own        bool
	tokens     []string
	score      float64
}

// projectOverviewPath is where a project's overview lives (the extract
// prompt names the same path).
func projectOverviewPath(pname string) string {
	return "projects/" + strings.ToLower(pname) + "/overview.md"
}

// knownPagesBlock lists the existing pages closest to subject (the text
// the model is about to extract from), then the project's own overview.
// Purely lexical: it adds no LLM or embedding call to a sync.
func knownPagesBlock(root string, entry *ProjectEntry, pname, subject string, maxChars int) string {
	overview := projectOverviewPath(pname)
	overviewText := ""
	if data, err := readRegularFile(filepath.Join(root, filepath.FromSlash(overview))); err == nil {
		text := bodyAfterFrontmatter(string(data))
		if limit := maxChars / 2; len(text) > limit {
			text = truncateBytes(text, limit/2) + "\n…(truncated)…\n" + tailBytes(text, limit/2)
		}
		overviewText = fmt.Sprintf("### EXISTING OVERVIEW: %s\n\n%s\n\n", overview, text)
	}

	const header = "### EXISTING PAGES\n\n"
	var list strings.Builder
	left := maxChars - len(overviewText) - len(header) - 1
	for _, p := range rankKnownPages(collectKnownPages(root, entry.Path), subject) {
		if p.rel == overview {
			continue
		}
		line := "- `" + p.rel + "`: " + p.title + "\n"
		if len(line) > left {
			break
		}
		list.WriteString(line)
		left -= len(line)
	}
	if list.Len() == 0 {
		return overviewText
	}
	return header + list.String() + "\n" + overviewText
}

// collectKnownPages reads the title of every live article. Session notes,
// rolling memory and superseded pages are no target for an extraction.
func collectKnownPages(root, projectPath string) []knownPage {
	var pages []knownPage
	_ = walkArticles(root, func(path string, content []byte) error {
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return nil //nolint:nilerr // outside root: skip
		}
		rel = filepath.ToSlash(rel)
		if strings.HasPrefix(rel, "sessions/") {
			return nil
		}
		fm, err := parseFrontmatter(content)
		if err != nil || fm == nil || fm.Title == "" || fm.Rolling || isSuperseded(fm) {
			return nil //nolint:nilerr // unparseable article: skip it, keep walking
		}
		own := false
		if span, err := frontmatterSpan(string(content)); err == nil && projectPath != "" {
			own = strings.Contains(string(content[span.YAMLStart:span.YAMLEnd]), projectPath+string(os.PathSeparator))
		}
		title := strings.Join(strings.Fields(fm.Title), " ")
		slug := strings.TrimSuffix(filepath.Base(rel), ".md")
		pages = append(pages, knownPage{rel: rel, title: title, own: own, tokens: titleWords(title + " " + slug)})
		return nil
	})
	return pages
}

// rankKnownPages keeps the pages whose title words occur in subject, best
// match first. A word counts by its rarity across titles, so "scribe" or
// "macos" alone never outranks a page that shares the actual topic.
func rankKnownPages(pages []knownPage, subject string) []knownPage {
	inSubject := map[string]bool{}
	for _, w := range titleWords(subject) {
		inSubject[w] = true
	}
	df := map[string]int{}
	for _, p := range pages {
		for _, w := range p.tokens {
			df[w]++
		}
	}
	var kept []knownPage
	for _, p := range pages {
		var matched, total float64
		for _, w := range p.tokens {
			idf := math.Log(1 + float64(len(pages))/float64(df[w]))
			total += idf
			if inSubject[w] {
				matched += idf
			}
		}
		if total == 0 || matched/total < knownPagesMinCoverage {
			continue
		}
		p.score = matched * matched / total
		if p.own {
			p.score *= knownPagesOwnBoost
		}
		kept = append(kept, p)
	}
	sort.SliceStable(kept, func(i, j int) bool {
		if kept[i].score != kept[j].score {
			return kept[i].score > kept[j].score
		}
		return kept[i].rel < kept[j].rel
	})
	return kept
}

// titleWords returns the distinct lowercase words of s, three letters or
// longer, in order of first use.
func titleWords(s string) []string {
	seen := map[string]bool{}
	var out []string
	for _, w := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		if len(w) < 3 || seen[w] {
			continue
		}
		seen[w] = true
		out = append(out, w)
	}
	return out
}
