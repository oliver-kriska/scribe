package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCheckFactsYield(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	chapters := func(good, zero, failed int) []factsChapterEntry {
		return slices.Concat(
			slices.Repeat([]factsChapterEntry{{Count: 4}}, good),
			slices.Repeat([]factsChapterEntry{{}}, zero),
			// Facts kept from an earlier run: the count alone looks fine.
			slices.Repeat([]factsChapterEntry{{Count: 4, Failed: true}}, failed),
		)
	}
	type article struct {
		daysAgo  int
		chapters []factsChapterEntry
	}
	on := true
	enabled := &ScribeConfig{Absorb: AbsorbConfig{AtomicFacts: &on, ChapterAware: &on}}

	tests := []struct {
		name     string
		cfg      *ScribeConfig
		articles []article
		want     checkStatus // "" = no row
		detail   string
	}{
		{"mostly empty warns", enabled, []article{{1, chapters(3, 7, 0)}}, statusWarn, "7 of 10 chapters"},
		{"failed re-run warns despite old facts", enabled, []article{{1, chapters(5, 0, 5)}}, statusWarn, "5 of 10 chapters"},
		{"a few empty chapters are normal", enabled, []article{{1, chapters(9, 1, 0)}}, statusOK, "1 of 10 chapters"},
		{"too few chapters to judge", enabled, []article{{1, chapters(0, 4, 0)}}, statusOK, "4 of 4 chapters"},
		{"newer good chapters clear it", enabled, []article{{1, chapters(50, 0, 0)}, {5, chapters(0, 60, 0)}}, statusOK, "0 of 50 chapters"},
		{"old files are ignored", enabled, []article{{40, chapters(0, 20, 0)}}, "", ""},
		{"facts pass off", &ScribeConfig{}, []article{{1, chapters(0, 20, 0)}}, "", ""},
		{"never ran", enabled, nil, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "output", "facts")
			for i, a := range tt.articles {
				mustMkdir(t, dir)
				p := filepath.Join(dir, string(rune('a'+i))+".json")
				mustWrite(t, p, string(mustJSON(t, MergedFacts{Version: factsSchemaVersion, Chapters: a.chapters})))
				mod := now.AddDate(0, 0, -a.daysAgo)
				if err := os.Chtimes(p, mod, mod); err != nil {
					t.Fatal(err)
				}
			}
			got := checkFactsYield(root, tt.cfg, now)
			if tt.want == "" {
				if len(got) != 0 {
					t.Fatalf("want no row, got %+v", got)
				}
				return
			}
			if len(got) != 1 || got[0].Status != tt.want || !strings.Contains(got[0].Detail, tt.detail) {
				t.Fatalf("got %+v, want one %s row containing %q", got, tt.want, tt.detail)
			}
			if (got[0].Fix != "") != (tt.want == statusWarn) {
				t.Errorf("fix = %q for status %s", got[0].Fix, tt.want)
			}
		})
	}
}

// An empty facts reply doesn't stop the article, so the merged file is the
// only record of it: the chapters must be marked failed there.
func TestRunFactsPass_MarksUnusableChapters(t *testing.T) {
	yaml := strings.Replace(chapteredYAML(t, "1"), "chapter_aware: true", "chapter_aware: true\n  atomic_facts: true", 1)
	for _, tt := range []struct {
		name, reply string
		failed      bool
	}{
		{"empty reply", "", true},
		{"valid reply", `{"facts":[{"id":"f1","claim":"x","type":"claim","anchor":"x"}]}`, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root := stubHarnessKB(t, yaml)
			rawFile, rawName := writeChapteredRaw(t, root, "2026-06-01-yield.md")
			stub := &stubLLM{}
			stub.Rules = []*stubRule{
				{MatchOp: "absorb-facts", Reply: tt.reply},
				{MatchOp: "absorb-pass1-chapter", Err: errBudgetForTest}, // facts are all this test needs
			}
			installStubLLM(t, stub)
			if err := (&SyncCmd{Model: "sonnet"}).absorbDenseTwoPass(root, rawFile, rawName); !errors.Is(err, ErrDailyBudgetExhausted) {
				t.Fatalf("err = %v, want the pass-1 budget stop", err)
			}
			m, err := loadMergedFacts(root, rawName)
			if err != nil || m == nil || len(m.Chapters) == 0 {
				t.Fatalf("merged facts = %+v, err %v", m, err)
			}
			for _, ch := range m.Chapters {
				if ch.Failed != tt.failed {
					t.Errorf("chapter %d failed = %v, want %v", ch.Index, ch.Failed, tt.failed)
				}
			}
		})
	}
}
