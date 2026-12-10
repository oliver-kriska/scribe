package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestPass2RawBodyFor(t *testing.T) {
	small := "short body"
	if got := pass2RawBodyFor(small, nil, 100, absorbEntity{Label: "x"}); got != small {
		t.Errorf("small body changed: %q", got)
	}
	if got := pass2RawBodyFor(strings.Repeat("a", 500), nil, 0, absorbEntity{}); len(got) != 500 {
		t.Errorf("maxChars 0 must not cut, got %d", len(got))
	}

	big := strings.Repeat("filler. ", 5000) + "The Widget Ledger records grants. " + strings.Repeat("tail. ", 5000)
	chunks := []Chunk{{Title: "One", Body: "chapter one body"}, {Title: "Two", Body: "chapter two body " + strings.Repeat("z", 3000)}}

	idx := 1
	got := pass2RawBodyFor(big, chunks, 1000, absorbEntity{Label: "Widget Ledger", SourceChapter: &idx})
	if !strings.Contains(got, "chapter 2 of 2") || !strings.Contains(got, "chapter two body") || strings.Contains(got, "chapter one body") {
		t.Errorf("chapter excerpt wrong: %.200q", got)
	}
	if len(got) > 1300 {
		t.Errorf("chapter excerpt not bounded: %d bytes", len(got))
	}

	got = pass2RawBodyFor(big, nil, 1000, absorbEntity{Label: "widget ledger"})
	if !strings.Contains(got, "The Widget Ledger records grants.") || len(got) > 1300 {
		t.Errorf("label window wrong (%d bytes): %.200q", len(got), got)
	}

	bad := 9
	got = pass2RawBodyFor(big, chunks, 1000, absorbEntity{Label: "absent label", SourceChapter: &bad})
	if !strings.Contains(got, "the first 1000 bytes") || !strings.Contains(got, "filler.") {
		t.Errorf("head fallback wrong: %.200q", got)
	}

	// SourceChapter set but no chunks (pass 1 fell back to whole-article).
	got = pass2RawBodyFor(big, nil, 1000, absorbEntity{Label: "Widget Ledger", SourceChapter: &idx})
	if !strings.Contains(got, "The Widget Ledger records grants.") {
		t.Errorf("nil chunks must fall back to the label window: %.200q", got)
	}
}

func TestPass2RawBodyForClaimWindows(t *testing.T) {
	big := strings.Repeat("filler. ", 3000) + "Grants expire after ninety days unless renewed by the owner. " + strings.Repeat("tail. ", 3000)
	idx := 0
	chunks := []Chunk{{Title: "One", Body: "short first chapter about the ledger"}}
	ent := absorbEntity{Label: "Ledger", SourceChapter: &idx, KeyClaims: []string{"Grants expire after ninety days unless renewed", "two words"}}
	got := pass2RawBodyFor(big, chunks, 8000, ent)
	if !strings.Contains(got, "short first chapter") || !strings.Contains(got, "around a key claim") || !strings.Contains(got, "Grants expire after ninety days unless renewed by the owner.") {
		t.Errorf("claim window missing: %.300q", got)
	}
	if len(got) > 8000+400 {
		t.Errorf("claim windows exceed the budget: %d bytes", len(got))
	}
}

func TestFindFoldOffsetsOnOriginal(t *testing.T) {
	// Invalid UTF-8 bytes and length-changing runes before the match would
	// shift offsets if the search ran on a lowercased copy.
	body := strings.Repeat("\xff", 3000) + strings.Repeat("Ⱥ", 500) + "xx Widget Ledger yy"
	start, end, ok := findFold(body, "widget ledger")
	if !ok || body[start:end] != "Widget Ledger" {
		t.Fatalf("findFold offsets wrong: ok=%v %q", ok, body[start:end])
	}
	got := pass2RawBodyFor(body+strings.Repeat("t", 5000), nil, 1000, absorbEntity{Label: "WIDGET LEDGER"})
	if !strings.Contains(got, "Widget Ledger") {
		t.Errorf("label window misses the label: %.200q", got)
	}
}

func TestWindowAroundUsesFullBudgetAtEnd(t *testing.T) {
	s := strings.Repeat("a", 10000)
	start, end := windowAround(s, 9990, 1000, 250)
	if end-start != 1000 || end != len(s) {
		t.Errorf("window near the end = [%d,%d), want the last 1000 bytes", start, end)
	}
}

func TestPass2PlanForPrompt(t *testing.T) {
	small := `{"entities":[]}`
	if got := pass2PlanForPrompt(small, absorbPlan{}); got != small {
		t.Errorf("small plan changed: %q", got)
	}
	for _, n := range []int{600, 5000} {
		plan := absorbPlan{SourceTitle: "Big", Domain: "general"}
		for range n {
			plan.Entities = append(plan.Entities, absorbEntity{Label: "R&D Entity Label", Type: "concept", OneLine: strings.Repeat("one line ", 8), KeyClaims: []string{"claim"}})
		}
		got := pass2PlanForPrompt(strings.Repeat("x", pass2PlanMaxChars+1), plan)
		if len(got) > pass2PlanMaxChars {
			t.Fatalf("n=%d: compact plan is %d bytes", n, len(got))
		}
		var parsed struct {
			Note     string            `json:"note"`
			Entities []json.RawMessage `json:"entities"`
		}
		if err := json.Unmarshal([]byte(got), &parsed); err != nil {
			t.Fatalf("n=%d: compact plan is not valid JSON: %v", n, err)
		}
		if strings.Contains(got, "key_claims") || strings.Contains(got, "\\"+"u0026") || !strings.Contains(got, "R&D") {
			t.Errorf("n=%d: compact plan content wrong: %.200q", n, got)
		}
		if len(parsed.Entities) < n && !strings.Contains(parsed.Note, "of 5000 entities") {
			t.Errorf("n=%d: %d entities listed without saying so: %q", n, len(parsed.Entities), parsed.Note)
		}
	}
}

// TestBuildPass2PromptBoundsLargeSource guards the 2026-12-10 regression:
// every entity's json-mode prompt inlined the whole 800 KB source.
func TestBuildPass2PromptBoundsLargeSource(t *testing.T) {
	body := strings.Repeat("filler text. ", 70000) // ~900 KB
	idx := 0
	run := pass2Run{
		jsonMode:    true,
		rawBody:     body,
		planJSON:    `{"entities":[]}`,
		maxRawChars: 60000,
		rawChunks:   []Chunk{{Title: "One", Body: strings.Repeat("chapter text. ", 1000)}},
	}
	s := &SyncCmd{}
	for _, ent := range []absorbEntity{{Label: "Chaptered", SourceChapter: &idx}, {Label: "filler"}, {Label: "absent"}} {
		prompt, err := s.buildPass2Prompt(run, ent)
		if err != nil {
			t.Fatal(err)
		}
		if len(prompt) > 60000+20000 {
			t.Errorf("%s: prompt is %d bytes, want about the 60000 cap plus the template", ent.Label, len(prompt))
		}
	}
}
