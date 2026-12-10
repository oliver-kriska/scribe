package main

import (
	"errors"
	"os"
	"strings"
	"testing"
)

// TestAbsorbDenseTwoPass_ResumesAfterBudgetStop: a json-mode absorb stopped
// by the daily budget partway through pass 2 resumes on the next run. Pass 1
// is not run again and only the entities without a page are written.
func TestAbsorbDenseTwoPass_ResumesAfterBudgetStop(t *testing.T) {
	root := stubHarnessKB(t, denseAbsorbYAML)
	rawFile, rawName := writeDenseRaw(t, root, "2026-06-01-resume.md", "MARKER-RESUME")
	plan := planJSON(t, rawFile, "general", entity("Alpha", "a"), entity("Beta", "b"), entity("Gamma", "c"))

	first := &stubJSONLLM{}
	first.Rules = []*stubRule{
		{MatchOp: "absorb-pass1-whole", Reply: plan},
		{MatchOp: "absorb-pass2", MatchPrompt: "- Label: Alpha", Reply: envelopeJSON(t, 1, "Alpha", "wiki/alpha.md", "Alpha body.")},
		{MatchOp: "absorb-pass2", MatchPrompt: "- Label: Beta", Err: ErrDailyBudgetExhausted},
	}
	installStubLLM(t, first)
	if err := (&SyncCmd{Model: "sonnet"}).absorbDenseTwoPass(root, rawFile, rawName); !errors.Is(err, ErrDailyBudgetExhausted) {
		t.Fatalf("first run err = %v, want ErrDailyBudgetExhausted", err)
	}
	cpPath := absorbCheckpointPath(root, rawName)
	cp := loadAbsorbCheckpoint(cpPath)
	if cp == nil || len(cp.Done) != 1 || cp.Done[0] != "Alpha" {
		t.Fatalf("checkpoint after the stop = %+v, want Done=[Alpha]", cp)
	}

	second := &stubJSONLLM{}
	second.Rules = []*stubRule{
		{MatchOp: "absorb-pass1-whole", Err: errors.New("pass 1 must not run on resume")},
		{MatchOp: "absorb-pass2", MatchPrompt: "- Label: Alpha", Err: errors.New("Alpha already has its page")},
		{MatchOp: "absorb-pass2", MatchPrompt: "- Label: Beta", Reply: envelopeJSON(t, 1, "Beta", "wiki/beta.md", "Beta body.")},
		{MatchOp: "absorb-pass2", MatchPrompt: "- Label: Gamma", Reply: envelopeJSON(t, 1, "Gamma", "wiki/gamma.md", "Gamma body.")},
	}
	installStubLLM(t, second)
	if err := (&SyncCmd{Model: "sonnet"}).absorbDenseTwoPass(root, rawFile, rawName); err != nil {
		t.Fatalf("resumed run: %v", err)
	}
	if n := len(second.CallsWithOp("absorb-pass1-whole")); n != 0 {
		t.Errorf("pass1 calls on resume = %d, want 0", n)
	}
	calls := second.CallsWithOp("absorb-pass2")
	if len(calls) != 2 {
		t.Fatalf("pass2 calls on resume = %d, want 2 (Beta, Gamma)", len(calls))
	}
	// The prompt still lists the whole plan, so cross-links to Alpha work.
	if !strings.Contains(calls[0].Prompt, "Alpha") {
		t.Error("resumed prompt lost the full plan")
	}
	if _, err := os.Stat(cpPath); !os.IsNotExist(err) {
		t.Errorf("checkpoint not removed after the absorb finished: %v", err)
	}
}

// TestAbsorbDenseTwoPass_ChangedSourceStartsOver: a checkpoint for other
// content is ignored, and pass 1 runs again.
func TestAbsorbDenseTwoPass_ChangedSourceStartsOver(t *testing.T) {
	root := stubHarnessKB(t, denseAbsorbYAML)
	rawFile, rawName := writeDenseRaw(t, root, "2026-06-01-changed.md", "MARKER-V1")
	plan := planJSON(t, rawFile, "general", entity("Alpha", "a"), entity("Beta", "b"))

	first := &stubJSONLLM{}
	first.Rules = []*stubRule{
		{MatchOp: "absorb-pass1-whole", Reply: plan},
		{MatchOp: "absorb-pass2", MatchPrompt: "- Label: Alpha", Reply: envelopeJSON(t, 1, "Alpha", "wiki/alpha.md", "Alpha body.")},
		{MatchOp: "absorb-pass2", MatchPrompt: "- Label: Beta", Err: ErrDailyBudgetExhausted},
	}
	installStubLLM(t, first)
	_ = (&SyncCmd{Model: "sonnet"}).absorbDenseTwoPass(root, rawFile, rawName)

	writeDenseRaw(t, root, rawName, "MARKER-V2") // the source changed
	second := &stubJSONLLM{}
	second.Rules = []*stubRule{
		{MatchOp: "absorb-pass1-whole", Reply: plan},
		{MatchOp: "absorb-pass2", MatchPrompt: "- Label: Alpha", Reply: envelopeJSON(t, 1, "Alpha", "wiki/alpha.md", "Alpha v2.")},
		{MatchOp: "absorb-pass2", MatchPrompt: "- Label: Beta", Reply: envelopeJSON(t, 1, "Beta", "wiki/beta.md", "Beta body.")},
	}
	installStubLLM(t, second)
	if err := (&SyncCmd{Model: "sonnet"}).absorbDenseTwoPass(root, rawFile, rawName); err != nil {
		t.Fatalf("second run: %v", err)
	}
	if n := len(second.CallsWithOp("absorb-pass1-whole")); n != 1 {
		t.Errorf("pass1 calls = %d, want 1 (changed source must re-plan)", n)
	}
	if n := len(second.CallsWithOp("absorb-pass2")); n != 2 {
		t.Errorf("pass2 calls = %d, want 2", n)
	}
}

// TestAbsorbDenseTwoPass_ResumeWritingNothingFails: a resumed run whose
// remaining entities all write nothing is still a failed absorb, so the
// article is not stamped and its entities are not dropped silently. The
// checkpoint goes, so the next run starts over instead of looping.
func TestAbsorbDenseTwoPass_ResumeWritingNothingFails(t *testing.T) {
	root := stubHarnessKB(t, denseAbsorbYAML)
	rawFile, rawName := writeDenseRaw(t, root, "2026-06-01-resume-empty.md", "MARKER-EMPTY")
	plan := planJSON(t, rawFile, "general", entity("Alpha", "a"), entity("Beta", "b"))
	first := &stubJSONLLM{}
	first.Rules = []*stubRule{
		{MatchOp: "absorb-pass1-whole", Reply: plan},
		{MatchOp: "absorb-pass2", MatchPrompt: "- Label: Alpha", Reply: envelopeJSON(t, 1, "Alpha", "wiki/alpha.md", "Alpha body.")},
		{MatchOp: "absorb-pass2", MatchPrompt: "- Label: Beta", Err: ErrDailyBudgetExhausted},
	}
	installStubLLM(t, first)
	_ = (&SyncCmd{Model: "sonnet"}).absorbDenseTwoPass(root, rawFile, rawName)

	second := &stubJSONLLM{}
	second.Rules = []*stubRule{
		{MatchOp: "absorb-pass2", Reply: "not an envelope"},
	}
	installStubLLM(t, second)
	err := (&SyncCmd{Model: "sonnet"}).absorbDenseTwoPass(root, rawFile, rawName)
	if !errors.Is(err, errAbsorbNothingApplied) {
		t.Fatalf("err = %v, want errAbsorbNothingApplied", err)
	}
	// Dropped, so the next run re-plans instead of retrying the same
	// empty entities forever.
	if loadAbsorbCheckpoint(absorbCheckpointPath(root, rawName)) != nil {
		t.Error("checkpoint must be dropped after a resume that wrote nothing")
	}
}
