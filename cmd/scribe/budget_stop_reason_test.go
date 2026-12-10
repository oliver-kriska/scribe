package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestMiningOutcomeNamesTheStop(t *testing.T) {
	reasonCalls := 0
	reason := func() string { reasonCalls++; return budgetStopReason }

	if n, err := miningOutcome(2, false, reason); n != 2 || err != nil || reasonCalls != 0 {
		t.Fatalf("an unstopped pass must not read the reason: n=%d err=%v calls=%d", n, err, reasonCalls)
	}
	if n, err := miningOutcome(1, true, reason); n != 1 || err != nil {
		t.Fatalf("a pass that mined something is not a skip: n=%d err=%v", n, err)
	}
	_, err := miningOutcome(0, true, reason)
	got, ok := runSkipReason(err)
	if !ok || got != budgetStopReason+" before any session was mined" {
		t.Fatalf("skip reason = %q (ok=%v)", got, ok)
	}
}

func TestSessionStopReason(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SCRIBE_BYPASS_BUDGET", "")
	resetBudgetCacheForTest()
	if got := sessionStopReason(root, SyncConfig{DailyCostCeilingUSD: 1})(); got != "rate limited" {
		t.Fatalf("empty ledger: got %q, want rate limited", got)
	}
	writeBudgetFixture(t, root, time.Now().UTC().Format("2006-01-02"), []CostEntry{{Provider: "together", CostUSD: ptrF64(3)}})
	resetBudgetCacheForTest()
	if got := sessionStopReason(root, SyncConfig{DailyCostCeilingUSD: 1})(); got != budgetStopReason {
		t.Fatalf("spent ledger: got %q, want %q", got, budgetStopReason)
	}
}

func TestBudgetErrorCarriesStopReason(t *testing.T) {
	if !strings.Contains(ErrDailyBudgetExhausted.Error(), budgetStopReason) {
		t.Fatalf("%q must contain %q so a logged raw budget error reads as a budget stop", ErrDailyBudgetExhausted, budgetStopReason)
	}
}

func TestRecentErrorsBudgetStopIsWarn(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	budget := "session mining skipped: " + budgetStopReason + " before any session was mined"
	for _, tc := range []struct {
		name     string
		degraded string // JSON for "degraded" + "degraded_errors"
		want     checkStatus
	}{
		{"budget stop", `"degraded":["session mining"],"degraded_errors":{"session mining":` + fmt.Sprintf("%q", budget) + `}`, statusWarn},
		{"rate limit", `"degraded":["session mining"],"degraded_errors":{"session mining":"session mining skipped: rate limited before any session was mined"}`, statusFail},
		{"real failures, then a budget stop", "MIXED", statusFail},
		{"budget plus a real failure", `"degraded":["codex session mining","project extraction"],"degraded_errors":{"codex session mining":` + fmt.Sprintf("%q", budget) + `,"project extraction":"git: exit 128"}`, statusFail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			lines := make([]string, 0, 4)
			for i := range 4 {
				deg := tc.degraded
				if deg == "MIXED" { // three real failures, then the ceiling
					deg = `"degraded":["session mining"],"degraded_errors":{"session mining":"session mining: ccrider db locked"}`
					if i == 3 {
						deg = `"degraded":["session mining"],"degraded_errors":{"session mining":` + fmt.Sprintf("%q", budget) + `}`
					}
				}
				lines = append(lines, fmt.Sprintf(`{"command":"sync","args":["--sessions"],"status":"degraded","timestamp":%q,%s}`, now.Add(time.Duration(i-5)*time.Hour).Format(time.RFC3339), deg))
			}
			writeRunsFile(t, root, "2026-12-10", strings.Join(lines, "\n")+"\n")
			checks := checkRecentErrors(root, now, 24*time.Hour)
			if len(checks) != 1 || checks[0].Status != tc.want {
				t.Fatalf("checks = %#v", checks)
			}
			if tc.want == statusWarn && !strings.Contains(checks[0].Fix, "00:00 UTC") {
				t.Errorf("budget fix hint missing: %q", checks[0].Fix)
			}
		})
	}
}
