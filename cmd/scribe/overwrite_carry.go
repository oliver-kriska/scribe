package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"

	"gopkg.in/yaml.v3"
)

// Pass-2 re-absorb regenerates a page from its source and overwrites it
// whole. Before these guards it kept only `created`. A 2026-11-10 history
// scan of the reference KB found what that cost: ~3.5k related links to
// live articles, retitles that broke every inbound [[link]], and 178
// rewrites that shrank a page by >20% and dropped whole sections (157
// pages, a rolling learnings file among them). carryOnOverwrite runs the
// guards in order on the page about to be written.

const (
	// carrySectionMaxBytes caps how much old body text one overwrite may
	// re-add, so a page that keeps being regenerated can't grow unbounded.
	carrySectionMaxBytes = 8000
	// carrySectionMinShrink is the default gate for carry_sections: on.
	// Sections are carried only when the overwrite shrank the page body by
	// at least this share (issue #160). Real losses cluster on stub
	// rewrites that throw most of a page away; stale and already-merged
	// sections come from rewrites that keep the page's length and rework
	// its content. In a blind 30-section sample from a real KB, 19 of
	// the 20 dropped sections above 0.5 were real losses; 1 of the 10
	// between 0.3 and 0.5 was.
	carrySectionMinShrink = 0.5
	// carrySectionMinBytes skips trivial sections (an empty heading, a
	// one-line stub) that aren't worth resurrecting.
	carrySectionMinBytes = 80
	// carrySectionCovered is the share of a dropped section's word
	// trigrams that must appear in the new body for it to count as merged
	// under another heading rather than lost.
	carrySectionCovered = 0.5
	carriedMarker       = "<!-- scribe:carried "
)

// carriedScalarKeys are frontmatter keys the regenerated page usually
// omits but that other writers own: status and superseded_by (a dream
// supersede must survive re-absorb whole, not as a "superseded" page
// with no pointer to its successor), contributor (provenance), index_tier
// and authority (tier write / lint). Each is restored only when the new
// page lacks it.
var carriedScalarKeys = []string{"status", "superseded_by", "contributor", "index_tier", "authority"}

// Section-carry modes (absorb.carry_sections in scribe.yaml).
const (
	carrySectionsReport = "report" // log what would be re-added; write nothing (default)
	carrySectionsOn     = "on"     // write them when the body shrank past the gate
	carrySectionsAlways = "always" // write them on every overwrite (no gate)
	carrySectionsOff    = "off"
)

var warnCarrySectionsOnce, warnCarryGateOnce sync.Once

// carryGate is absorb.carry_sections_min_shrink resolved: unset (0) means
// carrySectionMinShrink, and anything outside (0, 1] (a negative, NaN, or
// 30 meant as 30%) falls back to it with a one-time warning.
func carryGate(v float64) float64 {
	if v == 0 {
		return carrySectionMinShrink
	}
	if !(v > 0 && v <= 1) {
		warnCarryGateOnce.Do(func() {
			logMsg("envelope", "absorb.carry_sections_min_shrink: %v is not a share in (0, 1]; using %v", v, carrySectionMinShrink)
		})
		return carrySectionMinShrink
	}
	return v
}

// normalizeCarrySections lowercases the mode and maps anything other than
// on/always/off to report, warning once so "On" or "true" doesn't silently
// mean report to someone who thinks they enabled it.
func normalizeCarrySections(v string) string {
	switch m := strings.ToLower(strings.TrimSpace(v)); m {
	case "", carrySectionsReport:
		return carrySectionsReport
	case carrySectionsOn, carrySectionsAlways, carrySectionsOff:
		return m
	default:
		warnCarrySectionsOnce.Do(func() {
			logMsg("envelope", "absorb.carry_sections: %q is not report, on, always or off; using report", v)
		})
		return carrySectionsReport
	}
}

// carryOnOverwrite applies every overwrite guard to envelope action i.
// abs is the page being replaced; content is the model's new page. A
// fresh create (no file at abs) passes through untouched. In a dry run
// every log line says "would".
func carryOnOverwrite(i int, abs, content string, opts ApplyOptions) string {
	existing, err := os.ReadFile(abs)
	if err != nil {
		return content
	}
	who := fmt.Sprintf("action[%d] create %s", i, filepath.Base(abs))
	if opts.DryRun {
		who += " (dry run, would)"
	}
	return carryOverwriteFrom(who, existing, content, opts)
}

// carryOverwriteFrom applies every overwrite guard given the replaced
// page's bytes. It is shared by the envelope path (carryOnOverwrite,
// before the write) and the tools-mode pass-2 post-pass
// (carryToolsModeOverwrites, after the model wrote the file itself). who
// prefixes every log line. Title, related and scalar carry always run;
// section carry follows opts.CarrySections.
func carryOverwriteFrom(who string, existing []byte, content string, opts ApplyOptions) string {
	old, err := parseFrontmatter(existing)
	if err != nil || old == nil {
		return content
	}
	content = carryRelatedOnOverwrite(who, existing, content)
	content = carryTitleOnOverwrite(who, old, content)
	content = carryScalarsOnOverwrite(who, existing, content)
	// Rolling pages (learnings, decisions-log) shed old entries on purpose:
	// rolling compaction moves them to an archive file. Re-adding them would
	// undo the compaction and duplicate the archive.
	mode := normalizeCarrySections(opts.CarrySections)
	if !old.Rolling && mode != carrySectionsOff {
		gate := carryGate(opts.CarryMinShrink)
		shrink := bodyShrink(string(existing), content)
		sc := sectionCarry{
			write:    mode != carrySectionsReport,
			carryNew: mode == carrySectionsAlways || shrink >= gate,
		}
		sc.note = "(body did not shrink"
		if shrink > 0 {
			sc.note = fmt.Sprintf("(body shrank %.0f%%", shrink*100)
		}
		if mode != carrySectionsAlways {
			sc.note += fmt.Sprintf("; carry_sections: on needs %.0f%%", gate*100)
		}
		sc.note += ")"
		carried := carrySectionsOnOverwrite(who, string(existing), content, sc)
		if sc.write {
			content = carried
		}
	}
	return content
}

// bodyShrink is how much of the old page body the new one dropped:
// 1 - len(new)/len(old), over the bodies without frontmatter and without
// sections an earlier overwrite carried (they would make a page that keeps
// getting regenerated look less shrunk each time). 0 when the body grew or
// either side has no readable frontmatter.
func bodyShrink(existing, content string) float64 {
	measure := func(page string) int {
		span, err := frontmatterSpan(page)
		if err != nil {
			return -1
		}
		body := page[span.BodyStart:]
		n := len(strings.TrimSpace(body))
		for _, s := range splitH2Sections(body) {
			if strings.Contains(s.raw, carriedMarker) {
				n -= len(s.raw)
			}
		}
		return max(n, 0)
	}
	oldN, newN := measure(existing), measure(content)
	if oldN <= 0 || newN < 0 || newN >= oldN {
		return 0
	}
	return 1 - float64(newN)/float64(oldN)
}

// carryTitleOnOverwrite keeps the existing title, because [[links]]
// resolve by title and a retitle silently breaks every inbound link
// (link --fix-broken then strips them from the linking pages). The new
// title is kept as an alias, so links written against it resolve too, and
// a body H1 that repeated the new title is renamed with it.
func carryTitleOnOverwrite(who string, old *Frontmatter, content string) string {
	oldTitle := strings.TrimSpace(old.Title)
	fm, err := parseFrontmatter([]byte(content))
	if oldTitle == "" || err != nil || fm == nil {
		return content
	}
	newTitle := strings.TrimSpace(fm.Title)
	// Exact compare: even a separator-only retitle ("Handoff with Ack" →
	// "Handoff-with-Ack") broke inbound links in the reference KB.
	if newTitle == "" || newTitle == oldTitle {
		return content
	}
	content = setFrontmatterScalar(content, "title", yamlScalar(oldTitle))
	aliases := mergeStrings(stringList(old.Aliases), stringList(fm.Aliases), []string{newTitle})
	content = setFrontmatterList(content, "aliases", aliases)
	if span, err := frontmatterSpan(content); err == nil {
		body := content[span.BodyStart:]
		h1 := "# " + newTitle + "\n"
		at := -1
		if strings.HasPrefix(body, h1) {
			at = 0
		} else if j := strings.Index(body, "\n"+h1); j >= 0 {
			at = j + 1 // the real line start, never a "## X" or "### X" suffix
		}
		if at >= 0 {
			content = content[:span.BodyStart] + body[:at] + "# " + oldTitle + "\n" + body[at+len(h1):]
		}
	}
	logMsg("envelope", "%s: kept title %q (new title %q kept as an alias)", who, oldTitle, newTitle)
	return content
}

// carryScalarsOnOverwrite restores carriedScalarKeys the new page omits.
func carryScalarsOnOverwrite(who string, existing []byte, content string) string {
	var oldMap, newMap map[string]any
	if !decodeFrontmatterMap(string(existing), &oldMap) || !decodeFrontmatterMap(content, &newMap) {
		return content
	}
	// superseded_by only makes sense on a page that is still superseded:
	// a rewrite that sets its own status (say, active) drops the pointer.
	finalStatus, _ := newMap["status"].(string)
	if _, has := newMap["status"]; !has {
		finalStatus, _ = oldMap["status"].(string)
	}
	var kept []string
	for _, key := range carriedScalarKeys {
		if _, has := newMap[key]; has {
			continue
		}
		if key == "superseded_by" {
			// Written as a scalar by hand, as a list by relations add /
			// check --fix (["[[X]]"]), or unquoted [[X]], which YAML reads
			// as a nested list. Copy the old lines verbatim so every form
			// survives.
			if !hasRelationTarget(oldMap[key]) || !strings.EqualFold(strings.TrimSpace(finalStatus), "superseded") {
				continue
			}
			if next, ok := copyFrontmatterKey(content, string(existing), key); ok {
				content = next
				kept = append(kept, key)
			}
			continue
		}
		v, ok := oldMap[key].(string)
		if !ok || strings.TrimSpace(v) == "" {
			continue
		}
		content = setFrontmatterScalar(content, key, yamlScalar(v))
		kept = append(kept, key)
	}
	if len(kept) > 0 {
		logMsg("envelope", "%s: kept frontmatter %v the overwrite omitted", who, kept)
	}
	return content
}

// sectionCarry says what carrySectionsOnOverwrite does with what it finds.
type sectionCarry struct {
	// write: the caller writes the result, so carries log "kept";
	// otherwise (report mode) they log "would carry".
	write bool
	// carryNew: sections this overwrite newly dropped pass the gate.
	// Sections an earlier overwrite carried always do: they passed the
	// gate once, and dropping them again would lose them for good.
	carryNew bool
	// note follows each log line (the body-shrink figure).
	note string
}

// carrySectionsOnOverwrite re-adds `## ` sections of the old body that the
// new body drops and does not cover. A section counts as covered, and is
// not re-added, when its heading survives or at least
// carrySectionCovered of its word trigrams appear in the new body (the
// model merged it under another heading). Re-added sections are marked
// with a dated scribe:carried comment and go at the end, before a
// trailing Sources / See Also / References block. Sections carried by an
// earlier overwrite and newly dropped ones each get their own
// carrySectionMaxBytes budget, so old carries can't starve new losses.
// Every carry, every section held back by the gate and every
// skip-for-cap is logged.
func carrySectionsOnOverwrite(who, existing, content string, sc sectionCarry) string {
	oldSpan, err := frontmatterSpan(existing)
	if err != nil {
		return content
	}
	newSpan, err := frontmatterSpan(content)
	if err != nil {
		return content
	}
	newBody := content[newSpan.BodyStart:]
	newHeadings := map[string]bool{}
	for _, s := range splitH2Sections(newBody) {
		newHeadings[linkFoldKey(s.heading)] = true
	}
	newGrams := wordTrigrams(newBody)
	today := time.Now().UTC().Format(time.DateOnly)
	var add strings.Builder
	var carried, capped, held []string
	budget := map[bool]int{} // previously carried? → bytes used
	for _, s := range splitH2Sections(existing[oldSpan.BodyStart:]) {
		text := strings.TrimSpace(s.body)
		if newHeadings[linkFoldKey(s.heading)] || len(text) < carrySectionMinBytes {
			continue
		}
		grams := wordTrigrams(text)
		if len(grams) == 0 || trigramCoverage(grams, newGrams) >= carrySectionCovered {
			continue
		}
		prior := strings.Contains(s.raw, carriedMarker)
		if !prior && !sc.carryNew {
			held = append(held, s.heading)
			continue
		}
		if budget[prior]+len(s.raw) > carrySectionMaxBytes {
			capped = append(capped, s.heading)
			continue
		}
		budget[prior] += len(s.raw)
		block := s.raw
		if !prior {
			block = "## " + s.heading + "\n\n" + carriedMarker + today + " -->\n" + strings.TrimLeft(s.body, "\n")
		}
		add.WriteString("\n" + strings.TrimRight(block, "\n") + "\n")
		carried = append(carried, s.heading)
	}
	verb := "kept"
	if !sc.write {
		verb = "would carry (absorb.carry_sections: report)"
	}
	if len(held) > 0 {
		heldVerb := "left out"
		if !sc.write {
			heldVerb = "would leave out (carry_sections: on)"
		}
		logMsg("envelope", "%s: %s %d dropped section(s) %s: %v", who, heldVerb, len(held), sc.note, held)
	}
	if len(capped) > 0 {
		logMsg("envelope", "%s: %d dropped section(s) over the %d-byte carry cap were not %s: %v", who, len(capped), carrySectionMaxBytes, verb, capped)
	}
	if len(carried) == 0 {
		return content
	}
	logMsg("envelope", "%s: %s %d section(s) the overwrite dropped %s: %v", who, verb, len(carried), sc.note, carried)
	return insertBeforeTrailer(content, add.String())
}

// trailerHeadings are end-of-page blocks carried sections go in front of.
var trailerHeadings = map[string]bool{"sources": true, "see also": true, "references": true, "related": true}

// insertBeforeTrailer inserts block before a run of trailing
// Sources / See Also / References sections, or at the end.
func insertBeforeTrailer(content, block string) string {
	span, err := frontmatterSpan(content)
	if err != nil {
		return strings.TrimRight(content, "\n") + "\n" + block
	}
	body := content[span.BodyStart:]
	secs := splitH2Sections(body)
	cut := len(body)
	for j := len(secs) - 1; j >= 0 && trailerHeadings[linkFoldKey(secs[j].heading)]; j-- {
		cut -= len(secs[j].raw)
	}
	if cut == len(body) {
		return strings.TrimRight(content, "\n") + "\n" + block
	}
	head := strings.TrimRight(body[:cut], "\n") + "\n" + block + "\n"
	return content[:span.BodyStart] + head + body[cut:]
}

// h2Section is one `## ` section: heading text, body (without the heading
// line) and raw text (heading line included).
type h2Section struct {
	heading, body, raw string
}

// splitH2Sections splits a markdown body at `## ` headings outside fenced
// code. Text before the first heading is not a section.
func splitH2Sections(body string) []h2Section {
	var out []h2Section
	var cur *h2Section
	var raw, text strings.Builder
	flush := func() {
		if cur != nil {
			cur.body, cur.raw = text.String(), raw.String()
			out = append(out, *cur)
		}
	}
	inFence := false
	for _, line := range strings.SplitAfter(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			inFence = !inFence
		}
		if !inFence && strings.HasPrefix(line, "## ") {
			flush()
			cur = &h2Section{heading: strings.TrimSpace(strings.TrimPrefix(line, "## "))}
			raw.Reset()
			text.Reset()
			raw.WriteString(line)
			continue
		}
		if cur != nil {
			raw.WriteString(line)
			text.WriteString(line)
		}
	}
	flush()
	return out
}

// wordTrigrams returns the set of lowercase word trigrams in s.
func wordTrigrams(s string) map[string]bool {
	words := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	out := map[string]bool{}
	for j := 0; j+2 < len(words); j++ {
		out[words[j]+" "+words[j+1]+" "+words[j+2]] = true
	}
	return out
}

func trigramCoverage(grams, in map[string]bool) float64 {
	hit := 0
	for g := range grams {
		if in[g] {
			hit++
		}
	}
	return float64(hit) / float64(len(grams))
}

// decodeFrontmatterMap decodes content's frontmatter into a generic map.
func decodeFrontmatterMap(content string, out *map[string]any) bool {
	span, err := frontmatterSpan(content)
	if err != nil {
		return false
	}
	return yaml.Unmarshal([]byte(content[span.YAMLStart:span.YAMLEnd]), out) == nil && *out != nil
}

// yamlScalar renders s as a YAML scalar, quoting only when YAML needs it.
func yamlScalar(s string) string {
	b, err := yaml.Marshal(s)
	if err != nil {
		return relatedYAMLQuote(s)
	}
	return strings.TrimSpace(string(b))
}

// stringList reads a frontmatter list-or-scalar value as strings.
func stringList(v any) []string {
	if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
		return []string{s}
	}
	list, _ := relatedStrings(v)
	return list
}

// mergeStrings concatenates lists, dropping blanks and fold-key duplicates.
func mergeStrings(lists ...[]string) []string {
	var out []string
	seen := map[string]bool{}
	for _, list := range lists {
		for _, s := range list {
			k := linkFoldKey(s)
			if strings.TrimSpace(s) == "" || seen[k] {
				continue
			}
			seen[k] = true
			out = append(out, s)
		}
	}
	return out
}

// setFrontmatterList replaces (or adds) a top-level list key as one flow
// line, dropping any block-list continuation lines of the old value.
func setFrontmatterList(content, key string, values []string) string {
	span, err := frontmatterSpan(content)
	if err != nil {
		return content
	}
	quoted := make([]string, 0, len(values))
	for _, v := range values {
		quoted = append(quoted, relatedYAMLQuote(v))
	}
	line := key + ": [" + strings.Join(quoted, ", ") + "]"
	lines := strings.Split(content[span.YAMLStart:span.YAMLEnd], "\n")
	start, end := frontmatterKeyRegion(lines, key)
	if start < 0 {
		start, end = len(lines), len(lines)
		if start > 0 && lines[start-1] == "" {
			start, end = start-1, start-1
		}
	}
	out := make([]string, 0, len(lines)+1)
	out = append(out, lines[:start]...)
	out = append(out, line)
	out = append(out, lines[end:]...)
	return content[:span.YAMLStart] + strings.Join(out, "\n") + content[span.YAMLEnd:]
}

// copyFrontmatterKey copies key's lines (its line plus any block-list
// continuation) from existing's frontmatter to the end of content's.
// ok=false when either frontmatter is unreadable or existing lacks key.
func copyFrontmatterKey(content, existing, key string) (string, bool) {
	oldSpan, err := frontmatterSpan(existing)
	if err != nil {
		return content, false
	}
	oldLines := strings.Split(existing[oldSpan.YAMLStart:oldSpan.YAMLEnd], "\n")
	ks, ke := frontmatterKeyRegion(oldLines, key)
	if ks < 0 {
		return content, false
	}
	span, err := frontmatterSpan(content)
	if err != nil {
		return content, false
	}
	lines := strings.Split(content[span.YAMLStart:span.YAMLEnd], "\n")
	at := len(lines)
	if at > 0 && lines[at-1] == "" {
		at--
	}
	out := make([]string, 0, len(lines)+ke-ks)
	out = append(out, lines[:at]...)
	out = append(out, oldLines[ks:ke]...)
	out = append(out, lines[at:]...)
	return content[:span.YAMLStart] + strings.Join(out, "\n") + content[span.YAMLEnd:], true
}
