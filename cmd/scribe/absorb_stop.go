package main

import (
	"errors"
	gosync "sync"
)

// stopRecorder keeps the stop-the-world error of a fan-out (a rate limit
// or the daily budget ceiling), preferring the budget, as runPass2 does.
// Before it, the facts pass and the chaptered pass 1 stopped only on a
// rate limit: a budget stop was logged per chapter as an ordinary failure,
// pass 1 came back with no entities, and absorb fell back to single-pass
// instead of ending the article cleanly.
type stopRecorder struct {
	mu  gosync.Mutex
	err error
}

// record reports whether err stops the fan-out, keeping it if so.
func (s *stopRecorder) record(err error) bool {
	if !isBudgetStop(err) {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err == nil || (errors.Is(err, ErrDailyBudgetExhausted) && !errors.Is(s.err, ErrDailyBudgetExhausted)) {
		s.err = err
	}
	return true
}

// stopLabel names a stop error for a log line.
func stopLabel(err error) string {
	if errors.Is(err, ErrDailyBudgetExhausted) {
		return budgetStopReason
	}
	return "rate limited"
}

// stopped returns the recorded stop error, or nil.
func (s *stopRecorder) stopped() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}
