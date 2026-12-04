package main

import "sort"

// special_files.go — the single registry of KB files that scribe itself
// manages and that need special handling somewhere in the git pipeline.
// Three sites used to hardcode overlapping lists of these files
// (derivedRegenerable in gitops.go, semanticMergers in gitmerge.go, and
// an inline staging list in gitAddWiki); they now all derive from this
// one table, so a new shared file is registered exactly once.

// specialFileClass says how the git pipeline must treat a registered file.
type specialFileClass string

const (
	// classDerivedRegenerable — content scribe fully rebuilds (wiki
	// index, backlinks, team digest). A merge conflict on these carries
	// no information: either side can win because both go stale the
	// moment any machine regenerates.
	classDerivedRegenerable specialFileClass = "derived-regenerable"
	// classSemanticMerge — committed coordination files that accumulate
	// state from every machine. Picking a side in a conflict would throw
	// away a teammate's writes, so each has a semantic merge function.
	classSemanticMerge specialFileClass = "semantic-merge"
	// classMachineLocal — per-machine state (the discovery manifest).
	// Gitignored in team KBs; committed as-is in solo KBs. Never merged.
	classMachineLocal specialFileClass = "machine-local"
)

// specialFileSpec describes one registered file.
type specialFileSpec struct {
	Class specialFileClass
	// Merge produces merged content from a conflict's two sides. Set
	// if and only if Class is classSemanticMerge (asserted by test).
	Merge func(ours, theirs []byte) []byte
	// AutoStage marks files gitAddWiki stages explicitly alongside the
	// wiki content dirs. Files living under a wikiDirs directory (the
	// derived wiki/_* artifacts) are swept by the directory pathspec
	// and don't need this; scripts/dream-lease.json deliberately stays
	// out so only commitDreamLease's pathspec commit ever touches it.
	AutoStage bool
	// Report marks a derived file rebuilt only by a scheduled lint scan,
	// not after every pull, so the conflict log says when it comes back.
	Report bool
}

// specialKBFiles maps repo-relative paths to their handling spec. This
// is the one place a shared scribe-managed file gets registered.
var specialKBFiles = map[string]specialFileSpec{
	"wiki/_index.md":       {Class: classDerivedRegenerable},
	"wiki/_backlinks.json": {Class: classDerivedRegenerable},
	"wiki/_digest.md":      {Class: classDerivedRegenerable},
	// Regenerated wholesale by `scribe hot` on every sync, so a
	// conflict here carries no information either.
	"wiki/_hot.md": {Class: classDerivedRegenerable},
	// Per-machine doctor report: either side is fine, every machine
	// rewrites it daily. Gitignored by the template; covers KBs that
	// still track it.
	attentionReportFile: {Class: classDerivedRegenerable},
	// Weekly lint reports, rewritten wholesale on each scan.
	"wiki/_duplicates.md":         {Class: classDerivedRegenerable, Report: true},
	"wiki/_identity-proposals.md": {Class: classDerivedRegenerable, Report: true},

	"scripts/extraction-ledger.json": {Class: classSemanticMerge, Merge: mergeLedgerContent, AutoStage: true},
	"scripts/dream-lease.json":       {Class: classSemanticMerge, Merge: mergeLeaseContent},
	"log.md":                         {Class: classSemanticMerge, Merge: mergeUnionLines, AutoStage: true},
	// Session-mining ledgers. One shape, two surfaces (codex_log.go).
	// Each machine mines its own sessions, so `processed` unions cleanly;
	// the colliding line is `last_scan`, rewritten every run.
	"wiki/_sessions_log.json":       {Class: classSemanticMerge, Merge: mergeSessionsLogContent},
	"wiki/_codex_sessions_log.json": {Class: classSemanticMerge, Merge: mergeSessionsLogContent},
	// Per-file processing logs written by every machine's sync.
	"wiki/_contextualized_log.json":      {Class: classSemanticMerge, Merge: mergeTimestampMapContent},
	"wiki/_contextualized_wiki_log.json": {Class: classSemanticMerge, Merge: mergeTimestampMapContent},
	"wiki/_absorb_log.json":              {Class: classSemanticMerge, Merge: mergeTimestampMapContent},
	"wiki/_extraction_outcomes.json":     {Class: classSemanticMerge, Merge: mergeOutcomesContent},

	"scripts/projects.json": {Class: classMachineLocal, AutoStage: true},
}

// derivedRegenerable is the conflict-resolution view: files where either
// side of a conflict is acceptable because content regenerates after the
// pull. Derived from specialKBFiles — register new files there.
var derivedRegenerable = func() map[string]bool {
	out := map[string]bool{}
	for path, spec := range specialKBFiles {
		if spec.Class == classDerivedRegenerable {
			out[path] = true
		}
	}
	return out
}()

// semanticMergers is the conflict-resolution view for coordination files
// that must be MERGED, not side-picked (see gitmerge.go for why). Derived
// from specialKBFiles — register new files there.
var semanticMergers = func() map[string]func(ours, theirs []byte) []byte {
	out := map[string]func(ours, theirs []byte) []byte{}
	for path, spec := range specialKBFiles {
		if spec.Class == classSemanticMerge {
			out[path] = spec.Merge
		}
	}
	return out
}()

// derivedResolutionNote says when a side-picked derived file is rebuilt,
// for the per-file pull-conflict log line.
func derivedResolutionNote(path string) string {
	if specialKBFiles[path].Report {
		return "report; rebuilt by the next lint run"
	}
	return "regenerates after pull"
}

// autoStagedSpecialFiles is the staging view: registered files gitAddWiki
// adds explicitly because they live outside (or hidden from) the wikiDirs
// sweep. Sorted for deterministic `git add` argument order.
func autoStagedSpecialFiles() []string {
	var out []string
	for path, spec := range specialKBFiles {
		if spec.AutoStage {
			out = append(out, path)
		}
	}
	sort.Strings(out)
	return out
}
