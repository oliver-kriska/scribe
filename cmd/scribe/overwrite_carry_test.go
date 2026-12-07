package main

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

func overwritePage(t *testing.T, oldPage, newPage string) string {
	t.Helper()
	// always: these tests pin the carry mechanics, not the shrink gate
	// (TestOverwriteSectionCarryShrinkGate covers that).
	return overwritePageMode(t, oldPage, newPage, carrySectionsAlways)
}

func overwritePageMode(t *testing.T, oldPage, newPage, mode string) string {
	t.Helper()
	root := t.TempDir()
	writeTestArticle(t, root, "patterns/q.md", oldPage)
	env := WikiActionEnvelope{Actions: []WikiAction{{Op: "create", Path: "patterns/q.md", Content: newPage}}}
	if _, err := applyWikiActions(root, env, ApplyOptions{AllowOverwrite: true, CarrySections: mode}); err != nil {
		t.Fatal(err)
	}
	return readBack(t, root, "patterns/q.md")
}

const carryHead = "type: pattern\ndomain: general\ncreated: 2026-10-14\nupdated: 2026-10-14\nconfidence: medium\n"

func TestOverwriteKeepsTitleAndAliasesNewOne(t *testing.T) {
	got := overwritePage(t,
		"---\ntitle: \"Handoff with Ack Convention\"\n"+carryHead+"aliases: [\"Ack Handoff\"]\n---\n# Handoff with Ack Convention\n\nold\n",
		"---\ntitle: \"Handoff-with-Ack Convention\"\n"+carryHead+"---\n# Handoff-with-Ack Convention\n\nnew\n")
	for _, want := range []string{
		"title: Handoff with Ack Convention\n",
		`aliases: ["Ack Handoff", "Handoff-with-Ack Convention"]`,
		"# Handoff with Ack Convention\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if fm, err := parseFrontmatter([]byte(got)); err != nil || fm.Title != "Handoff with Ack Convention" {
		t.Errorf("frontmatter does not parse back to the old title: %v %+v", err, fm)
	}
}

func TestOverwriteKeepsOwnedScalars(t *testing.T) {
	got := overwritePage(t,
		"---\ntitle: Q\n"+carryHead+"status: superseded\ncontributor: Someone\nindex_tier: deep\n---\nold\n",
		"---\ntitle: Q\n"+carryHead+"index_tier: brief\n---\nnew\n")
	for _, want := range []string{"\nstatus: superseded\n", "\ncontributor: Someone\n", "\nindex_tier: brief\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "index_tier: deep") {
		t.Errorf("a key the new page sets must not be overridden:\n%s", got)
	}
}

func TestOverwriteKeepsUncoveredSections(t *testing.T) {
	evidence := "Three incidents between 5844 and 6041 traced to the replica pool exhausting under burst load from the nightly importer job."
	merged := "The recommended fix is to cap the importer concurrency at four workers and move it off the primary connection pool entirely."
	got := overwritePage(t,
		"---\ntitle: Q\n"+carryHead+"---\n# Q\n\n## Evidence\n\n"+evidence+"\n\n## Recommended fix\n\n"+merged+"\n\n## Stub\n\nshort\n",
		"---\ntitle: Q\n"+carryHead+"---\n# Q\n\n## Summary\n\n"+merged+"\n")
	if !strings.Contains(got, "## Evidence\n\n"+carriedMarker) || !strings.Contains(got, evidence) {
		t.Errorf("uncovered section not carried with marker:\n%s", got)
	}
	if strings.Count(got, merged) != 1 || strings.Contains(got, "## Recommended fix") {
		t.Errorf("a section merged under another heading must not be re-added:\n%s", got)
	}
	if strings.Contains(got, "## Stub") {
		t.Errorf("trivial sections are not carried:\n%s", got)
	}
	// Idempotent: overwriting again with the same new page carries the same
	// section once, not twice.
	again := overwritePage(t, got, "---\ntitle: Q\n"+carryHead+"---\n# Q\n\n## Summary\n\n"+merged+"\n")
	if strings.Count(again, "## Evidence") != 1 || strings.Count(again, carriedMarker) != 1 {
		t.Errorf("second overwrite duplicated the carried section:\n%s", again)
	}
}

func TestOverwriteSectionCarryIsCapped(t *testing.T) {
	var old strings.Builder
	old.WriteString("---\ntitle: Q\n" + carryHead + "---\n# Q\n")
	for _, h := range []string{"A", "B", "C"} {
		old.WriteString("\n## " + h + "\n\n")
		for j := range 400 {
			old.WriteString(h + "word" + strings.Repeat("x", j%7) + " ")
		}
		old.WriteString("\n")
	}
	got := overwritePage(t, old.String(), "---\ntitle: Q\n"+carryHead+"---\n# Q\n\nnew\n")
	if n := len(got); n > len("new")+carrySectionMaxBytes+500 {
		t.Errorf("carry exceeded the cap: page is %d bytes", n)
	}
	if !strings.Contains(got, "## A") {
		t.Errorf("the first section under the cap should be carried:\n%.300s", got)
	}
}

func TestFreshCreateIsUntouched(t *testing.T) {
	root := t.TempDir()
	page := "---\ntitle: Q\n" + carryHead + "---\nbody\n"
	if got := carryOnOverwrite(0, root+"/missing.md", page, ApplyOptions{}); got != page {
		t.Errorf("fresh create changed:\n%s", got)
	}
}

func TestOverwriteDoesNotRestoreRollingEntries(t *testing.T) {
	entry := "An entry the rolling compaction moved to the archive file on purpose, long enough to be carried otherwise."
	got := overwritePage(t,
		"---\ntitle: Q\nrolling: true\n"+carryHead+"---\n# Q\n\n## 2026-02-07 | Old entry\n\n"+entry+"\n",
		"---\ntitle: Q\nrolling: true\n"+carryHead+"---\n# Q\n\n## 2026-11-10 | New entry\n\nfresh\n")
	if strings.Contains(got, entry) {
		t.Errorf("rolling page got an archived entry back:\n%s", got)
	}
}

func TestOverwriteSectionCarryDefaultsToReport(t *testing.T) {
	lost := "Three incidents traced to the replica pool exhausting under burst load from the nightly importer job."
	oldPage := "---\ntitle: Q\n" + carryHead + "---\n# Q\n\n## Evidence\n\n" + lost + "\n"
	newPage := "---\ntitle: Q\n" + carryHead + "---\n# Q\n\nnew\n"
	for _, mode := range []string{"", carrySectionsReport, carrySectionsOff} {
		if got := overwritePageMode(t, oldPage, newPage, mode); strings.Contains(got, lost) {
			t.Errorf("mode %q wrote a carried section:\n%s", mode, got)
		}
	}
}

func TestOverwriteH1RenameHitsTheRealH1(t *testing.T) {
	got := overwritePage(t,
		"---\ntitle: Old\n"+carryHead+"---\n# Old\n\nold\n",
		"---\ntitle: New\n"+carryHead+"---\nintro\n\n## New\n\nsection\n\n# New\n\nbody\n")
	if !strings.Contains(got, "\n## New\n") || !strings.Contains(got, "\n# Old\n") || strings.Contains(got, "\n# New\n") {
		t.Errorf("H1 rename touched the wrong line:\n%s", got)
	}
}

func TestOverwriteCarriedSectionsGoBeforeSources(t *testing.T) {
	lost := "Three incidents traced to the replica pool exhausting under burst load from the nightly importer job."
	got := overwritePage(t,
		"---\ntitle: Q\n"+carryHead+"---\n# Q\n\n## Evidence\n\n"+lost+"\n",
		"---\ntitle: Q\n"+carryHead+"---\n# Q\n\nnew\n\n## Sources\n\n- raw/x.md\n")
	if e, src := strings.Index(got, "## Evidence"), strings.Index(got, "## Sources"); e < 0 || src < 0 || e > src {
		t.Errorf("carried section should precede the trailing Sources block:\n%s", got)
	}
}

func TestOverwriteOldCarriesDoNotStarveNewLosses(t *testing.T) {
	var old strings.Builder
	old.WriteString("---\ntitle: Q\n" + carryHead + "---\n# Q\n")
	// An earlier carry that fills the whole cap on its own.
	old.WriteString("\n## Old carry\n\n" + carriedMarker + "2026-01-01 -->\n")
	for j := range 1300 {
		old.WriteString("oldword" + strings.Repeat("y", j%9) + " ")
	}
	fresh := "A newly dropped section with enough distinct words to be carried on its own merits today."
	old.WriteString("\n\n## Fresh loss\n\n" + fresh + "\n")
	got := overwritePage(t, old.String(), "---\ntitle: Q\n"+carryHead+"---\n# Q\n\nnew\n")
	if !strings.Contains(got, fresh) {
		t.Errorf("a new loss was starved by an old carry")
	}
}

// gateLost is a section every gate test drops; gateFiller pads a page.
const gateLost = "Three incidents traced to the replica pool exhausting under burst load from the nightly importer job."

func gateFiller(word string, n int) string {
	var b strings.Builder
	for j := range n {
		b.WriteString(word + strings.Repeat("q", j%7) + " ")
	}
	return b.String()
}

func overwriteWithGate(t *testing.T, oldPage, newPage, mode string, gate float64) string {
	t.Helper()
	root := t.TempDir()
	writeTestArticle(t, root, "patterns/q.md", oldPage)
	env := WikiActionEnvelope{Actions: []WikiAction{{Op: "create", Path: "patterns/q.md", Content: newPage}}}
	if _, err := applyWikiActions(root, env, ApplyOptions{AllowOverwrite: true, CarrySections: mode, CarryMinShrink: gate}); err != nil {
		t.Fatal(err)
	}
	return readBack(t, root, "patterns/q.md")
}

// carry_sections: on writes dropped sections back only when the rewrite
// shrank the body past the gate (#160): a stub rewrite loses content, a
// same-length rewrite reworks it.
func TestOverwriteSectionCarryShrinkGate(t *testing.T) {
	oldPage := "---\ntitle: Q\n" + carryHead + "---\n# Q\n\n## Evidence\n\n" + gateLost + "\n\n## Background\n\n" + gateFiller("oldbg", 60) + "\n"
	stub := "---\ntitle: Q\n" + carryHead + "---\n# Q\n\nA short stub.\n"
	sameLen := "---\ntitle: Q\n" + carryHead + "---\n# Q\n\n## Overview\n\n" + gateFiller("newov", 75) + "\n"
	if s := bodyShrink(oldPage, sameLen); s > 0.2 {
		t.Fatalf("fixture: same-length rewrite shrank %.2f", s)
	}
	for _, tc := range []struct {
		name, newPage, mode string
		gate                float64
		want                bool
	}{
		{"stub rewrite, on", stub, carrySectionsOn, 0, true},
		{"same-length rewrite, on", sameLen, carrySectionsOn, 0, false},
		{"same-length rewrite, always", sameLen, carrySectionsAlways, 0, true},
		{"stub rewrite, report", stub, carrySectionsReport, 0, false},
		{"stub rewrite, on, gate 0.99", stub, carrySectionsOn, 0.99, false},
		{"stub rewrite, on, gate 7 falls back to the default", stub, carrySectionsOn, 7, true},
		{"stub rewrite, on, negative gate falls back to the default", stub, carrySectionsOn, -0.3, true},
		{"same-length rewrite, on, gate 0.01", sameLen, carrySectionsOn, 0.01, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := overwriteWithGate(t, oldPage, tc.newPage, tc.mode, tc.gate)
			if has := strings.Contains(got, gateLost); has != tc.want {
				t.Errorf("carried = %v, want %v:\n%s", has, tc.want, got)
			}
		})
	}
}

// report logs the shrink figure and the gate beside each "would carry",
// so the gate can be tuned from real sync logs.
func TestOverwriteReportLogsShrink(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	oldPage := "---\ntitle: Q\n" + carryHead + "---\n# Q\n\n## Evidence\n\n" + gateLost + "\n\n## Background\n\n" + gateFiller("oldbg", 60) + "\n"
	overwriteWithGate(t, oldPage, "---\ntitle: Q\n"+carryHead+"---\n# Q\n\nA short stub.\n", carrySectionsReport, 0)
	grown := "---\ntitle: Q\n" + carryHead + "---\n# Q\n\n## Overview\n\n" + gateFiller("newov", 120) + "\n"
	overwriteWithGate(t, oldPage, grown, carrySectionsReport, 0)
	logs := buf.String()
	for _, want := range []string{
		"would carry (absorb.carry_sections: report) 2 section(s) the overwrite dropped (body shrank 97%; carry_sections: on needs 50%)",
		"would leave out (carry_sections: on) 2 dropped section(s) (body did not shrink; carry_sections: on needs 50%)",
	} {
		if !strings.Contains(logs, want) {
			t.Errorf("missing %q in logs:\n%s", want, logs)
		}
	}
	if strings.Contains(logs, "shrank 0%") {
		t.Errorf("a body that grew should not log a shrink:\n%s", logs)
	}
}

// A section an earlier overwrite carried passed the gate once; a later
// rewrite that drops it again keeps it even below the gate, or it would be
// lost for good one rewrite later.
func TestOverwritePriorCarrySurvivesGate(t *testing.T) {
	oldPage := "---\ntitle: Q\n" + carryHead + "---\n# Q\n\n## Overview\n\n" + gateFiller("keep", 60) +
		"\n\n## Evidence\n\n" + carriedMarker + "2026-11-10 -->\n" + gateLost + "\n"
	newPage := "---\ntitle: Q\n" + carryHead + "---\n# Q\n\n## Overview\n\n" + gateFiller("kept", 62) + "\n"
	got := overwriteWithGate(t, oldPage, newPage, carrySectionsOn, 0)
	if !strings.Contains(got, gateLost) || strings.Count(got, carriedMarker) != 1 {
		t.Errorf("an earlier carry was dropped under the gate:\n%s", got)
	}
}

func TestBodyShrink(t *testing.T) {
	page := func(body string) string { return "---\ntitle: Q\n" + carryHead + "---\n" + body }
	half := gateFiller("w", 40)
	full := half + half
	carried := "\n\n## Carried\n\n" + carriedMarker + "2026-11-10 -->\n" + gateFiller("c", 200) + "\n"
	for _, tc := range []struct {
		name, old, new string
		lo, hi         float64
	}{
		{"half", page(full), page(half), 0.45, 0.55},
		{"grew", page(half), page(full), 0, 0},
		{"unchanged", page(full), page(full), 0, 0},
		{"no frontmatter", full, half, 0, 0},
		// An earlier carry in the old body doesn't count toward its length.
		{"old carry ignored", page(full + carried), page(full), 0, 0.01},
		{"emptied", page(full), page(""), 1, 1},
	} {
		if got := bodyShrink(tc.old, tc.new); got < tc.lo || got > tc.hi {
			t.Errorf("%s: bodyShrink = %.3f, want [%.2f, %.2f]", tc.name, got, tc.lo, tc.hi)
		}
	}
}

func TestNormalizeCarrySections(t *testing.T) {
	for in, want := range map[string]string{"": "report", "ON": "on", "\toff\n": "off", "Always": "always", "true": "report", "yes": "report", "Report": "report"} {
		if got := normalizeCarrySections(in); got != want {
			t.Errorf("normalizeCarrySections(%q) = %q, want %q", in, got, want)
		}
	}
}

// superseded_by rides along with a carried or kept "superseded" status,
// and is dropped when the rewrite sets a different status of its own.
func TestCarryScalars_SupersededByFollowsStatus(t *testing.T) {
	old := "---\ntitle: A\nstatus: superseded\nsuperseded_by: \"[[B]]\"\n---\n\nbody\n"
	for _, tc := range []struct {
		name, newPage string
		want          bool
	}{
		{"status omitted", "---\ntitle: A\n---\n\nnew\n", true},
		{"status kept", "---\ntitle: A\nstatus: superseded\n---\n\nnew\n", true},
		{"status changed", "---\ntitle: A\nstatus: active\n---\n\nnew\n", false},
	} {
		got := carryScalarsOnOverwrite("t", []byte(old), tc.newPage)
		if has := strings.Contains(got, "superseded_by"); has != tc.want {
			t.Errorf("%s: superseded_by present=%v, want %v:\n%s", tc.name, has, tc.want, got)
		}
	}
}

// superseded_by survives in every form scribe or a person writes it: a
// quoted scalar, the list relations add writes, and unquoted [[X]] (a
// nested list to YAML).
func TestCarryScalars_SupersededByListForms(t *testing.T) {
	for _, form := range []string{`"[[B]]"`, `["[[B]]"]`, `[[B]]`} {
		old := "---\ntitle: A\nstatus: superseded\nsuperseded_by: " + form + "\n---\n\nbody\n"
		got := carryScalarsOnOverwrite("t", []byte(old), "---\ntitle: A\n---\n\nnew\n")
		if !strings.Contains(got, "superseded_by: "+form+"\n") || !strings.Contains(got, "status: superseded") {
			t.Errorf("form %s not carried:\n%s", form, got)
		}
		var m map[string]any
		if !decodeFrontmatterMap(got, &m) {
			t.Errorf("form %s: result frontmatter does not parse:\n%s", form, got)
		}
	}
}
