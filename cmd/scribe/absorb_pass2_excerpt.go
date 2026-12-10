package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// pass2PlanMaxChars bounds the plan JSON inlined into every json-mode pass-2
// prompt. A large chaptered article can plan hundreds of entities. Past this
// size the prompt gets a compact plan instead (see pass2PlanForPrompt).
const pass2PlanMaxChars = 30000

// pass2ClaimWindow is the size of each extra window pass2RawBodyFor adds
// around a key claim that the main excerpt doesn't contain.
const pass2ClaimWindow = 2000

// pass2RawBodyFor returns the source text to inline into one entity's
// json-mode pass-2 prompt. A body within maxChars is inlined whole.
// Otherwise, inlining the whole article into every entity's call multiplies
// the source by the entity count. On 2026-12-10 two ~800 KB research dumps
// sent 433 pass-2 calls of 300k+ characters each, about $11.6 on a budget
// model. So a larger body is cut down to one excerpt:
//   - the entity's own chapter when pass 1 ran chaptered (SourceChapter
//     indexes chunks, the exact slice pass 1 planned from);
//   - else a window around the first mention of the entity label;
//   - else the head of the article.
//
// Leftover budget goes to windows around key claims the excerpt doesn't
// already contain: mergeChapterPlans folds claims from later chapters into
// the first-seen entity, and the prompt asks for their source wording.
func pass2RawBodyFor(body string, chunks []Chunk, maxChars int, ent absorbEntity) string {
	if maxChars <= 0 || len(body) <= maxChars {
		return body
	}
	var header, excerpt string
	if ent.SourceChapter != nil {
		if i := *ent.SourceChapter; i >= 0 && i < len(chunks) {
			c := chunks[i]
			excerpt = truncateBytes(c.Body, maxChars)
			header = fmt.Sprintf("[… excerpt of a %d-byte source, cut to bound the prompt (absorb.max_single_pass_chars): chapter %d of %d (%q)", len(body), i+1, len(chunks), c.Title)
			if len(excerpt) < len(c.Body) {
				header += ", itself truncated"
			}
			header += " …]"
		}
	}
	if excerpt == "" {
		if at, _, ok := findFold(body, ent.Label); ok {
			start, end := windowAround(body, at, maxChars, maxChars/4)
			excerpt = body[start:end]
			header = fmt.Sprintf("[… excerpt of a %d-byte source, cut to bound the prompt (absorb.max_single_pass_chars): bytes %d–%d, around the first mention of %q …]", len(body), start, end, strings.TrimSpace(ent.Label))
		}
	}
	if excerpt == "" {
		excerpt = truncateBytes(body, maxChars)
		header = fmt.Sprintf("[… excerpt of a %d-byte source, cut to bound the prompt (absorb.max_single_pass_chars): the first %d bytes …]", len(body), len(excerpt))
	}

	var sb strings.Builder
	sb.WriteString(header)
	sb.WriteString("\n\n")
	sb.WriteString(excerpt)
	budget := maxChars - len(excerpt)
	for _, claim := range ent.KeyClaims {
		if budget < pass2ClaimWindow/2 {
			break
		}
		probe := claimProbe(claim)
		if probe == "" {
			continue
		}
		if _, _, inExcerpt := findFold(excerpt, probe); inExcerpt {
			continue
		}
		at, _, ok := findFold(body, probe)
		if !ok {
			continue
		}
		start, end := windowAround(body, at, min(pass2ClaimWindow, budget), pass2ClaimWindow/4)
		fmt.Fprintf(&sb, "\n\n[… bytes %d–%d of the source, around a key claim …]\n\n", start, end)
		sb.WriteString(body[start:end])
		budget -= end - start
	}
	return sb.String()
}

// findFold finds needle in s case-insensitively and returns byte offsets into
// s itself. Lowercasing s first would shift offsets: ToLower changes the
// encoded length of some runes and of invalid UTF-8 bytes.
func findFold(s, needle string) (start, end int, ok bool) {
	needle = strings.TrimSpace(needle)
	if needle == "" {
		return 0, 0, false
	}
	re, err := regexp.Compile("(?i)" + regexp.QuoteMeta(needle))
	if err != nil {
		return 0, 0, false
	}
	loc := re.FindStringIndex(s)
	if loc == nil {
		return 0, 0, false
	}
	return loc[0], loc[1], true
}

// windowAround returns a span of at most size bytes of s that starts lead
// bytes before at, shifted left when it would run past the end, with both
// ends on rune boundaries.
func windowAround(s string, at, size, lead int) (start, end int) {
	start = min(max(at-lead, 0), max(len(s)-size, 0))
	for start > 0 && !utf8.RuneStart(s[start]) {
		start--
	}
	end = start + len(truncateBytes(s[start:], size))
	return start, end
}

// claimProbe is the start of a key claim, used to find its source wording.
// Claims are often paraphrased, so only the first few words are searched.
func claimProbe(claim string) string {
	words := strings.Fields(claim)
	if len(words) < 3 {
		return ""
	}
	return strings.Join(words[:min(len(words), 6)], " ")
}

// pass2PlanForPrompt returns planJSON unchanged when it is small. A larger
// plan is re-rendered without key claims, stepping down until it fits:
// label/type/one-liner, then label/type, then labels only, then as many
// labels as fit with a note saying how many were left out. Every step is
// valid JSON, and the note states the count.
func pass2PlanForPrompt(planJSON string, plan absorbPlan) string {
	if len(planJSON) <= pass2PlanMaxChars {
		return planJSON
	}
	type compactEntity struct {
		Label   string `json:"label"`
		Type    string `json:"type,omitempty"`
		OneLine string `json:"one_line,omitempty"`
	}
	type compactPlan struct {
		Note        string          `json:"note"`
		SourceTitle string          `json:"source_title,omitempty"`
		Domain      string          `json:"domain,omitempty"`
		Entities    []compactEntity `json:"entities"`
	}
	render := func(withType, withOneLine bool, keep int) string {
		cp := compactPlan{SourceTitle: plan.SourceTitle, Domain: plan.Domain}
		cp.Note = fmt.Sprintf("compact plan: %d entities, key claims omitted to bound the prompt", len(plan.Entities))
		if keep < len(plan.Entities) {
			cp.Note = fmt.Sprintf("compact plan: first %d of %d entities listed, key claims omitted to bound the prompt", keep, len(plan.Entities))
		}
		for _, e := range plan.Entities[:keep] {
			ce := compactEntity{Label: e.Label}
			if withType {
				ce.Type = e.Type
			}
			if withOneLine {
				ce.OneLine = e.OneLine
			}
			cp.Entities = append(cp.Entities, ce)
		}
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false) // keep "R&D" literal: models copy labels into [[links]]
		if err := enc.Encode(cp); err != nil {
			return ""
		}
		return strings.TrimSpace(buf.String())
	}
	n := len(plan.Entities)
	for _, step := range []struct{ withType, withOneLine bool }{{true, true}, {true, false}, {false, false}} {
		if s := render(step.withType, step.withOneLine, n); s != "" && len(s) <= pass2PlanMaxChars {
			return s
		}
	}
	// Labels alone still don't fit: binary-search the longest prefix that does.
	lo, hi := 0, n
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if len(render(false, false, mid)) <= pass2PlanMaxChars {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	if s := render(false, false, lo); s != "" {
		return s
	}
	return `{"note":"plan omitted: too large to inline (` + strconv.Itoa(n) + ` entities)","entities":[]}`
}
