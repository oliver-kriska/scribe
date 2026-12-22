package main

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var errBudgetForTest = fmt.Errorf("together/m: %w: used 2001125 / limit 2000000", ErrDailyBudgetExhausted)

func TestStopRecorder(t *testing.T) {
	var s stopRecorder
	if s.record(errors.New("boom")) {
		t.Fatal("an ordinary error must not stop the fan-out")
	}
	if s.stopped() != nil {
		t.Fatal("nothing recorded yet")
	}
	if !s.record(ErrRateLimit) || !errors.Is(s.stopped(), ErrRateLimit) {
		t.Fatalf("rate limit not recorded: %v", s.stopped())
	}
	s.record(errBudgetForTest)
	if !errors.Is(s.stopped(), ErrDailyBudgetExhausted) {
		t.Fatalf("budget stop must win over a rate limit, got %v", s.stopped())
	}
	s.record(ErrRateLimit)
	if !errors.Is(s.stopped(), ErrDailyBudgetExhausted) {
		t.Fatalf("a later rate limit replaced the budget stop: %v", s.stopped())
	}
	if got := stopLabel(errBudgetForTest); got != budgetStopReason {
		t.Errorf("stopLabel(budget) = %q", got)
	}
	if got := stopLabel(ErrRateLimit); got != "rate limited" {
		t.Errorf("stopLabel(rate limit) = %q", got)
	}
}

// TestAbsorbDenseTwoPass_ChapteredBudgetStopPropagates: on 2026-12-10 a
// budget stop in the chapter fan-out was logged per chapter as a plain
// failure, pass 1 merged 0 entities and absorb fell back to single-pass,
// which hit the ceiling again. The stop must end the article instead.
func TestAbsorbDenseTwoPass_ChapteredBudgetStopPropagates(t *testing.T) {
	root := stubHarnessKB(t, chapteredYAML(t, "1"))
	rawFile, rawName := writeChapteredRaw(t, root, "2026-06-01-chbudget.md")

	stub := &stubLLM{}
	stub.Rules = []*stubRule{{MatchOp: "absorb-pass1-chapter", Err: errBudgetForTest}}
	installStubLLM(t, stub)

	err := (&SyncCmd{Model: "sonnet"}).absorbDenseTwoPass(root, rawFile, rawName)
	if !errors.Is(err, ErrDailyBudgetExhausted) {
		t.Fatalf("err = %v, want ErrDailyBudgetExhausted", err)
	}
	if got := len(stub.CallsWithOp("absorb-pass1-chapter")); got != 1 {
		t.Errorf("chapter pass1 calls = %d, want 1 (stop-the-world)", got)
	}
	for _, op := range []string{"absorb-pass1-whole", "absorb-single", "absorb-pass2"} {
		if got := len(stub.CallsWithOp(op)); got != 0 {
			t.Errorf("%s ran %d time(s) after a budget stop", op, got)
		}
	}
}

func TestAbsorbDenseTwoPass_FactsBudgetStopPropagates(t *testing.T) {
	yaml := strings.Replace(chapteredYAML(t, "1"), "chapter_aware: true", "chapter_aware: true\n  atomic_facts: true", 1)
	root := stubHarnessKB(t, yaml)
	rawFile, rawName := writeChapteredRaw(t, root, "2026-06-01-factsbudget.md")

	stub := &stubLLM{}
	stub.Rules = []*stubRule{{MatchOp: "absorb-facts", Err: errBudgetForTest}}
	installStubLLM(t, stub)

	err := (&SyncCmd{Model: "sonnet"}).absorbDenseTwoPass(root, rawFile, rawName)
	if !errors.Is(err, ErrDailyBudgetExhausted) {
		t.Fatalf("err = %v, want ErrDailyBudgetExhausted", err)
	}
	if got := len(stub.CallsWithOp("absorb-facts")); got != 1 {
		t.Errorf("facts calls = %d, want 1 (stop-the-world)", got)
	}
	if got := len(stub.CallsWithOp("absorb-pass1-chapter")); got != 0 {
		t.Errorf("pass 1 ran %d time(s) after the facts pass hit the budget", got)
	}
}

// An account out of credit stops the article like a rate limit, so it stays
// queued instead of being marked absorbed with pages missing. The same run
// checks that absorb.facts_reasoning reaches the facts calls and only them.
func TestAbsorbDenseTwoPass_OutOfCreditStopsAndFactsReasoningIsScoped(t *testing.T) {
	yaml := strings.Replace(chapteredYAML(t, "1"), "chapter_aware: true", "chapter_aware: true\n  atomic_facts: true\n  facts_reasoning: off", 1)
	root := stubHarnessKB(t, yaml)
	rawFile, rawName := writeChapteredRaw(t, root, "2026-06-01-credit.md")

	stub := &stubLLM{DefaultReply: `{"facts":[]}`}
	stub.Rules = []*stubRule{{MatchOp: "absorb-pass1-chapter", Err: fmt.Errorf("together http 402: %w", errOutOfCredit)}}
	installStubLLM(t, stub)

	err := (&SyncCmd{Model: "sonnet"}).absorbDenseTwoPass(root, rawFile, rawName)
	if !errors.Is(err, ErrRateLimit) {
		t.Fatalf("err = %v, want a stop wrapping ErrRateLimit", err)
	}
	facts, pass1 := stub.CallsWithOp("absorb-facts"), stub.CallsWithOp("absorb-pass1-chapter")
	if len(facts) != 3 || len(pass1) != 1 {
		t.Fatalf("calls: facts %d, pass 1 %d; want 3 and 1 (stop-the-world)", len(facts), len(pass1))
	}
	for _, c := range facts {
		if c.Reasoning != "off" {
			t.Errorf("facts reasoning = %q, want off", c.Reasoning)
		}
	}
	if pass1[0].Reasoning != "" {
		t.Errorf("pass 1 reasoning = %q, want unset", pass1[0].Reasoning)
	}
}

// TestContextualizeRawArticles_BudgetStopBreaks: the loop used to log one
// "failed" line per pending article (44 every two hours on 2026-12-10)
// once the budget was spent; it now stops at the first.
func TestContextualizeRawArticles_BudgetStopBreaks(t *testing.T) {
	root := t.TempDir()
	rawDir := filepath.Join(root, "raw", "articles")
	for _, d := range []string{rawDir, filepath.Join(root, "wiki")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range []string{"a.md", "b.md", "c.md"} {
		if err := os.WriteFile(filepath.Join(rawDir, n), []byte("---\ntitle: "+n+"\n---\n\nbody\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	stub := &stubLLM{}
	stub.Rules = []*stubRule{{MatchOp: "contextualize", Err: errBudgetForTest}}
	installStubLLM(t, stub)

	if err := contextualizeRawArticles(root, 0, "haiku", false, false); err != nil {
		t.Fatalf("contextualizeRawArticles: %v", err)
	}
	if n := len(stub.Calls()); n != 1 {
		t.Errorf("LLM called %d times, want 1 (stop at the first budget error)", n)
	}
}

func TestAbsorbBacklogSplitsStrictnessHolds(t *testing.T) {
	root := estimateTestKB(t)
	writeKBFile(t, root, "scribe.yaml", "domains: [acme]\nabsorb:\n  strictness: high\n")
	writeKBFile(t, root, "raw/articles/opted.md", "---\ntitle: A\nabsorb: true\n---\n\nbody\n")
	writeKBFile(t, root, "raw/articles/named.md", "---\ntitle: B\ndomain: acme\n---\n\nbody\n")
	writeKBFile(t, root, "raw/articles/held.md", "---\ntitle: C\n---\n\nbody\n")
	writeKBFile(t, root, "raw/articles/done.md", "---\ntitle: D\n---\n\nbody\n")
	writeKBFile(t, root, "wiki/_absorb_log.json", `{"done.md": {"at": "2026-12-01T00:00:00Z"}}`)

	pending, held := absorbBacklog(root)
	if len(pending) != 2 || held != 1 {
		t.Fatalf("pending = %v, held = %d; want 2 pending (opted, named), 1 held", pending, held)
	}
	if got := unprocessedForAbsorb(root); len(got) != 2 {
		t.Errorf("unprocessedForAbsorb = %v, want the 2 pending only", got)
	}

	writeKBFile(t, root, "scribe.yaml", "domains: [acme]\n")
	if pending, held := absorbBacklog(root); len(pending) != 3 || held != 0 {
		t.Errorf("default strictness: pending = %d, held = %d; want 3, 0", len(pending), held)
	}
}

func TestEstimateUSD(t *testing.T) {
	cfg := &ScribeConfig{}
	cfg.LLM.Pricing = map[string]ModelPrice{
		"together/acme/m1": {Input: 1, Output: 10},
		"bare-model":       {Input: 2, Output: 4},
	}
	cases := []struct {
		name string
		e    tokenEstimate
		want float64
		ok   bool
	}{
		{"hosted exact key", tokenEstimate{InputTokens: 1_000_000, OutputTokens: 100_000, Provider: "together", ModelID: "acme/m1"}, 2, true},
		{"hosted bare model", tokenEstimate{InputTokens: 500_000, OutputTokens: 500_000, Provider: "together", ModelID: "bare-model"}, 3, true},
		{"hosted unpriced", tokenEstimate{InputTokens: 1000, Provider: "together", ModelID: "nope"}, 0, false},
		{"anthropic alias", tokenEstimate{InputTokens: 1_000_000, OutputTokens: 1_000_000, Provider: "anthropic", ModelID: "sonnet"}, 18, true},
		{"anthropic full id, empty provider", tokenEstimate{InputTokens: 1_000_000, ModelID: "claude-haiku-4-5"}, 0.80, true},
		{"ollama is free", tokenEstimate{InputTokens: 9_000_000, Provider: "ollama", ModelID: "qwen3"}, 0, true},
		{"no model", tokenEstimate{InputTokens: 1000}, 0, false},
	}
	for _, c := range cases {
		got, ok := c.e.usd(cfg)
		if ok != c.ok || (ok && fmt.Sprintf("%.4f", got) != fmt.Sprintf("%.4f", c.want)) {
			t.Errorf("%s: usd = %v, %v; want %v, %v", c.name, got, ok, c.want, c.ok)
		}
	}
	total, unpriced := estimateCost(cfg, []tokenEstimate{cases[0].e, cases[2].e, cases[5].e})
	if total != 2 || unpriced != 1 {
		t.Errorf("estimateCost = %v, %d; want 2, 1", total, unpriced)
	}
}

func TestPrintEstimateShowsDollars(t *testing.T) {
	cfg := &ScribeConfig{}
	cfg.LLM.Pricing = map[string]ModelPrice{"together/acme/m1": {Input: 1, Output: 10}}
	out := captureLintStdout(t, func() {
		printEstimate(cfg, []tokenEstimate{
			{InputTokens: 1_000_000, OutputTokens: 100_000, Model: "together/acme/m1", Note: "a", Provider: "together", ModelID: "acme/m1"},
			{InputTokens: 1000, Model: "together/x", Note: "b", Provider: "together", ModelID: "x"},
		})
	})
	for _, want := range []string{"$2.00", "—", "1 row(s) have no known rate", "llm.pricing"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "claude.com/pricing") {
		t.Errorf("still points at an external price list:\n%s", out)
	}
}

func TestPrintCostHeadroom(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	root := estimateTestKB(t)
	resetBudgetCacheForTest()
	t.Cleanup(resetBudgetCacheForTest)
	writeCostRows(t, root, `{"op":"absorb-pass2","ok":true,"provider":"together","model":"together/acme/m1","output_tokens":10,"cost_usd":1.5}`)

	cfg := loadConfig(root)
	cfg.LLM.Pricing = map[string]ModelPrice{"together/acme/m1": {Input: 1, Output: 10}}
	ests := []tokenEstimate{{InputTokens: 1_000_000, Provider: "together", ModelID: "acme/m1"}}

	if out := captureLintStdout(t, func() { printCostHeadroom(root, cfg, ests) }); out != "" {
		t.Errorf("no cost ceiling should print nothing, got:\n%s", out)
	}

	cfg.Sync.DailyCostCeilingUSD = 2
	out := captureLintStdout(t, func() { printCostHeadroom(root, cfg, ests) })
	if !strings.Contains(out, "$1.50 spent of $2.00 today, $0.50 left; this run ≈ $1.00") {
		t.Errorf("headroom line:\n%s", out)
	}
	if !strings.Contains(out, "cost ceiling would stop this run") {
		t.Errorf("missing over-ceiling warning:\n%s", out)
	}
}

func TestEstimateAbsorbSizing(t *testing.T) {
	root := estimateTestKB(t)
	cfg := loadConfig(root)
	cfg.Absorb.MaxSinglePassChars = 4000 // 1,000 tokens per call
	cfg.Absorb.SinglePassModel, cfg.Absorb.Pass2Model = "", ""
	cfg.Absorb.SinglePassProvider, cfg.Absorb.Pass2Provider = "anthropic", "anthropic"
	cfg.Absorb.Pass2Mode = "json"

	big := "---\ntitle: Big\ndensity: dense\n---\n\n" + strings.Repeat("x", 40_000)
	writeKBFile(t, root, "raw/articles/big.md", big)
	writeKBFile(t, root, "raw/articles/small.md", "---\ntitle: S\ndensity: standard\n---\n\n"+strings.Repeat("y", 40_000))
	// An earlier, stopped run left a 3-entity plan for big.md.
	plan := `{"entities":[{"label":"A"},{"label":"B"},{"label":"C"}]}`
	writeKBFile(t, root, "output/absorb-plans/big.json", plan)
	planTok := (len(plan) + 3) / 4

	rows := map[string]tokenEstimate{}
	for _, e := range estimateAbsorb(root, cfg, unprocessedForAbsorb(root), "opus") {
		rows[e.Note] = e
	}
	single, ok := rows["1 brief/standard source(s)"]
	if !ok {
		t.Fatalf("no single-pass row: %+v", rows)
	}
	if single.InputTokens != 1000+estSingleOverhead {
		t.Errorf("single-pass input = %d, want the 1,000-token cap + overhead", single.InputTokens)
	}
	if single.ModelID != "opus" || !strings.Contains(single.Model, "opus") {
		t.Errorf("single-pass ignored the --model fallback: %+v", single)
	}
	p2, ok := rows["1 dense source(s) × 3 pages"]
	if !ok {
		t.Fatalf("pass-2 row did not use the plan's 3 entities: %+v", rows)
	}
	if want := 3 * (1000 + planTok + estPass2Overhead); p2.InputTokens != want {
		t.Errorf("pass-2 input = %d, want %d (capped slice + plan per entity)", p2.InputTokens, want)
	}
	if p2.ModelID != "opus" {
		t.Errorf("pass 2 ignored the --model fallback: %+v", p2)
	}
	if p1 := rows["1 dense source(s) × plan"]; p1.InputTokens != 1000 {
		t.Errorf("whole-article pass 1 input = %d, want the 1,000-token cap", p1.InputTokens)
	}

	// Tools-mode pass 2 reads the raw file itself: no cap.
	cfg.Absorb.Pass2Mode = "tools"
	for _, e := range estimateAbsorb(root, cfg, unprocessedForAbsorb(root), "opus") {
		if e.Note == "1 dense source(s) × 3 pages" && e.InputTokens <= 3*(1000+planTok+estPass2Overhead) {
			t.Errorf("tools-mode pass 2 was capped: %d", e.InputTokens)
		}
	}

	// A matching resume checkpoint: only the undone entities, no pass 1.
	cfg.Absorb.Pass2Mode = "json"
	_, sha := absorbContentSHAs(filepath.Join(root, "raw", "articles", "big.md"))
	cp := fmt.Sprintf(`{"sha":%q,"plan_sha":%q,"done":["A","B"]}`, sha, sha256Hex([]byte(plan)))
	writeKBFile(t, root, "output/absorb-progress/big.json", cp)
	rows = map[string]tokenEstimate{}
	for _, e := range estimateAbsorb(root, cfg, unprocessedForAbsorb(root), "opus") {
		rows[e.Note] = e
	}
	if _, ok := rows["1 dense source(s) × 1 pages"]; !ok {
		t.Errorf("resume should count only the 1 undone entity: %+v", rows)
	}
	if p1 := rows["1 dense source(s) × plan"]; p1.InputTokens != 0 || p1.OutputTokens != 0 {
		t.Errorf("a resumed article skips pass 1, got %+v", p1)
	}
}

func TestEstimateAbsorbPlanCap(t *testing.T) {
	root := estimateTestKB(t)
	cfg := loadConfig(root)
	cfg.Absorb.Pass2Mode = "json"
	writeKBFile(t, root, "raw/articles/d.md", "---\ntitle: D\ndensity: dense\n---\n\nbody\n")
	var b strings.Builder
	b.WriteString(`{"entities":[`)
	for i := range 400 {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"label":"E%d","key_claims":["%s"]}`, i, strings.Repeat("c", 200))
	}
	b.WriteString("]}")
	writeKBFile(t, root, "output/absorb-plans/d.json", b.String())
	for _, e := range estimateAbsorb(root, cfg, unprocessedForAbsorb(root), "sonnet") {
		if e.Note == "1 dense source(s) × 400 pages" {
			if perCall := e.InputTokens / 400; perCall > pass2PlanMaxChars/4+estPass2Overhead+100 {
				t.Errorf("per-call input %d: plan term not capped at the compact-plan size", perCall)
			}
			return
		}
	}
	t.Fatal("no 400-page pass-2 row")
}

func TestEstimateAbsorbFactsRow(t *testing.T) {
	root := stubHarnessKB(t, strings.Replace(chapteredYAML(t, "1"), "chapter_aware: true", "chapter_aware: true\n  atomic_facts: true", 1))
	rawFile, _ := writeChapteredRaw(t, root, "2026-06-01-est.md")
	cfg := loadConfig(root)
	var facts, p1 *tokenEstimate
	for _, e := range estimateAbsorb(root, cfg, []string{rawFile}, "sonnet") {
		switch e.Note {
		case "1 dense source(s) × facts":
			facts = &e
		case "1 dense source(s) × plan":
			p1 = &e
		}
	}
	if facts == nil || p1 == nil {
		t.Fatal("missing facts or pass-1 row")
	}
	if facts.OutputTokens != 3*estFactsOutPerCall || p1.OutputTokens != 3*estPlanOutPerCall {
		t.Errorf("want one call per chapter (3): facts out %d, plan out %d", facts.OutputTokens, p1.OutputTokens)
	}
	if want := cmp.Or(cfg.Absorb.FactsModel, cfg.Absorb.Pass1Model); facts.ModelID != want {
		t.Errorf("facts row model = %q, want %q", facts.ModelID, want)
	}
	cfg.Absorb.FactsModel, cfg.Absorb.Pass1Model = "", "haiku-pass1"
	for _, e := range estimateAbsorb(root, cfg, []string{rawFile}, "sonnet") {
		if e.Note == "1 dense source(s) × facts" && e.ModelID != "haiku-pass1" {
			t.Errorf("facts with no facts_model priced as %q, want the pass-1 model", e.ModelID)
		}
	}
}
