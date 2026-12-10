package main

import (
	"errors"
	"testing"
	"time"
)

func ptrF64(v float64) *float64 { return &v }

func TestCheckCostBudget(t *testing.T) {
	t.Setenv("HOME", t.TempDir()) // no user config: machine ceiling off
	today := time.Now().UTC().Format("2006-01-02")
	cases := []struct {
		name    string
		rows    []CostEntry
		limit   float64
		wantErr bool
	}{
		{"zero limit disabled", []CostEntry{{Provider: "together", CostUSD: ptrF64(50)}}, 0, false},
		{"under limit", []CostEntry{{Provider: "together", CostUSD: ptrF64(1.2)}}, 2, false},
		{"at limit", []CostEntry{{Provider: "together", CostUSD: ptrF64(1.5)}, {Provider: "together", CostUSD: ptrF64(0.5)}}, 2, true},
		{"input-heavy rows count", []CostEntry{{Provider: "together", InputTokens: ptrI64(200_000), OutputTokens: ptrI64(1_500), CostUSD: ptrF64(2.5)}}, 2, true},
		{"local rows ignored", []CostEntry{{Provider: "ollama", CostUSD: ptrF64(9)}}, 2, false},
		{"unpriced rows add nothing", []CostEntry{{Provider: "together", OutputTokens: ptrI64(9_000_000)}}, 2, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resetBudgetCacheForTest()
			root := t.TempDir()
			writeBudgetFixture(t, root, today, tc.rows)
			err := checkCostBudget(root, tc.limit)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if err != nil && !errors.Is(err, ErrDailyBudgetExhausted) {
				t.Errorf("err %v is not ErrDailyBudgetExhausted", err)
			}
		})
	}
}

func TestCheckBudgetsRunsBothCeilings(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	today := time.Now().UTC().Format("2006-01-02")
	resetBudgetCacheForTest()
	root := t.TempDir()
	writeBudgetFixture(t, root, today, []CostEntry{{Provider: "together", OutputTokens: ptrI64(10), CostUSD: ptrF64(3)}})
	if err := checkBudgets(root, SyncConfig{DailyOutputTokenCeiling: 1_000_000}); err != nil {
		t.Errorf("token ceiling only, under it: %v", err)
	}
	if err := checkBudgets(root, SyncConfig{DailyOutputTokenCeiling: 1_000_000, DailyCostCeilingUSD: 2}); !errors.Is(err, ErrDailyBudgetExhausted) {
		t.Errorf("cost ceiling must trip: %v", err)
	}
	t.Setenv(budgetBypassEnv, "1")
	if err := checkBudgets(root, SyncConfig{DailyCostCeilingUSD: 2}); err != nil {
		t.Errorf("bypass must skip the cost ceiling: %v", err)
	}
}
