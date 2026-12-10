package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// tokenEstimate is a rough approximation expressed in tokens. Prices drift
// too fast to be useful; token counts are stable and what engineers reason
// about. ~4 chars ≈ 1 token for English prose is the industry heuristic.
type tokenEstimate struct {
	InputTokens  int
	OutputTokens int
	Model        string // "haiku", "sonnet", "ollama:<model>", or "local"
	Note         string // free-form "3 sources × contextualize" etc.
	// Provider and ModelID say which rates price the row (usd). Empty
	// Provider means anthropic, the default route.
	Provider string
	ModelID  string
}

// usd prices the row: llm.pricing for a hosted model (exact
// provider/model key first, then the bare model, as the ledger does),
// Anthropic's list rates for the claude aliases, zero for local Ollama.
// ok is false when no rate is known, so the caller can say so instead
// of showing $0.
func (e tokenEstimate) usd(cfg *ScribeConfig) (float64, bool) {
	provider := strings.ToLower(strings.TrimSpace(e.Provider))
	if provider == "ollama" || strings.Contains(e.Model, "(local, free)") {
		return 0, true
	}
	if e.ModelID == "" {
		return 0, false
	}
	var in, out float64
	switch {
	case isHostedProvider(provider):
		if cfg == nil {
			return 0, false
		}
		mp := lookupModelPrice(cfg.LLM.Pricing, provider, e.ModelID)
		if mp == nil {
			return 0, false
		}
		in, out = mp.Input, mp.Output
	case provider == "" || provider == "anthropic":
		rate, ok := anthropicAliasRate(e.ModelID)
		if !ok {
			return 0, false
		}
		in, out = rate[0], rate[1]
	default:
		return 0, false
	}
	return (float64(e.InputTokens)*in + float64(e.OutputTokens)*out) / 1_000_000, true
}

// anthropicAliasRate maps a claude alias or full id ("sonnet",
// "claude-sonnet-4-5") to modelRateUSDPerMillion.
func anthropicAliasRate(model string) ([2]float64, bool) {
	m := strings.ToLower(model)
	for _, alias := range []string{"haiku", "sonnet", "opus"} {
		if strings.Contains(m, alias) {
			return modelRateUSDPerMillion[alias], true
		}
	}
	return [2]float64{}, false
}

// estimateCost sums the metered rows' dollars; unpriced counts metered
// rows with no known rate (their dollars are missing from usd).
func estimateCost(cfg *ScribeConfig, estimates []tokenEstimate) (usd float64, unpriced int) {
	for _, e := range estimates {
		v, ok := e.usd(cfg)
		if !ok {
			unpriced++
			continue
		}
		usd += v
	}
	return usd, unpriced
}

// humanTokens formats a token count like "1.2K" or "34K" for readability.
func humanTokens(n int) string {
	if n < 1000 {
		return strconv.Itoa(n)
	}
	if n < 1_000_000 {
		return fmt.Sprintf("%.1fK", float64(n)/1000)
	}
	return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
}

// estimateSync walks what a non-dry-run sync would do given the current KB
// state + config, and returns per-phase token estimates. Values come from
// actually reading the queue contents (inbox sizes, unabsorbed raw files,
// uncontextualized raw files) — not fabricated.
//
// Output tokens are rough per-class medians, not per-source fits:
//
//	contextualize:  input ≈ clipped raw body (≤20KB) → ~5K tok; output ≈ 100 tok paragraph.
//	absorb-single:  input ≈ full raw body + wiki context ≈ 2x body size; output ≈ 1–5K tok wiki page.
//	absorb-pass1:   input ≈ full raw body; output ≈ 500 tok JSON plan.
//	absorb-pass2:   per entity: input ≈ raw + plan ≈ 6K tok; output ≈ 1.5K tok wiki page.
//	For dense sources we assume 6 entities — median for our sample.
func estimateSync(root string, cfg *ScribeConfig, fallbackModel string) []tokenEstimate {
	var out []tokenEstimate

	// --- contextualize queue ---
	ctxQ := unprocessedForContextualize(root)
	if cfg.Absorb.Contextualize.Enabled != nil && *cfg.Absorb.Contextualize.Enabled && len(ctxQ) > 0 {
		limit := cfg.Absorb.Contextualize.MaxPerRun
		if limit > 0 && len(ctxQ) > limit {
			ctxQ = ctxQ[:limit]
		}
		var inTok int
		for _, p := range ctxQ {
			info, err := os.Stat(p)
			if err != nil {
				continue
			}
			// Clip to the contextualize truncation limit.
			size := min(int(info.Size()), maxRawArticleBytesForContextualize)
			inTok += (size + 3) / 4
		}
		outTok := 100 * len(ctxQ) // ~100-token paragraph per doc
		provider := cfg.Absorb.Contextualize.Provider
		out = append(out, tokenEstimate{
			InputTokens:  inTok,
			OutputTokens: outTok,
			Model:        providerModelLabel(provider, cfg.Absorb.Contextualize.Model),
			Note:         fmt.Sprintf("%d source(s) × contextualize", len(ctxQ)),
			Provider:     provider,
			ModelID:      cfg.Absorb.Contextualize.Model,
		})
	}

	// --- absorb queue ---
	absorbQ := unprocessedForAbsorb(root)
	maxAbsorb := cfg.Absorb.MaxPerRun
	if maxAbsorb > 0 && len(absorbQ) > maxAbsorb {
		absorbQ = absorbQ[:maxAbsorb]
	}
	if len(absorbQ) > 0 {
		out = append(out, estimateAbsorb(root, cfg, absorbQ, cmp.Or(fallbackModel, "sonnet"))...)
	}

	return out
}

// Per-call shape of the absorb passes, for estimateAbsorb.
const (
	estDefaultEntities = 6    // pages per dense article when no plan exists yet
	estPass2Overhead   = 1000 // pass 2: wiki context and prompt around the source slice
	estPass2PageOut    = 1500 // one wiki page
	estPlanOutPerCall  = 500  // pass 1: plan JSON per call
	estFactsOutPerCall = 1000 // facts JSON per chapter
	estSingleOverhead  = 3000 // single-pass: wiki dedupe context
	estSingleOut       = 2500
)

// estimateAbsorb sizes the absorb queue the way the passes bound their
// calls: single-pass, whole-article pass 1 and json-mode pass 2 inline at
// most absorb.max_single_pass_chars of the source (pass 2 gets its
// entity's slice of a larger source, and a plan over pass2PlanMaxChars in
// compact form); tools-mode pass 2 reads the raw file itself, so it isn't
// capped. Pass 2 makes one call per entity, and a chaptered article one
// facts and one pass-1 call per chapter. The entity count comes from the
// article's existing plan when an earlier run left one, else
// estDefaultEntities; with a matching resume checkpoint only the entities
// without a page count, and pass 1 and facts are skipped as in the run.
// fallbackModel is what the run uses when no per-op model is set
// (sync --model).
func estimateAbsorb(root string, cfg *ScribeConfig, queue []string, fallbackModel string) []tokenEstimate {
	capTok := 0
	if c := cfg.Absorb.MaxSinglePassChars; c > 0 {
		capTok = (c + 3) / 4
	}
	capped := func(tok int) int {
		if capTok > 0 {
			return min(tok, capTok)
		}
		return tok
	}
	jsonMode := strings.EqualFold(cfg.Absorb.Pass2Mode, "json")
	var single, facts, p1, p2 tokenEstimate
	singleN, denseN, factsN, pages := 0, 0, 0, 0
	for _, p := range queue {
		info, err := os.Stat(p)
		if err != nil {
			continue
		}
		bodyTok := (int(info.Size()) + 3) / 4
		if readRawDensity(p) != "dense" {
			singleN++
			single.InputTokens += capped(bodyTok) + estSingleOverhead
			single.OutputTokens += estSingleOut
			continue
		}
		denseN++
		name := filepath.Base(p)
		entities, planTok, resumed := estDefaultEntities, 0, false
		planPath := filepath.Join(root, "output", "absorb-plans", strings.TrimSuffix(name, ".md")+".json")
		if data, err := os.ReadFile(planPath); err == nil {
			var plan absorbPlan
			if json.Unmarshal(data, &plan) == nil && len(plan.Entities) > 0 {
				// A plan over pass2PlanMaxChars goes out in compact form.
				entities, planTok = len(plan.Entities), (min(len(data), pass2PlanMaxChars)+3)/4
				// A matching checkpoint resumes: no pass 1 or facts, and
				// only the entities without a page run (absorb_resume.go).
				if jsonMode {
					_, sha := absorbContentSHAs(p)
					if cp := loadAbsorbCheckpoint(absorbCheckpointPath(root, name)); cp.matches(sha, data) {
						entities, resumed = len(cp.remaining(plan.Entities)), true
					}
				}
			}
		}
		if !resumed {
			calls := 1 // whole-article pass 1 inlines at most max_single_pass_chars
			p1In := capped(bodyTok)
			if chaptered, chunks, _ := shouldAbsorbChaptered(p, cfg.Absorb); chaptered {
				calls, p1In = len(chunks), bodyTok // one call per chapter, together the whole body
				if shouldRunFactsPass(cfg.Absorb) {
					factsN++
					facts.InputTokens += bodyTok
					facts.OutputTokens += calls * estFactsOutPerCall
				}
			}
			p1.InputTokens += p1In
			p1.OutputTokens += calls * estPlanOutPerCall
		}
		// Tools-mode pass 2 reads the raw file itself, uncapped.
		srcTok := bodyTok
		if jsonMode {
			srcTok = capped(bodyTok)
		}
		pages += entities
		p2.InputTokens += entities * (srcTok + planTok + estPass2Overhead)
		p2.OutputTokens += entities * estPass2PageOut
	}

	var out []tokenEstimate
	row := func(e tokenEstimate, provider, model, pass, note string) {
		model = cmp.Or(model, fallbackModel)
		e.Model = providerModelLabel(provider, model) + " (" + pass + ")"
		e.Note, e.Provider, e.ModelID = note, provider, model
		out = append(out, e)
	}
	if singleN > 0 {
		row(single, cfg.Absorb.SinglePassProvider, cfg.Absorb.SinglePassModel, "single-pass",
			fmt.Sprintf("%d brief/standard source(s)", singleN))
	}
	if factsN > 0 {
		// The facts pass falls back to the pass-1 model, not sync --model.
		row(facts, cfg.Absorb.FactsProvider, cmp.Or(cfg.Absorb.FactsModel, cfg.Absorb.Pass1Model), "facts",
			fmt.Sprintf("%d dense source(s) × facts", factsN))
	}
	if denseN > 0 {
		// pass 1 and pass 2 can run on different providers at different rates.
		row(p1, cfg.Absorb.Pass1Provider, cfg.Absorb.Pass1Model, "pass 1",
			fmt.Sprintf("%d dense source(s) × plan", denseN))
		row(p2, cfg.Absorb.Pass2Provider, cfg.Absorb.Pass2Model, "pass 2",
			fmt.Sprintf("%d dense source(s) × %d pages", denseN, pages))
	}
	return out
}

// estimateLedgerDays is how far back estimateWorkPhases looks in the cost
// ledger for per-call medians. Long enough to cover a weekly cadence,
// short enough that a provider or prompt change ages out.
const estimateLedgerDays = 30

// Per-call fallbacks for a KB with no ledger history for an op yet.
// Envelope values are the medians of a populated KB's hosted/local runs;
// tools values reflect that the agent reads files on its own, so output
// (which the daily ceiling meters) dominates.
var (
	defaultExtractEnvelopeCall = tokenEstimate{InputTokens: 9000, OutputTokens: 1300}
	defaultExtractToolsCall    = tokenEstimate{InputTokens: 20000, OutputTokens: 15000}
	defaultSessionEnvCall      = tokenEstimate{InputTokens: 7000, OutputTokens: 2000}
	defaultSessionToolsCall    = tokenEstimate{InputTokens: 20000, OutputTokens: 9000}
)

// estimateWorkPhases prices the LLM phases estimateSync can't see from the
// raw/articles queues: project extraction (every sync) and session mining
// (sync --sessions). Call counts come from the selection the real run makes,
// evaluated read-only; per-call tokens are medians from this KB's own cost
// ledger, falling back to the defaults above when there's no history.
//
// Requires s.DryRun: projectsNeedingExtraction only skips its manifest save
// under DryRun.
func (s *SyncCmd) estimateWorkPhases(root string, cfg *ScribeConfig, manifest *Manifest) []tokenEstimate {
	var out []tokenEstimate

	if n := min(len(s.projectsNeedingExtraction(root, manifest)), max(s.Max, 0)); n > 0 {
		op, fallback, model := "session-extract", defaultExtractToolsCall, "claude -p "+s.Model+" (tools)"
		provider, modelID := "anthropic", s.Model
		if strings.EqualFold(cfg.Extract.Mode, "envelope") {
			op, fallback, model = "extract", defaultExtractEnvelopeCall, providerModelLabel(cfg.Extract.Provider, cfg.Extract.Model)
			provider, modelID = cfg.Extract.Provider, cfg.Extract.Model
		}
		e := perCallEstimate(root, op, fallback, n, model, "project(s) × extract")
		e.Provider, e.ModelID = provider, modelID
		out = append(out, e)
	}

	if s.Sessions {
		normal, large := s.sessionsToMine(root, cfg)
		envelope := strings.EqualFold(cfg.SessionMine.Mode, "envelope")
		model := "claude -p " + s.Model + " (tools)"
		provider, modelID := "anthropic", s.Model
		if envelope {
			model = providerModelLabel(cfg.SessionMine.Provider, cfg.SessionMine.Model)
			provider, modelID = cfg.SessionMine.Provider, cfg.SessionMine.Model
		}
		priced := func(e tokenEstimate) tokenEstimate {
			e.Provider, e.ModelID = provider, modelID
			return e
		}
		if normal > 0 {
			op, fallback := "session-mine", defaultSessionToolsCall
			if envelope {
				op, fallback = "session", defaultSessionEnvCall
			}
			out = append(out, priced(perCallEstimate(root, op, fallback, normal, model, "session(s) × mine")))
		}
		if large > 0 {
			op, fallback := "session-mine-batch", defaultSessionToolsCall
			if envelope {
				op, fallback = "large-session", defaultSessionEnvCall
			}
			out = append(out, priced(perCallEstimate(root, op, fallback, large, model, "large session(s) × mine")))
		}
	}
	return out
}

// sessionsToMine counts the normal and large sessions a real
// `sync --sessions` would admit: the hook queue (peeked, not drained) plus
// triage candidates, through the same pre-filter and pool budgets. ccrider
// is not synced first, so the count reflects the current index.
func (s *SyncCmd) sessionsToMine(root string, cfg *ScribeConfig) (normal, large int) {
	processed := map[string]bool{}
	for _, id := range loadProcessedSessionIDs(filepath.Join(root, "wiki", "_sessions_log.json")) {
		processed[id] = true
	}
	var pending []pendingEntry
	for _, e := range peekPendingEntries() {
		if !processed[e.ID] {
			pending = append(pending, e)
		}
	}
	pending = backfillMsgCounts(cfg.CcriderDB, pending)
	pendingNormal, pendingLarge := partitionBySize(pending)

	triagedNormal := s.triageSessionsScored(s.SessionsMax*3, "--in-scope", "--message-limit", "300")
	normal = len(admitForPool(pendingNormal, triagedNormal, s.SessionsMax, cfg.PriorityLanes,
		func(ids []string) []string {
			kept, _ := preFilterSessions(root, cfg.CcriderDB, ids)
			return kept
		}))

	if largeMax := s.largeSessionBudget(); largeMax > 0 {
		triagedLarge := s.triageSessionsScored(largeMax*3, "--in-scope", "--min-messages", "301")
		large = len(admitForPool(pendingLarge, triagedLarge, largeMax, cfg.PriorityLanes,
			func(ids []string) []string { return filterSessionsByScope(root, cfg.CcriderDB, ids) }))
	}
	return normal, large
}

// perCallEstimate scales one call's median cost by n calls. The note says
// where the per-call figure came from, so a default never passes for a
// measurement.
func perCallEstimate(root, op string, fallback tokenEstimate, n int, model, what string) tokenEstimate {
	call, samples := ledgerCallMedian(root, op, estimateLedgerDays)
	source := fmt.Sprintf("median of %d %s call(s)", samples, op)
	if samples == 0 {
		call, source = fallback, "no "+op+" history — default"
	}
	return tokenEstimate{
		InputTokens:  n * call.InputTokens,
		OutputTokens: n * call.OutputTokens,
		Model:        model + "; " + source,
		Note:         fmt.Sprintf("%d %s", n, what),
	}
}

// ledgerCallMedian returns the median per-call input and output tokens of
// successful op calls in this KB's cost ledger over the last `days` days.
// Input counts cache reads (an Anthropic tools call reports most of its
// context there); rows without token fields fall back to the ledger's own
// prompt_chars/4 and /8 rules.
func ledgerCallMedian(root, op string, days int) (tokenEstimate, int) {
	files, _ := filepath.Glob(filepath.Join(root, "output", "costs", "*.jsonl"))
	cutoff := time.Now().UTC().AddDate(0, 0, -days).Format("2006-01-02")
	var ins, outs []int
	for _, f := range files {
		if strings.TrimSuffix(filepath.Base(f), ".jsonl") < cutoff {
			continue
		}
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		for line := range strings.SplitSeq(string(data), "\n") {
			var ce CostEntry
			if json.Unmarshal([]byte(line), &ce) != nil || ce.Op != op || !ce.OK {
				continue
			}
			in, out := ce.PromptChars/4, ce.PromptChars/8
			if ce.InputTokens != nil {
				in = int(*ce.InputTokens)
				if ce.CacheReadTokens != nil {
					in += int(*ce.CacheReadTokens)
				}
			}
			if ce.OutputTokens != nil {
				out = int(*ce.OutputTokens)
			}
			ins, outs = append(ins, in), append(outs, out)
		}
	}
	if len(ins) == 0 {
		return tokenEstimate{}, 0
	}
	return tokenEstimate{InputTokens: medianInt(ins), OutputTokens: medianInt(outs)}, len(ins)
}

func medianInt(v []int) int {
	sorted := slices.Clone(v)
	slices.Sort(sorted)
	return sorted[len(sorted)/2]
}

// providerModelLabel names a per-op provider/model for the estimate table,
// marking local Ollama as free.
func providerModelLabel(provider, model string) string {
	if strings.EqualFold(provider, "ollama") {
		return "ollama:" + model + " (local, free)"
	}
	if provider == "" {
		return model
	}
	return provider + "/" + model
}

// printEstimate writes a human-readable summary to stdout. Deliberately
// chunky on newlines so it's easy to eyeball in a sync log.
func printEstimate(cfg *ScribeConfig, estimates []tokenEstimate) {
	if len(estimates) == 0 {
		fmt.Println("\nestimate: nothing queued — sync would be a no-op.")
		return
	}
	fmt.Println("\nestimate (rough — actual depends on prompt shaping and output length):")
	fmt.Println()
	var totalIn, totalOut int
	for _, e := range estimates {
		fmt.Printf("  %-28s  in %6s  out %6s  %8s  [%s]\n",
			e.Note, humanTokens(e.InputTokens), humanTokens(e.OutputTokens), fmtEstimateUSD(e.usd(cfg)), e.Model)
		totalIn += e.InputTokens
		totalOut += e.OutputTokens
	}
	usd, unpriced := estimateCost(cfg, estimates)
	fmt.Println("  " + strings.Repeat("─", 72))
	fmt.Printf("  %-28s  in %6s  out %6s  %8s\n", "total", humanTokens(totalIn), humanTokens(totalOut), fmtEstimateUSD(usd, true))
	fmt.Println()
	fmt.Println("  Dollars use llm.pricing for hosted models and Anthropic list rates for claude; local Ollama is free.")
	if unpriced > 0 {
		fmt.Printf("  %d row(s) have no known rate (—) and are missing from the total: add llm.pricing entries (USD per 1M input/output tokens).\n", unpriced)
	}
	if cfg != nil && !strings.EqualFold(cfg.Absorb.Contextualize.Provider, "ollama") {
		fmt.Println("  Switch contextualize to Ollama to zero its cost: absorb.contextualize.provider: ollama")
	}
}

// fmtEstimateUSD renders a row's dollars, "—" when it has no known rate.
func fmtEstimateUSD(usd float64, ok bool) string {
	if !ok {
		return "—"
	}
	return fmt.Sprintf("$%.2f", usd)
}

// printCeilingHeadroom compares the estimate against what's left of
// today's ceilings: metered output tokens (local Ollama rows are exempt,
// as in the ledger) against sync.daily_output_token_ceiling, and dollars
// against daily_cost_ceiling_usd. Silent for a ceiling that isn't set.
func printCeilingHeadroom(root string, cfg *ScribeConfig, estimates []tokenEstimate) {
	printTokenHeadroom(root, cfg, estimates)
	printCostHeadroom(root, cfg, estimates)
}

// printCostHeadroom is the dollar half: today's spend against the per-KB
// sync.daily_cost_ceiling_usd and the machine-wide one in the user config.
// Silent when neither is set.
func printCostHeadroom(root string, cfg *ScribeConfig, estimates []tokenEstimate) {
	run, unpriced := estimateCost(cfg, estimates)
	note := ""
	if unpriced > 0 {
		note = fmt.Sprintf(" (+ %d unpriced row(s))", unpriced)
	}
	over := false
	line := func(scope string, used, limit float64) {
		left := max(limit-used, 0)
		fmt.Printf("  %s: $%.2f spent of $%.2f today, $%.2f left; this run ≈ $%.2f%s.\n", scope, used, limit, left, run, note)
		if run > left {
			over = true
		}
	}
	if limit := cfg.Sync.DailyCostCeilingUSD; limit > 0 {
		line("Daily cost ceiling", getDailyMeteredUsage(root).usd, limit)
	}
	if limit := loadUserConfig().DailyCostCeilingUSD; limit > 0 {
		line("Machine-wide cost ceiling", getMachineDailyMeteredUsage().usd, limit)
	}
	if over {
		fmt.Println("  The cost ceiling would stop this run partway; absorb resumes where it stopped after 00:00 UTC.")
	}
}

// printTokenHeadroom is the output-token half.
func printTokenHeadroom(root string, cfg *ScribeConfig, estimates []tokenEstimate) {
	ceiling := effectiveOutputTokenCeiling(cfg.Sync)
	if ceiling <= 0 {
		return
	}
	var metered int
	for _, e := range estimates {
		if !strings.Contains(e.Model, "(local, free)") {
			metered += e.OutputTokens
		}
	}
	used := getDailyMeteredOutputTokens(root)
	left := max(ceiling-used, 0)
	fmt.Printf("  Daily output ceiling: %s used of %s today, %s left; this run ≈ %s metered output.\n",
		humanTokens(int(used)), humanTokens(int(ceiling)), humanTokens(int(left)), humanTokens(metered))
	if int64(metered) > left {
		fmt.Println("  The ceiling would stop this run partway; the rest waits for tomorrow's budget.")
	}
}

// unprocessedForContextualize returns paths of raw articles not yet
// recorded in _contextualized_log.json and without the inline marker.
func unprocessedForContextualize(root string) []string {
	rawDir := filepath.Join(root, "raw", "articles")
	logMap := loadJSONMap(filepath.Join(root, "wiki", "_contextualized_log.json"))
	entries, err := os.ReadDir(rawDir)
	if err != nil {
		return nil
	}
	excluder := newRawExcluder(root, loadConfig(root))
	var out []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		if _, done := logMap[e.Name()]; done {
			continue
		}
		path := filepath.Join(rawDir, e.Name())
		if fileHasMarker(path, retrievalContextMarker) || excluder.excluded(path) {
			continue
		}
		out = append(out, path)
	}
	return out
}

// unprocessedForAbsorb returns paths of raw articles not yet in the
// absorb log.
func unprocessedForAbsorb(root string) []string {
	pending, _ := absorbBacklog(root)
	return pending
}

// absorbBacklog splits the unabsorbed raw articles the way absorbRaw's
// gates do: pending ones a sync would absorb, and the count strictness
// holds back. Source-excluded articles are in neither. Before the split,
// status counted every strictness-held article as pending, so on a
// strictness=high KB the count sat at ~1,500 and never drained.
func absorbBacklog(root string) (pending []string, heldByStrictness int) {
	rawDir := filepath.Join(root, "raw", "articles")
	logMap, _ := loadAbsorbLog(filepath.Join(root, "wiki", "_absorb_log.json"))
	entries, err := os.ReadDir(rawDir)
	if err != nil {
		return nil, 0
	}
	cfg := loadConfig(root)
	excluder := newRawExcluder(root, cfg)
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		if _, done := logMap[e.Name()]; done {
			continue
		}
		path := filepath.Join(rawDir, e.Name())
		switch absorbHold(excluder, cfg.Absorb.Strictness, path) {
		case holdSourceExcluded:
			continue
		case holdStrictness:
			heldByStrictness++
			continue
		}
		pending = append(pending, path)
	}
	return pending, heldByStrictness
}
