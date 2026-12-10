package main

import (
	"strings"
	"testing"
)

func TestCostCeilingPricingRow(t *testing.T) {
	base := func() *ScribeConfig {
		cfg := &ScribeConfig{}
		cfg.LLM = LLMConfig{Provider: "together", Model: "m-quality"}
		cfg.Absorb.Pass2Provider = "together"
		cfg.Absorb.Pass2Model = "m-budget"
		return cfg
	}

	cfg := base()
	if _, ok := costCeilingPricingRow(cfg, 0); ok {
		t.Error("no ceiling set: must not warn")
	}

	cfg.Sync.DailyCostCeilingUSD = 2
	row, ok := costCeilingPricingRow(cfg, 0)
	if !ok || row.Status != statusWarn {
		t.Fatalf("unpriced models under a ceiling must warn: %+v", row)
	}
	for _, want := range []string{"together/m-quality", "together/m-budget"} {
		if !strings.Contains(row.Detail, want) {
			t.Errorf("detail misses %s: %s", want, row.Detail)
		}
	}

	// Exact key and bare-model key both count as priced.
	cfg.LLM.Pricing = map[string]ModelPrice{
		"together/m-quality": {Input: 0.1, Output: 0.2},
		"m-budget":           {Input: 0.05, Output: 0.1},
	}
	if row, ok := costCeilingPricingRow(cfg, 0); ok {
		t.Errorf("all models priced: must not warn: %+v", row)
	}

	// The machine-wide ceiling alone also turns the check on.
	cfg = base()
	if _, ok := costCeilingPricingRow(cfg, 5); !ok {
		t.Error("user-config ceiling must turn the check on")
	}

	// Anthropic and local providers need no pricing entry.
	cfg = &ScribeConfig{}
	cfg.LLM = LLMConfig{Provider: "anthropic", Model: "sonnet"}
	cfg.Dream.Provider = "ollama"
	cfg.Dream.Model = "gemma3:4b"
	cfg.Sync.DailyCostCeilingUSD = 2
	if row, ok := costCeilingPricingRow(cfg, 0); ok {
		t.Errorf("anthropic/local only: must not warn: %+v", row)
	}
}
