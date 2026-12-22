package main

import "testing"

// A blank rolling note is the model's "nothing to add" and passes silently;
// one with text that cannot be written marks the run degraded, so doctor
// shows the loss.
func TestApplyWikiActions_RollingNoteDrops(t *testing.T) {
	for _, tt := range []struct {
		name     string
		meta     MetaAction
		opts     ApplyOptions
		errors   int
		degraded bool
	}{
		{"blank note", MetaAction{Target: "learnings", Content: " \n"}, ApplyOptions{}, 0, false},
		{"text without a domain", MetaAction{Target: "learnings", Content: "A lesson."}, ApplyOptions{}, 1, true},
		{"consumer may not write notes", MetaAction{Domain: "general", Target: "learnings", Content: "A lesson."}, ApplyOptions{DisallowMetaRolling: true}, 1, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			resetRunOutcome()
			t.Cleanup(resetRunOutcome)
			tt.meta.Op = "rolling_memory_append"
			res, err := applyWikiActions(t.TempDir(), WikiActionEnvelope{Version: 2, Entity: "s", Meta: []MetaAction{tt.meta}}, tt.opts)
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Errors) != tt.errors || len(res.Applied) != 0 {
				t.Errorf("errors %v, applied %v; want %d error(s) and nothing applied", res.Errors, res.Applied, tt.errors)
			}
			if phases, _ := degradedPhases(); (len(phases) > 0) != tt.degraded {
				t.Errorf("degraded phases = %v, want degraded %v", phases, tt.degraded)
			}
		})
	}
}
