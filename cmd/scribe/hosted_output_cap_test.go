package main

import (
	"path/filepath"
	"testing"
)

// Pass 1 and the dream ask hosted providers for the raised output cap:
// reasoning models used up the default before the reply started.
func TestReasoningHeavyPassesRaiseOutputCap(t *testing.T) {
	root := stubHarnessKB(t, denseAbsorbYAML)
	t.Setenv("SCRIBE_KB", root)
	writeKBFile(t, root, "raw/articles/a.md", "# A\n\nBody.\n")
	stub := &stubLLM{} // blank replies: only the requests matter here
	installStubLLM(t, stub)

	raw := filepath.Join(root, "raw", "articles", "a.md")
	plan := filepath.Join(t.TempDir(), "plan.json")
	cfg := loadConfig(root)
	s := &SyncCmd{}
	_ = s.runPass1Whole(t.Context(), root, raw, plan, cfg.Absorb)
	_ = s.runPass1Chaptered(t.Context(), root, raw, "a.md", []Chunk{{Title: "A", Body: "Body."}}, cfg.Absorb, plan)
	_ = runDreamOrchestrator(t.Context(), root, cfg, "2026-12-22")

	for _, op := range []string{"absorb-pass1-whole", "absorb-pass1-chapter", "dream"} {
		calls := stub.CallsWithOp(op)
		if len(calls) == 0 {
			t.Errorf("%s: no call made", op)
			continue
		}
		if got := calls[0].MaxTokens; got != hostedReasoningMaxOutputTokens {
			t.Errorf("%s: max_tokens = %d, want %d", op, got, hostedReasoningMaxOutputTokens)
		}
	}
}
