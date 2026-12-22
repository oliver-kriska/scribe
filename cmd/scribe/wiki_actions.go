package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	gosync "sync"
	"time"
	"unicode"

	"gopkg.in/yaml.v3"
)

// wiki_actions.go implements the Phase 4B JSON-action envelope. The
// motivation is documented in docs/local-model-support-plan.md: pass-2
// currently runs the model with Read/Write/Edit/Glob/Grep tools, which
// only Anthropic's claude -p harness supports cleanly. To localize
// pass-2 we flip the protocol — the model emits one JSON envelope
// describing the file mutations it wants, and Go applies them.
//
// Why this is the right shape:
//
//   - Local-model friendly. A 4–7B model that can produce one
//     well-formed JSON object handles this prompt; chaining 5–10 tool
//     calls in a row reliably is a bigger ask.
//   - Reviewable. Actions are auditable before they hit disk. Dry-run
//     mode falls out for free.
//   - Cheaper. No round-trip per tool call → fewer tokens, lower
//     wallclock.
//   - Safer. Path normalization, KB-rooting, and overwrite policies
//     live in Go where they're testable rather than in a prompt.
//
// Scope of this file: define the types, parse an envelope, apply the
// actions. The pass-2 prompt that produces these envelopes and the
// goroutine path that consumes them land in follow-up commits.

// WikiActionEnvelope is the top-level JSON shape pass-2 emits when
// running in `json` mode (Phase 4B). One envelope per pass-2
// invocation; each invocation focuses on a single entity but may
// produce multiple file actions (e.g. create the entity article AND
// update an index hint elsewhere).
//
// The `notes` field is freeform text the model can use to explain
// non-obvious decisions ("kept old confidence:medium because ..."). Go
// logs it but does not act on it.
//
// Phase 4C v2: `Meta` extends the envelope with side-channel writes
// that don't fit the wiki-dir sandbox (sessions log, rolling memory
// files, top-level log.md). The pass-2 path leaves Meta nil; session-
// mine, dream, and assess fill it. Envelopes without `meta` parse
// cleanly into V1 callers — backward-compatible by design.
type WikiActionEnvelope struct {
	// Version pins the schema. Defaults to 1 when omitted (legacy
	// pass-2 envelopes). Phase 4C bumps to 2 for envelopes that use
	// `Meta`. New consumers should always set version=2.
	Version int `json:"version,omitempty"`
	// Entity echoes the entity label from the pass-2 prompt. Used
	// for log breadcrumbs and to sanity-check that the model is on
	// task; mismatch is a soft warning, not a hard failure.
	Entity string `json:"entity,omitempty"`
	// Notes is freeform commentary from the model. Optional.
	Notes string `json:"notes,omitempty"`
	// Actions is the ordered list of file mutations to apply.
	// Order matters: a `create` must precede a later `append` to
	// the same path.
	Actions []WikiAction `json:"actions"`
	// Meta is the Phase 4C side-channel for writes that don't live
	// under wiki/. Empty for pass-2; session-mine fills it with
	// sessions_log_append + optional rolling_memory_append; dream
	// adds log_append. Each MetaAction op has its own allow-list
	// of writable paths inside validateMetaAction so the model
	// can never name an arbitrary file.
	Meta []MetaAction `json:"meta,omitempty"`
}

// MetaAction is a Phase 4C side-channel mutation. The op vocabulary
// is fixed (no free-form paths) so a model can never instruct scribe
// to overwrite an arbitrary file. Each op has a dedicated handler
// inside applyMetaActions; unknown ops surface as errors.
//
// Supported ops:
//
//   - log_append: append one line to the KB's root-level log.md (the
//     dream cycle's running log). Fields: line.
//   - sessions_log_append: register a processed session in
//     wiki/_sessions_log.json. Fields: session_id, timestamp.
//   - rolling_memory_append: append a paragraph to
//     <domain>/<target>.md where target ∈ {learnings, decisions-log}.
//     Fields: domain, target, content.
type MetaAction struct {
	Op string `json:"op"`
	// Line is the single line for log_append (no trailing newline
	// required; the executor adds one).
	Line string `json:"line,omitempty"`
	// SessionID + Timestamp for sessions_log_append. Timestamp can
	// be empty — the executor uses time.Now().UTC() in that case.
	SessionID string `json:"session_id,omitempty"`
	Timestamp string `json:"timestamp,omitempty"`
	// Domain + Target for rolling_memory_append. Target is the
	// stem name (no .md), restricted to "learnings" or "decisions-log".
	Domain  string `json:"domain,omitempty"`
	Target  string `json:"target,omitempty"`
	Content string `json:"content,omitempty"`
}

// WikiAction is one file mutation. Op-specific fields are flat for
// JSON-schema simplicity (matches what local models produce reliably
// without nested discriminators):
//
//   - op="create": Path + Content. Refuses to overwrite unless the
//     caller sets ApplyOptions.AllowOverwrite.
//   - op="append": Path + Content. Content is written verbatim onto
//     the end of an existing file; caller-supplied leading newline
//     decides spacing.
//   - op="replace_section": Path + Heading + Content. The section
//     bounded by "## Heading" until the next h2 (or EOF) gets
//     replaced. Heading match is exact — typos surface as
//     "section not found" rather than silently creating a new section.
//   - op="update_frontmatter": Path + Frontmatter. Merged into the
//     existing YAML frontmatter; only the keys here are mutated, all
//     other keys are preserved.
//
// Unknown ops surface as errors during apply rather than silent skips.
type WikiAction struct {
	Op string `json:"op"`
	// Path is relative to the KB root and must resolve under one of
	// the wiki dirs (wiki, projects, research, ...). Absolute paths
	// or `..` traversals are rejected by validateActionPath.
	Path string `json:"path"`
	// Content is the file content for create / append / section
	// replace. Trailing newlines are preserved exactly — the
	// executor does not normalize.
	Content string `json:"content,omitempty"`
	// Heading is the h2 header for replace_section. Must match an
	// existing h2 line in the target file ("## " + Heading).
	Heading string `json:"heading,omitempty"`
	// Frontmatter is the merge map for update_frontmatter. Values
	// are encoded back into YAML when applied. Only the keys here
	// are mutated; all other frontmatter keys are preserved.
	Frontmatter map[string]any `json:"frontmatter,omitempty"`
}

// wikiActionAlias breaks UnmarshalJSON recursion — it has WikiAction's
// fields but not its methods.
type wikiActionAlias WikiAction

// altFrontmatterKeys are the field names small local models invent for
// update_frontmatter's merge map instead of the schema's "frontmatter"
// (observed: gemma3:12b in the first real dream --hot run, issue #53).
// Checked in order; first non-empty object wins.
var altFrontmatterKeys = []string{"set", "fields", "updates"}

// UnmarshalJSON is a tolerant-decode seam for update_frontmatter shape
// drift, in the same spirit as the absorb pass-2 seams: a well-formed
// action passes through untouched, but when the canonical "frontmatter"
// key is missing or empty, the alternate keys in altFrontmatterKeys are
// consulted before the apply-time "empty frontmatter map" error fires.
// Folding is best-effort — a non-object alternate value is ignored, and
// a genuinely-empty action still surfaces as an apply error.
func (a *WikiAction) UnmarshalJSON(data []byte) error {
	var alias wikiActionAlias
	if err := json.Unmarshal(data, &alias); err != nil {
		return err
	}
	*a = WikiAction(alias)
	if a.Op != "update_frontmatter" || len(a.Frontmatter) > 0 {
		return nil
	}
	// Best-effort re-decode into a raw map; on failure raw stays nil
	// and the loop below finds nothing — the canonical decode above
	// already succeeded, so this never fails the action.
	var raw map[string]json.RawMessage
	_ = json.Unmarshal(data, &raw)
	for _, key := range altFrontmatterKeys {
		rm, ok := raw[key]
		if !ok {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal(rm, &m); err != nil || len(m) == 0 {
			continue
		}
		a.Frontmatter = m
		logMsg("envelope", "update_frontmatter %s: folded alternate key %q into frontmatter", a.Path, key)
		return nil
	}
	return nil
}

// ApplyOptions controls how the executor processes an envelope. Flags
// here are the failure-mode knobs callers tune per pass:
//
//   - DryRun: parse + validate but skip all writes. Useful for
//     pre-flight inspection of model output.
//   - AllowOverwrite: when false, an `op=create` against an existing
//     file is an error. Pass-2 in json mode sets this true since
//     "create or update" is one logical operation from the model's
//     perspective.
type ApplyOptions struct {
	DryRun         bool
	AllowOverwrite bool
	// RemapUnknownTopToWiki: when the model invents a top-level dir
	// (e.g. "middleware/foo.md"), re-home the page under "wiki/" instead
	// of dropping the entity. Opt-in — pass-2 sets it; other envelope
	// callers keep the strict sandbox so a bad top dir is still an
	// error. Only the errUnknownTopDir failure is remapped, and the
	// remapped path is re-validated, so absolute/traversal/underscore
	// paths are never resurrected here.
	RemapUnknownTopToWiki bool
	// SanitizeContent: run the pre-apply content seam
	// (sanitizeEnvelopeContent) before the action loop — strip
	// fabricated [cNN-fM] fact-ID brackets and normalize malformed
	// `related:` frontmatter. Opt-in so non-absorb callers that already
	// behave can adopt it with one line; the absorb paths set it plus
	// ValidFactIDs. Centralizing here means every envelope consumer
	// inherits the same content robustness the path/op guards already
	// give for free.
	SanitizeContent bool
	// ProtectProvenance: restrict op=update_frontmatter to a safe
	// allowlist (updateFrontmatterAllowlist) and drop identity/provenance
	// keys (sources, created, title, …). Set by the dream orchestrator,
	// the only envelope consumer that runs blind — it sees article
	// metadata but never bodies, so any frontmatter value it emits beyond
	// a date bump is invented. A real 2026-06-03 scriptorium incident had
	// dream overwrite a research doc's `sources:` (14 study paths) with a
	// single session ref. Other consumers see full source content and may
	// legitimately set provenance, so they leave this off.
	ProtectProvenance bool
	// StampDates: the caller's prompt pins created/updated to today, and
	// its sources carry no article dates of their own (a session
	// transcript, a repo, the KB itself), so any other value the model
	// writes on a create is invented, not provenance. #120 measured two
	// local models writing dates two years back and five weeks ahead for
	// the same session, both well-formed. A create gets created = updated
	// = today; one that replaces an existing file keeps that file's
	// created. Absorb leaves this off: a drop file or a saved article can
	// carry a real earlier date, which no value check can tell from an
	// invented one.
	StampDates bool
	// CarrySections is the pass-2 section-carry mode on overwrite
	// (carryOnOverwrite): "report" (default when empty), "on", "always"
	// or "off". CarryMinShrink is the body-shrink gate "on" applies
	// (0 = carrySectionMinShrink).
	CarrySections  string
	CarryMinShrink float64
	// ValidFactIDs: the set of fact IDs the facts pass produced for the
	// source article. Brackets not in this set are stripped. Only
	// consulted when SanitizeContent is true. nil ⇒ strip ALL [cNN-fM]
	// brackets (facts pass off / file absent — matches the prompt's
	// drop-the-bracket fallback).
	ValidFactIDs map[string]bool
	// OverwriteSource narrows AllowOverwrite to pages this source owns:
	// a `create` over an existing file goes through only when that
	// file's `sources:` frontmatter already names OverwriteSource (same
	// path, or same basename — raw article names are unique). Re-absorbing
	// a raw article still regenerates its own pages; a slug collision or a
	// prompt-injected article cannot replace a page written from another
	// source. Absorb sets it to the raw file it is absorbing.
	OverwriteSource string
	// AllowedDomains, when non-empty, confines every projects/<domain>/…
	// action path and every rolling_memory_append to these domains.
	// dream --hot packs one domain into the prompt and must not be able to
	// write into any other.
	AllowedDomains []string
	// DisallowMetaRolling refuses rolling_memory_append outright. The
	// absorb prompts never ask for it, so an absorb envelope carrying one
	// is a model (or an article) overreaching into projects/ memory.
	DisallowMetaRolling bool
}

// pageOwnedBySource reports whether the page at abs lists src in its
// sources: frontmatter — by exact string or by basename. A page without
// parseable frontmatter or without sources is nobody's to overwrite.
func pageOwnedBySource(abs, src string) bool {
	data, err := os.ReadFile(abs)
	if err != nil {
		return false
	}
	raw, err := parseFrontmatterRaw(data)
	if err != nil {
		return false
	}
	var entries []string
	switch v := raw["sources"].(type) {
	case string:
		entries = []string{v}
	case []any:
		for _, e := range v {
			if s, ok := e.(string); ok {
				entries = append(entries, s)
			}
		}
	}
	base := filepath.Base(src)
	for _, e := range entries {
		e = strings.TrimSpace(e)
		if e == src || (base != "" && filepath.Base(e) == base) {
			return true
		}
	}
	return false
}

// domainAllowed is the AllowedDomains check shared by action paths and
// rolling appends. An empty list means unrestricted.
func domainAllowed(opts ApplyOptions, domain string) bool {
	if len(opts.AllowedDomains) == 0 {
		return true
	}
	return slices.Contains(opts.AllowedDomains, domain)
}

// actionPathDomain returns the <domain> of a projects/<domain>/… path
// (relative to root), or "" for any other path.
func actionPathDomain(rel string) string {
	parts := strings.Split(filepath.ToSlash(filepath.Clean(rel)), "/")
	if len(parts) >= 3 && parts[0] == "projects" {
		return parts[1]
	}
	return ""
}

// ApplyResult summarizes what the executor did. Returned even on
// partial failures so callers can log "wrote 2 of 3 actions; failed on
// path X (reason Y)" instead of "error".
type ApplyResult struct {
	Applied []string // Paths actually written to disk
	Skipped []string // Paths skipped due to DryRun or no-op equivalence
	Errors  []string // Per-action failure messages, formatted for logs
	// Refused holds creates turned away because the page exists; their
	// text is saved under output/refused-pages/.
	Refused []WikiAction
}

// applyWikiActions processes an envelope's actions in order, applying
// file writes through the kb-root sandbox and recording per-action
// outcomes. The function returns an error only on catastrophic
// failure; per-action errors land in result.Errors so the caller can
// decide whether to roll back or accept the partial result.
//
// Phase 4C: after the WikiAction list, Meta actions execute in order.
// Meta failures land in result.Errors like wiki actions; a bad meta
// op does not prevent earlier wiki actions from sticking on disk.
// decayCandidateMarker is the prefix of the HTML comment dream appends to
// flag a stale-but-not-deleted article. The date suffix varies, so callers
// match on the prefix to test presence.
const decayCandidateMarker = "<!-- decay-candidate"

// decayStaleDays is the age threshold the decay-candidate marker asserts:
// the marker means "this article's `updated:` is more than this many days
// old and it has no inbound/outbound links — a deletion candidate." It is
// the same window dreamStaleCandidates uses to build the STALE list it
// hands the model. The executor refuses a decay-marker append on any doc
// younger than this, so a model that ignores the (often empty) STALE list
// cannot mass-mismark fresh docs — the 2026-06-03 scriptorium incident
// stamped 114 markers, every one on a doc updated <60 days prior.
const decayStaleDays = 60

// targetIsFreshForDecay reports whether the file at abs is too recently
// `updated:` to be a legitimate decay candidate — i.e. its date is within
// decayStaleDays of now. A marker on such a doc is self-contradictory.
//
// Fail-open on uncertainty: a missing file, unparseable frontmatter, or an
// absent/malformed `updated:` returns false (NOT fresh), so the marker is
// allowed through and the B3 idempotency guard still applies. We only
// block when we can prove the doc is fresh. The date comparison mirrors
// dreamStaleCandidates exactly (parse "2006-01-02", compare to a
// now-decayStaleDays cutoff) so the executor guard and the prompt's STALE
// list never disagree about which side of the line a doc sits on.
func targetIsFreshForDecay(abs string) bool {
	raw, err := os.ReadFile(abs)
	if err != nil {
		return false
	}
	fm, err := parseFrontmatter(raw)
	if err != nil || fm == nil {
		return false
	}
	updated := stringFromAny(fm.Updated)
	if updated == "" {
		return false
	}
	t, err := time.Parse("2006-01-02", updated)
	if err != nil {
		return false
	}
	cutoff := time.Now().AddDate(0, 0, -decayStaleDays)
	// Fresh ⇔ not stale, and "stale" is defined identically to
	// dreamStaleCandidates: t.Before(cutoff). This guard is its exact
	// complement (!t.Before), computed from the same time.Now()-derived
	// cutoff, so the executor and the prompt's STALE list can never
	// disagree about which side of the line a doc sits on — including the
	// sub-day boundary, which both inherit from time.Now()'s time-of-day.
	return !t.Before(cutoff)
}

// updateFrontmatterAllowlist is the set of frontmatter keys a blind
// consumer (dream, via ApplyOptions.ProtectProvenance) may write through
// op=update_frontmatter. Everything else — provenance (sources,
// source_url, source_path, created), identity (title, type, domain, id),
// and any unknown key — is dropped, because the model that proposed it
// never saw the file's body and cannot have a grounded value for it. The
// schema only ever asks dream for a date bump; this keeps it to that plus
// light triage metadata.
var updateFrontmatterAllowlist = map[string]bool{
	"updated":    true,
	"reviewed":   true,
	"status":     true,
	"confidence": true,
	"decay":      true,
	"tags":       true,
	"related":    true,
}

// filterProvenanceKeys splits an update_frontmatter merge map into the
// keys safe for a blind consumer to write and the keys dropped for being
// outside updateFrontmatterAllowlist. Order of dropped keys is sorted so
// log lines are deterministic.
func filterProvenanceKeys(m map[string]any) (kept map[string]any, dropped []string) {
	kept = make(map[string]any, len(m))
	for k, v := range m {
		if updateFrontmatterAllowlist[k] {
			kept[k] = v
			continue
		}
		dropped = append(dropped, k)
	}
	sort.Strings(dropped)
	return kept, dropped
}

// entityWriterApplyOptions is the executor policy for every envelope
// consumer that writes entities from a source OTHER than the doc it may
// touch — dream (blind metadata), session-mine, codex-mine, assess,
// project extract, and deep extract. For all of them op=create means "add
// a new entity," never "overwrite an existing curated doc," so
// AllowOverwrite stays off; ProtectProvenance stops a stray
// update_frontmatter from rewriting sources/created/title.
//
// pass-2 absorb is the ONLY consumer that opts into AllowOverwrite: it
// regenerates an entity page from that page's own full source, so
// replacing the stale version is the intended operation. Every other
// consumer writes from a secondary source and must not clobber. A
// copy-pasted AllowOverwrite:true on session-mine caused the 2026-06-03
// master-doc gutting — it overwrote a 14-study research hub with a
// session-grounded reconstruction. deep was the last create-only consumer
// still carrying the permissive literal: it inlines a project directory's
// files (so it is content-visible for its *source*) but is blind to any
// existing KB doc it might collide with by slug, so AllowOverwrite would
// silently clobber the first dir's entity with a second dir's on a slug
// collision. It joins this policy too. Naming it here keeps the next
// consumer from re-introducing the default.
func entityWriterApplyOptions() ApplyOptions {
	return ApplyOptions{SanitizeContent: true, ProtectProvenance: true, StampDates: true}
}

func applyWikiActions(root string, env WikiActionEnvelope, opts ApplyOptions) (ApplyResult, error) {
	res := ApplyResult{}
	if root == "" {
		return res, errors.New("apply wiki actions: empty root")
	}
	// Content robustness seam — runs before the action loop so it sits
	// at the same centralized boundary as the path guards
	// (validateActionPath) below. env is a by-value copy; mutating it
	// here never escapes to the caller. Opt-in via SanitizeContent.
	if opts.SanitizeContent {
		sanitizeEnvelopeContent(&env, opts.ValidFactIDs)
		clampEnvelopeFrontmatter(&env, root)
		// envelope-sanitization-unification-analysis.md recommends
		// defaulting the unknown-top-dir remap on, gated behind the same
		// opt-in, "revisit after a KB-wide dry run". The 2026-05-16 sync
		// confirmed the loss empirically: local models invented
		// debugging/, todo/, github-issues/ tops and three mined
		// entities were rejected outright. A hallucinated top dir loses
		// the entity for ANY caller, not just pass-2; the remap re-homes
		// it under wiki/ and re-validates through the same gate (so
		// absolute/traversal/underscore paths stay hard rejections).
		opts.RemapUnknownTopToWiki = true
	}
	for i, a := range env.Actions {
		abs, err := resolveActionPath(root, i, &a, opts)
		if err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("action[%d] %s %q: %v", i, a.Op, a.Path, err))
			continue
		}
		if d := actionPathDomain(a.Path); d != "" && !domainAllowed(opts, d) {
			res.Errors = append(res.Errors, fmt.Sprintf("action[%d] %s %q: domain %q outside this run's scope", i, a.Op, a.Path, d))
			continue
		}
		switch a.Op {
		case "create":
			applyCreateAction(&res, i, abs, a, opts)
		case "append":
			applyAppendAction(&res, i, abs, a, opts)
		case "replace_section":
			applyReplaceSectionAction(&res, i, abs, a, opts)
		case "update_frontmatter":
			applyUpdateFrontmatterAction(&res, i, abs, a, opts)
		default:
			res.Errors = append(res.Errors, fmt.Sprintf("action[%d] unknown op %q (path=%q)", i, a.Op, a.Path))
		}
	}
	if !opts.DryRun {
		saveRefusedPages(root, res.Refused)
	}
	for i, m := range env.Meta {
		rolling := m.Op == "rolling_memory_append"
		if rolling && strings.TrimSpace(m.Content) == "" {
			// A blank note is how some models say "nothing to add" (all 17
			// domain-less notes in 32 replayed sessions, 2026-12-22). It
			// carries nothing, so it is not an error.
			continue
		}
		if err := applyMetaAction(root, m, opts); err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("meta[%d] %s: %v", i, m.Op, err))
			if rolling && !opts.DisallowMetaRolling {
				// This one had text, and nothing retries it.
				addRunStat("rolling_notes_dropped", 1)
				recordDegradedMsg("rolling memory", fmt.Sprintf("note dropped: %v", err))
			}
			continue
		}
		res.Applied = append(res.Applied, metaActionLabel(m))
	}
	return res, nil
}

// resolveActionPath validates the action's path, optionally re-homing a
// hallucinated top dir under wiki/. Mutates a.Path on remap so the
// caller's logging reflects where the write actually landed.
func resolveActionPath(root string, i int, a *WikiAction, opts ApplyOptions) (string, error) {
	abs, err := validateActionPath(root, a.Path)
	if err != nil && opts.RemapUnknownTopToWiki && errors.Is(err, errUnknownTopDir) {
		// Model invented a top dir (e.g. "middleware/"). Re-home the
		// page under wiki/ rather than losing the entity. The remap
		// is re-validated through the same gate, so absolute/
		// traversal/underscore paths (which failed above with a
		// different error and never reach here) cannot slip in.
		remapped := filepath.Join("wiki", a.Path)
		if rabs, rerr := validateActionPath(root, remapped); rerr == nil {
			logMsg("envelope", "action[%d] %s: remapped out-of-bounds path %q -> %q", i, a.Op, a.Path, remapped)
			abs, err, a.Path = rabs, nil, remapped
		}
	}
	return abs, err
}

// bodyAfterFrontmatter returns the markdown body that follows a leading YAML
// frontmatter block (trimmed), or the whole content trimmed when there is no
// frontmatter. Mirrors parseFrontmatter's boundary detection. Used to spot
// frontmatter-only / blank pages before they hit disk.
func bodyAfterFrontmatter(content string) string {
	s := content
	if strings.HasPrefix(s, "---") {
		if idx := strings.Index(s[3:], "\n---"); idx >= 0 {
			after := s[3+idx+len("\n---"):] // past the closing fence's leading "\n---"
			// Drop the remainder of the closing fence line; body follows.
			if _, body, ok := strings.Cut(after, "\n"); ok {
				return strings.TrimSpace(body)
			}
			return "" // closing fence with nothing after it
		}
	}
	return strings.TrimSpace(s)
}

// envelopeAllBodyless reports whether every action in the envelope carries an
// empty body (blank, or frontmatter with nothing after it). Such an envelope
// parses cleanly and satisfies wikiEnvelopeSchema — `content` is optional there
// and unconstrained — but applyWikiActions refuses every action in it, so the
// entity is silently dropped. That is the 2026-08-10 MiniMax M3 failure mode:
// `minItems:1` closed the empty-"{}" escape, and the model answered with
// schema-valid frontmatter-only stubs instead. Callers treat it like a parse
// failure and burn a corrective retry rather than accepting the drop.
//
// An envelope with no actions at all is NOT bodyless by this definition —
// parseEnvelope already rejects that case with its own error.
func envelopeAllBodyless(env WikiActionEnvelope) bool {
	if len(env.Actions) == 0 {
		return false
	}
	for _, a := range env.Actions {
		if bodyAfterFrontmatter(a.Content) != "" {
			return false
		}
	}
	return true
}

// applyCreateAction writes a new page; an existing file is an error
// unless the consumer opted into AllowOverwrite (only pass-2 absorb —
// see entityWriterApplyOptions).
func applyCreateAction(res *ApplyResult, i int, abs string, a WikiAction, opts ApplyOptions) {
	// Refuse to materialize an empty page. A `create` whose content is blank
	// or frontmatter-only is never useful — it's the fingerprint of a model
	// emitting a stub (the frontmatter-only wiki articles in the KB trace
	// here). Record it so the bad action surfaces in res.Errors instead of
	// littering the KB with body-less pages that qmd then indexes.
	if bodyAfterFrontmatter(a.Content) == "" {
		res.Errors = append(res.Errors, fmt.Sprintf("action[%d] create %q: refusing empty page (no body after frontmatter)", i, a.Path))
		return
	}
	if _, err := os.Stat(abs); err == nil {
		if !opts.AllowOverwrite {
			res.Errors = append(res.Errors, fmt.Sprintf("action[%d] create %q: file exists and AllowOverwrite=false", i, a.Path))
			res.Refused = append(res.Refused, a)
			return
		}
		if opts.OverwriteSource != "" && !pageOwnedBySource(abs, opts.OverwriteSource) {
			res.Errors = append(res.Errors, fmt.Sprintf("action[%d] create %q: file exists and its sources do not include %s — refusing to replace a page written from another source", i, a.Path, filepath.Base(opts.OverwriteSource)))
			return
		}
	}
	if opts.StampDates {
		a.Content = stampCreateDates(i, abs, a, time.Now().UTC().Format(time.DateOnly))
	}
	a.Content = carryOnOverwrite(i, abs, a.Content, opts)
	if opts.DryRun {
		res.Skipped = append(res.Skipped, a.Path)
		return
	}
	if err := writeFileAtomic(abs, []byte(a.Content), 0o644); err != nil {
		res.Errors = append(res.Errors, fmt.Sprintf("action[%d] create %q: %v", i, a.Path, err))
		return
	}
	res.Applied = append(res.Applied, a.Path)
}

// carryRelatedOnOverwrite keeps an existing page's related: links when a
// create replaces it. Pass-2 re-absorb regenerates a page from its source
// and used to drop every link added since, by other writers or by hand:
// ~3.5k links to live articles in the reference KB over seven months.
// The result is the existing entries, then the new page's entries not
// already present (compared case- and separator-insensitively). Dead
// links are left for `link --fix-broken`. The new page's related: style
// (flow or block) is kept; a page with no related: gets a flow line.
//
// Limits: a scalar related: value (old or new) is not merged and the new
// page wins as before; rendered lines use LF, so a CRLF page from the
// model gets LF in its related region. A regenerated page can no longer
// prune a link by omitting it.
func carryRelatedOnOverwrite(who string, existing []byte, content string) string {
	old, err := parseFrontmatter(existing)
	if err != nil || old == nil {
		return content
	}
	oldEntries, ok := relatedStrings(old.Related)
	if !ok || len(oldEntries) == 0 {
		return content
	}
	span, err := frontmatterSpan(content)
	if err != nil {
		return content
	}
	lines := strings.Split(content[span.YAMLStart:span.YAMLEnd], "\n")
	start, end := relatedRegion(lines)
	var newEntries []string
	if start >= 0 {
		var parsed map[string]any
		if err := yaml.Unmarshal([]byte(strings.Join(lines[start:end], "\n")), &parsed); err != nil {
			return content // unparseable: leave it to the clamp/lint seams
		}
		if newEntries, ok = relatedStrings(parsed["related"]); !ok && parsed["related"] != nil {
			return content
		}
	}
	key := func(e string) string {
		inner, _ := relatedEntryInner(e)
		return strings.Map(func(r rune) rune {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				return unicode.ToLower(r)
			}
			return -1
		}, inner)
	}
	newKeys := map[string]bool{}
	for _, e := range newEntries {
		newKeys[key(e)] = true
	}
	carried := 0
	merged := make([]string, 0, len(oldEntries)+len(newEntries))
	seen := map[string]bool{}
	for _, e := range oldEntries {
		// Comma-split fragments ("[[A", "B]]") are lint debris; never resurrect them.
		inner, _ := relatedEntryInner(e)
		if k := key(e); k != "" && !seen[k] && bracketsBalanced(inner) {
			seen[k] = true
			merged = append(merged, e)
			if !newKeys[k] {
				carried++
			}
		}
	}
	if carried == 0 {
		return content // nothing the new page lacks
	}
	for _, e := range newEntries {
		if k := key(e); k != "" && !seen[k] {
			seen[k] = true
			merged = append(merged, e)
		}
	}
	var rendered []string
	if start >= 0 {
		rendered = renderRelatedLines(lines[start:end], merged)
	} else {
		quoted := make([]string, 0, len(merged))
		for _, e := range merged {
			quoted = append(quoted, relatedYAMLQuote(e))
		}
		rendered = []string{"related: [" + strings.Join(quoted, ", ") + "]"}
		// Insert before the trailing empty element left by the YAML's final newline.
		start, end = len(lines), len(lines)
		if start > 0 && lines[start-1] == "" {
			start, end = start-1, start-1
		}
	}
	out := slices.Concat(lines[:start], rendered, lines[end:])
	logMsg("envelope", "%s: kept %d related link(s) the overwrite would have dropped", who, carried)
	return content[:span.YAMLStart] + strings.Join(out, "\n") + content[span.YAMLEnd:]
}

// stampCreateDates applies ApplyOptions.StampDates to one create:
// created and updated become today, except that a create replacing an
// existing file keeps that file's created. Each value it replaces is
// logged, so a model that keeps inventing dates shows up in the sync log.
func stampCreateDates(i int, abs string, a WikiAction, today string) string {
	if !strings.HasPrefix(a.Content, "---") {
		return a.Content
	}
	fm, err := parseFrontmatter([]byte(a.Content))
	if err != nil {
		return a.Content
	}
	created := today
	if existing, err := os.ReadFile(abs); err == nil {
		if old, err := parseFrontmatter(existing); err == nil && stringFromAny(old.Created) != "" {
			created = stringFromAny(old.Created)
		}
	}
	content := a.Content
	for _, kv := range [...]struct{ key, want, have string }{
		{"created", created, stringFromAny(fm.Created)},
		{"updated", today, stringFromAny(fm.Updated)},
	} {
		if kv.have == kv.want {
			continue
		}
		content = setFrontmatterScalar(content, kv.key, kv.want)
		if kv.have != "" {
			logMsg("envelope", "action[%d] create %q: %s %s → %s (dates on this path are not the model's to choose)", i, a.Path, kv.key, kv.have, kv.want)
		}
	}
	return content
}

// applyAppendAction appends to an existing page, promoting to create
// when the target is missing.
func applyAppendAction(res *ApplyResult, i int, abs string, a WikiAction, opts ApplyOptions) {
	// Decay-marker guards run BEFORE the dry-run gate so a
	// `dream --dry-run` surfaces the refusal too (both are
	// read-only). dream re-proposes a decay append blind to the
	// target's age and to any prior marker, so two failure modes
	// are gated here:
	//   1. Idempotency (B3): the file already carries a marker — a
	//      second pass would double-stamp. Skip.
	//   2. Staleness: the marker asserts the doc is >decayStaleDays
	//      old, but its `updated:` is within that window, so the
	//      marker is self-contradictory. A model that ignored the
	//      (often empty) STALE list mass-mismarked 114 fresh docs
	//      on 2026-06-03. Refuse so the executor, not the prompt,
	//      is the guarantee.
	if strings.Contains(a.Content, decayCandidateMarker) {
		if existing, rerr := os.ReadFile(abs); rerr == nil && strings.Contains(string(existing), decayCandidateMarker) {
			logMsg("envelope", "action[%d] append: %s already has a decay marker, skipping", i, a.Path)
			res.Skipped = append(res.Skipped, a.Path)
			return
		}
		if targetIsFreshForDecay(abs) {
			logMsg("envelope", "action[%d] append: %s updated within %dd — refusing decay marker on a fresh doc", i, a.Path, decayStaleDays)
			res.Skipped = append(res.Skipped, a.Path)
			return
		}
	}
	if opts.DryRun {
		res.Skipped = append(res.Skipped, a.Path)
		return
	}
	if err := appendToFile(abs, a.Content); err != nil {
		// Model picked the wrong op for a new file. The intent
		// ("this content belongs at this path") is still
		// satisfiable — promote to create rather than losing
		// the generation. Layer-1 path validation already ran,
		// so this can never resurrect a _-prefixed write.
		if errors.Is(err, fs.ErrNotExist) {
			// An append is a fragment ("## 2026-09-27 — …"); written as
			// is it becomes a page lint, the index and the link graph all
			// reject for want of frontmatter.
			content := a.Content
			if !strings.HasPrefix(content, "---") {
				content = scaffoldFrontmatter(a.Path, time.Now()) + strings.TrimLeft(content, "\n")
			}
			if werr := writeFileAtomic(abs, []byte(content), 0o644); werr != nil {
				res.Errors = append(res.Errors, fmt.Sprintf("action[%d] append→create %q: %v", i, a.Path, werr))
				return
			}
			logMsg("envelope", "action[%d] append target missing, promoted to create: %s", i, a.Path)
			res.Applied = append(res.Applied, a.Path)
			return
		}
		res.Errors = append(res.Errors, fmt.Sprintf("action[%d] append %q: %v", i, a.Path, err))
		return
	}
	res.Applied = append(res.Applied, a.Path)
}

// applyReplaceSectionAction swaps one heading's section body.
func applyReplaceSectionAction(res *ApplyResult, i int, abs string, a WikiAction, opts ApplyOptions) {
	if a.Heading == "" {
		res.Errors = append(res.Errors, fmt.Sprintf("action[%d] replace_section %q: heading required", i, a.Path))
		return
	}
	if opts.DryRun {
		res.Skipped = append(res.Skipped, a.Path)
		return
	}
	if err := replaceSection(abs, a.Heading, a.Content); err != nil {
		res.Errors = append(res.Errors, fmt.Sprintf("action[%d] replace_section %q: %v", i, a.Path, err))
		return
	}
	res.Applied = append(res.Applied, a.Path)
}

// applyUpdateFrontmatterAction merges frontmatter keys, dropping
// provenance/identity fields for ProtectProvenance consumers.
func applyUpdateFrontmatterAction(res *ApplyResult, i int, abs string, a WikiAction, opts ApplyOptions) {
	if len(a.Frontmatter) == 0 {
		res.Errors = append(res.Errors, fmt.Sprintf("action[%d] update_frontmatter %q: empty frontmatter map", i, a.Path))
		return
	}
	updates := a.Frontmatter
	if opts.OverwriteSource != "" {
		// Ownership is read from sources:. Letting the same envelope
		// rewrite sources: and then create over the page would make
		// the OverwriteSource gate self-granting.
		if _, has := updates["sources"]; has {
			logMsg("envelope", "action[%d] update_frontmatter %s: dropped sources (ownership field)", i, a.Path)
			cp := make(map[string]any, len(updates))
			for k, v := range updates {
				if k != "sources" {
					cp[k] = v
				}
			}
			updates = cp
			if len(updates) == 0 {
				res.Skipped = append(res.Skipped, a.Path)
				return
			}
		}
	}
	if opts.ProtectProvenance {
		kept, dropped := filterProvenanceKeys(updates)
		if len(dropped) > 0 {
			logMsg("envelope", "action[%d] update_frontmatter %s: dropped non-allowlisted key(s) %v", i, a.Path, dropped)
		}
		if len(kept) == 0 {
			// Nothing left to write — the model only tried to touch
			// provenance/identity fields. Treat as a no-op, not an error.
			res.Skipped = append(res.Skipped, a.Path)
			return
		}
		updates = kept
	}
	if related, has := updates["related"]; has {
		if repaired, notes := repairRelatedValue(related, nil); len(notes) > 0 {
			logMsg("envelope", "action[%d] update_frontmatter %s: %s", i, a.Path, strings.Join(notes, "; "))
			cp := maps.Clone(updates) // shared with the caller's envelope
			cp["related"] = repaired
			updates = cp
		}
	}
	if opts.DryRun {
		res.Skipped = append(res.Skipped, a.Path)
		return
	}
	if err := updateFrontmatter(abs, updates); err != nil {
		res.Errors = append(res.Errors, fmt.Sprintf("action[%d] update_frontmatter %q: %v", i, a.Path, err))
		return
	}
	res.Applied = append(res.Applied, a.Path)
}

// allowedDomainsForRoot resolves the domain set the executor accepts
// for rolling_memory_append. We pull from scribe.yaml + universal
// domains so a model can't invent a new directory by mis-spelling a
// domain.
// kbDomainList is allowedDomainsForRoot as an ordered list (configured
// domains first, then the universal ones) for prompts and schemas.
func kbDomainList(root string) []string {
	if cfg := loadConfig(root); cfg != nil {
		return cfg.AllDomains()
	}
	return append([]string(nil), universalDomains...)
}

func allowedDomainsForRoot(root string) map[string]bool {
	out := map[string]bool{}
	cfg := loadConfig(root)
	if cfg != nil {
		for _, d := range cfg.AllDomains() {
			out[d] = true
		}
	} else {
		for _, d := range universalDomains {
			out[d] = true
		}
	}
	return out
}

// validRollingTargets is the historical closed set of rolling-memory
// targets the executor will write. Kept as a fallback when no scribe
// config is loaded (tests, dry-run from a non-KB cwd); runtime
// production uses allowedRollingTargetsForRoot to honor the user's
// `meta.rolling_targets:` list.
var validRollingTargets = map[string]bool{
	"learnings":     true,
	"decisions-log": true,
}

// allowedRollingTargetsForRoot returns the effective rolling-target
// allow-list for a KB. Loads the scribe config; falls back to the
// historical pair when the config is missing or contains no
// rolling_targets entries (defensive — applyMetaDefaults already
// fills the default).
func allowedRollingTargetsForRoot(root string) map[string]bool {
	cfg := loadConfig(root)
	if cfg != nil && len(cfg.Meta.RollingTargets) > 0 {
		out := make(map[string]bool, len(cfg.Meta.RollingTargets))
		for _, t := range cfg.Meta.RollingTargets {
			out[t] = true
		}
		return out
	}
	return validRollingTargets
}

// applyMetaAction routes one MetaAction to the appropriate handler.
// All paths are constructed inside the executor so a model can never
// name a free-form target. Returns an error per action; the caller
// records it without aborting the rest of the envelope.
func applyMetaAction(root string, m MetaAction, opts ApplyOptions) error {
	switch m.Op {
	case "log_append":
		return applyMetaLogAppend(root, m, opts)
	case "sessions_log_append":
		// Accepted for compatibility (prompts and local models still emit
		// it) but never applied: Go records the session it actually mined
		// (recordSessionProcessed), so a transcript cannot mark OTHER
		// session ids as processed and get them skipped forever.
		return nil
	case "rolling_memory_append":
		if opts.DisallowMetaRolling {
			return errors.New("rolling_memory_append: not permitted for this consumer")
		}
		if !domainAllowed(opts, m.Domain) {
			return fmt.Errorf("rolling_memory_append: domain %q outside this run's scope", m.Domain)
		}
		return applyMetaRollingAppend(root, m, opts)
	default:
		return fmt.Errorf("unknown meta op %q", m.Op)
	}
}

// metaActionLabel returns a short string suitable for logging which
// meta op landed. Avoids dumping the full Content field for rolling
// memory writes (which can be a multi-line paragraph).
func metaActionLabel(m MetaAction) string {
	switch m.Op {
	case "log_append":
		return "meta:log_append"
	case "sessions_log_append":
		return "meta:sessions_log_append:" + m.SessionID
	case "rolling_memory_append":
		return "meta:rolling_memory_append:" + m.Domain + "/" + m.Target
	default:
		return "meta:" + m.Op
	}
}

// applyMetaLogAppend appends one line to <root>/log.md, creating the
// file if absent. The dream cycle's Phase 5 wrap-up uses this; the
// session-mine path also adds a single line per processed session so
// the cron log has a chronological record of where time went.
//
// The model's input is one logical line; the executor strips embedded
// CRLFs and adds a trailing \n so subsequent appends start on a new
// line even if the model forgot.
// maxLogLineBytes caps one model-written log.md line.
const maxLogLineBytes = 1000

// sanitizeLogLine makes a model-written line safe to append to log.md as
// exactly one line: every control character (CR, LF, tab, ESC, …) and the
// Unicode line/paragraph separators (U+2028, U+2029) become a space, and
// the result is trimmed and capped. A raw CR or ESC would otherwise forge
// or hide entries when the log is viewed in a terminal.
func sanitizeLogLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == 0x2028 || r == 0x2029 {
			return ' '
		}
		return r
	}, s)
	return truncateBytes(strings.TrimSpace(s), maxLogLineBytes)
}

func applyMetaLogAppend(root string, m MetaAction, opts ApplyOptions) error {
	line := sanitizeLogLine(m.Line)
	if line == "" {
		return errors.New("log_append: empty line")
	}
	if opts.DryRun {
		return nil
	}
	logPath := filepath.Join(root, "log.md")
	// log.md is push-reachable: a committed symlink would turn every
	// session-mine and dream run into an append on a host file.
	if fi, err := os.Lstat(logPath); err == nil && !fi.Mode().IsRegular() {
		return fmt.Errorf("log_append: %s is not a regular file", logPath)
	}
	if symlinkEscapes(root, logPath) {
		return fmt.Errorf("log_append: %s resolves outside the KB", logPath)
	}
	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("open log.md: %w", err)
	}
	defer f.Close()
	if _, err := fmt.Fprintln(f, line); err != nil {
		return fmt.Errorf("write log.md: %w", err)
	}
	return nil
}

// appendSessionsLogEntry is the single Go-side writer of a mined
// session's entry in wiki/_sessions_log.json, behind
// recordSessionProcessed; applyMetaAction does not route the model's
// sessions_log_append here (Go is the only writer). Centralizing this in
// Go gives a per-file lock against concurrent session-mine goroutines.
// mark is the watermark (session_watermark.go); a zero mark means unknown.
// sessionsLogEntry keeps an existing higher watermark.
func appendSessionsLogEntry(root string, m MetaAction, mark mineMark, opts ApplyOptions) error {
	if m.SessionID == "" {
		return errors.New("sessions_log_append: session_id required")
	}
	if opts.DryRun {
		return nil
	}
	ts := m.Timestamp
	if ts == "" {
		ts = time.Now().UTC().Format(time.RFC3339)
	}
	path := filepath.Join(root, "wiki", "_sessions_log.json")
	sessionsLogMu.Lock()
	defer sessionsLogMu.Unlock()
	if !fileExists(path) {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return fmt.Errorf("mkdir wiki: %w", err)
		}
		if err := os.WriteFile(path, []byte(`{"processed": {}, "last_scan": null}`+"\n"), 0o644); err != nil {
			return fmt.Errorf("init sessions log: %w", err)
		}
	}
	return updateJSONFile(path, func(data map[string]any) {
		processed, _ := data["processed"].(map[string]any)
		if processed == nil {
			processed = map[string]any{}
		}
		processed[m.SessionID] = sessionsLogEntry(processed[m.SessionID], ts, mark)
		data["processed"] = processed
	})
}

// applyMetaRollingAppend appends one paragraph to a per-domain rolling
// memory file (projects/<domain>/<target>.md). Domain must be in the
// KB's allow-list and target must be in validRollingTargets. The
// executor creates the file with a minimal frontmatter when absent so
// the model never has to name the path.
//
// Concurrency: rolling-memory writes share rollingMemoryMu — multiple
// session-mine goroutines targeting the same file serialize through
// the lock.
func applyMetaRollingAppend(root string, m MetaAction, opts ApplyOptions) error {
	if m.Domain == "" {
		return errors.New("rolling_memory_append: domain required")
	}
	if m.Target == "" {
		return errors.New("rolling_memory_append: target required")
	}
	allowedTargets := allowedRollingTargetsForRoot(root)
	if !allowedTargets[m.Target] {
		keys := make([]string, 0, len(allowedTargets))
		for k := range allowedTargets {
			keys = append(keys, k)
		}
		return fmt.Errorf("rolling_memory_append: target %q not in {%s}", m.Target, strings.Join(keys, ", "))
	}
	if !allowedDomainsForRoot(root)[m.Domain] {
		return fmt.Errorf("rolling_memory_append: domain %q not in scribe.yaml domains", m.Domain)
	}
	content := strings.TrimRight(m.Content, "\n")
	if content == "" {
		return errors.New("rolling_memory_append: empty content")
	}
	if opts.DryRun {
		return nil
	}
	// Both segments passed an allowlist, but the allowlists come from a
	// repo-controlled scribe.yaml; run the joined path through the same
	// gate every other action path takes (no traversal, inside projects/).
	path, err := validateActionPath(root, filepath.Join("projects", m.Domain, m.Target+".md"))
	if err != nil {
		return fmt.Errorf("rolling_memory_append: %w", err)
	}
	rollingMemoryMu.Lock()
	defer rollingMemoryMu.Unlock()
	if !fileExists(path) {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return fmt.Errorf("mkdir project dir: %w", err)
		}
		fm := rollingFileFrontmatter(m.Domain, m.Target)
		if err := os.WriteFile(path, []byte(fm), 0o644); err != nil {
			return fmt.Errorf("init rolling file: %w", err)
		}
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("open rolling file: %w", err)
	}
	defer f.Close()
	if _, err := fmt.Fprintf(f, "\n%s\n", content); err != nil {
		return fmt.Errorf("write rolling file: %w", err)
	}
	return nil
}

// scaffoldFrontmatter returns complete, lint-valid frontmatter for a page
// created from a bare fragment at rel. A projects/<p>/learnings.md or
// decisions-log.md gets the rolling-file block; any other page gets its
// directory's canonical type (research where there is none) and a title
// made from its file name. domain is general, which every KB accepts.
func scaffoldFrontmatter(rel string, now time.Time) string {
	parts := strings.Split(filepath.ToSlash(filepath.Clean(rel)), "/")
	stem := strings.TrimSuffix(parts[len(parts)-1], ".md")
	if len(parts) == 3 && parts[0] == "projects" && dropValidRollingTargets[stem] {
		return rollingFrontmatter(titleCaseDashed(parts[1])+" "+titleCaseDashed(stem), "general", parts[1], now)
	}
	typ, ok := dirCanonicalType[parts[0]]
	if !ok {
		typ = "research"
	}
	authority := defaultAuthorityForType(typ)
	if authority == "" {
		authority = "contextual"
	}
	today := now.Format(time.DateOnly)
	return fmt.Sprintf(
		"---\ntitle: %q\ntype: %s\ncreated: %s\nupdated: %s\ndomain: general\nconfidence: medium\ntags: []\nrelated: []\nsources: []\nauthority: %s\n---\n\n",
		titleCaseDashed(stem), typ, today, today, authority,
	)
}

// rollingFileFrontmatter returns complete, lint-valid frontmatter for a
// rolling memory file (projects/<domain>/<target>.md), matching the
// convention `scribe init` and existing rolling files use. This must be
// complete, not minimal — the old block emitted `type: article` (not in
// validTypes) plus only 4 keys, so every auto-created rolling file
// failed lint on BOTH "invalid type" and "missing required fields" the
// moment it was created. Two correctness anchors:
//
//   - type: project — projects/ is its canonical home (dirCanonicalType),
//     it is what existing rolling files carry and what
//     clampEnvelopeFrontmatter / lint --fix would assign, so the
//     auto-create path stays consistent with both seams.
//   - all of title/type/created/updated/domain/confidence/tags/related/
//     sources present so validateFile passes immediately. domain is
//     pre-validated by the caller (allowedDomainsForRoot), so it is
//     always a valid value here.
func rollingFileFrontmatter(domain, target string) string {
	return rollingFrontmatter(titleCaseDashed(domain)+" "+titleCaseDashed(target), domain, domain, time.Now())
}

func rollingFrontmatter(title, domain, tag string, now time.Time) string {
	today := now.Format(time.DateOnly)
	return fmt.Sprintf(
		"---\ntitle: %q\ntype: project\ncreated: %s\nupdated: %s\ndomain: %s\nconfidence: medium\nrolling: true\ntags: [rolling-memory, %s]\nrelated: []\nsources: []\nauthority: contextual\n---\n\n",
		title, today, today, domain, tag,
	)
}

// titleCaseDashed upper-cases the first rune of each dash-separated word
// ("decisions-log" → "Decisions Log", "enaia" → "Enaia"), matching the
// existing rolling-file title style ("Sposal Decisions Log").
func titleCaseDashed(s string) string {
	parts := strings.Split(s, "-")
	for i, p := range parts {
		if p != "" {
			parts[i] = strings.ToUpper(p[:1]) + p[1:]
		}
	}
	return strings.Join(parts, " ")
}

var (
	sessionsLogMu   gosync.Mutex
	rollingMemoryMu gosync.Mutex
)

// validateActionPath rejects anything that would escape the KB root or
// land outside a known wiki directory. The path the model emits is
// always relative to root; an absolute path or `..` traversal is a
// red flag and gets refused.
//
// We don't follow symlinks: filepath.Clean handles `..` and the
// allowed-prefix check pins the result to a wiki dir. Symlinks
// pointing outside would still resolve transparently when the file
// gets written — that's fine because the user is the one who placed
// the symlink in their KB and has accepted that trust boundary.
func validateActionPath(root, rel string) (string, error) {
	if rel == "" {
		return "", errors.New("empty path")
	}
	if filepath.IsAbs(rel) {
		return "", errors.New("absolute paths refused (must be relative to KB root)")
	}
	cleaned := filepath.Clean(rel)
	// Reject explicit traversal. filepath.Clean turns "a/../b" into
	// "b" but leaves leading ".." alone — the only way to escape.
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", fmt.Errorf("path traverses outside KB root: %q", rel)
	}
	// Reject scribe-generated artifacts. Every underscore-prefixed
	// file in the KB is derived — regenerated by `scribe index`,
	// `backlinks`, `stale build`, `sections build`, `contextualize`,
	// or the absorb-log writer. A model has no legitimate reason to
	// author one, and a model `append` onto an existing generated
	// file (e.g. _absorb_log.json) silently corrupts it: the JSON
	// parser then aborts the whole absorb phase every run until the
	// file is hand-repaired. Block at the gate so the bad action is
	// recorded in res.Errors instead of mutating disk. Checked on the
	// basename so _-files in any wiki subdir are caught.
	if strings.HasPrefix(filepath.Base(cleaned), "_") {
		return "", fmt.Errorf("path %q targets a scribe-generated artifact (underscore-prefixed); models must not write these", rel)
	}
	// Reject the doubled markdown extension. A page never legitimately ends
	// in ".md.md" — it's the fingerprint of a filename being fed back in as
	// a title (a KB README → article "readme.md" → "readme.md.md"). The
	// primary fix stops the KB from re-ingesting itself; this gate ensures
	// the malformed name surfaces as a recorded error for ANY source instead
	// of silently materializing a duplicate page.
	if strings.HasSuffix(strings.ToLower(filepath.Base(cleaned)), ".md.md") {
		return "", fmt.Errorf("path %q has a doubled .md extension (malformed — likely a filename used as a title)", rel)
	}
	abs := filepath.Join(root, cleaned)
	// Walk the wiki dirs and accept the path if it's rooted in any.
	parts := strings.SplitN(cleaned, string(os.PathSeparator), 2)
	top := parts[0]
	for _, allowed := range wikiDirs {
		if top == allowed {
			if symlinkEscapes(root, abs) {
				return "", fmt.Errorf("path %q resolves outside the KB through a symlink", rel)
			}
			return abs, nil
		}
	}
	return "", fmt.Errorf("path %q is outside known wiki dirs (%s): %w", rel, strings.Join(wikiDirs, ", "), errUnknownTopDir)
}

// symlinkEscapes reports whether abs, with every symlink in its existing
// prefix resolved, lands outside root. The lexical checks above see
// "wiki/sub/page.md"; if wiki/sub is a symlink to /etc, the write would
// not. In a team KB such a link arrives by git pull, so the old "the
// user placed it" assumption no longer holds. A link that stays inside
// the KB is fine. Unresolvable prefixes count as escapes (fail closed).
func symlinkEscapes(root, abs string) bool {
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return true
	}
	// Longest existing prefix of abs: the file may not exist yet, its
	// parent may not either (writeFileAtomic MkdirAll's it).
	p := abs
	for {
		if _, err := os.Lstat(p); err == nil {
			break
		}
		parent := filepath.Dir(p)
		if parent == p {
			return true
		}
		p = parent
	}
	realP, err := filepath.EvalSymlinks(p)
	if err != nil {
		return true
	}
	return !pathWithinRoot(realRoot, realP)
}

// errUnknownTopDir flags the "path outside known wiki dirs" failure
// specifically (the model invented a top-level dir like "middleware/").
// It is the ONLY validateActionPath failure an opt-in caller may remap
// under wiki/ — absolute, traversal, and underscore-artifact failures
// return a different error and stay hard rejections for every caller.
var errUnknownTopDir = errors.New("path outside known wiki dirs")

// writeFileAtomic writes content to path via tmp + rename so a
// partially-written file is never observed by readers. The parent
// dir is created on demand.
//
// The temp name is random and opened O_EXCL: a fixed `<path>.tmp` could
// be pre-planted as a symlink (committed to a team KB, materialized by
// pull) and os.WriteFile would have followed it, truncating whatever it
// pointed at outside the KB. O_EXCL refuses to open through any existing
// name, symlink included, and the random suffix removes the guess.
func writeFileAtomic(path string, content []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("mkdir parent: %w", err)
	}
	tmp, err := tempPathFor(path)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return fmt.Errorf("write tmp: %w", err)
	}
	if _, err := f.Write(content); err != nil {
		f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("write tmp: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("close tmp: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("rename: %w", err)
	}
	return nil
}

// tempPathFor returns a sibling temp name for path: same directory (so
// the final rename stays on one filesystem), dot-prefixed (so walkers
// that skip dotfiles never read a half-written page), random suffix.
func tempPathFor(path string) (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("temp name: %w", err)
	}
	return filepath.Join(filepath.Dir(path), ".scribe-"+hex.EncodeToString(b[:])+".tmp"), nil
}

// appendToFile appends content to the target. Missing file is an
// error — append assumes the article already exists. The model
// should have emitted `create` for new files.
func appendToFile(path, content string) error {
	old, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("append target missing: %w", err)
	}
	// Models often leave out the final newline of a page. Without one here the
	// appended heading would land on the end of the page's last line.
	sep := ""
	if len(old) > 0 && !bytes.HasSuffix(old, []byte("\n")) {
		sep = "\n"
	}
	if len(old) > 0 && strings.HasPrefix(content, "#") && !bytes.HasSuffix(old, []byte("\n\n")) {
		sep += "\n"
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.WriteString(sep + content)
	return err
}

// replaceSection swaps the body of the H2 section "## <heading>" with
// the supplied content. The section is delimited by the heading line
// and either the next H2 line or EOF. Heading match is exact (no
// trailing-whitespace tolerance) so the model has to echo the
// existing heading verbatim, which is a feature: typos surface as
// "section not found" rather than silently creating new sections.
//
// The replacement preserves the heading line itself — the model
// supplies the body only. New content is normalized to end in exactly
// one newline so the next H2 doesn't end up glued to it.
func replaceSection(path, heading, body string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read: %w", err)
	}
	lines := strings.Split(string(data), "\n")
	target := "## " + heading
	startIdx := -1
	for i, l := range lines {
		if l == target {
			startIdx = i
			break
		}
	}
	if startIdx < 0 {
		return fmt.Errorf("section %q not found", heading)
	}
	endIdx := len(lines)
	for j := startIdx + 1; j < len(lines); j++ {
		if strings.HasPrefix(lines[j], "## ") {
			endIdx = j
			break
		}
	}
	normalized := strings.TrimRight(body, "\n") + "\n"
	rebuilt := make([]string, 0, len(lines))
	rebuilt = append(rebuilt, lines[:startIdx+1]...)
	// Empty line under heading for readability.
	rebuilt = append(rebuilt, "")
	rebuilt = append(rebuilt, strings.Split(strings.TrimRight(normalized, "\n"), "\n")...)
	rebuilt = append(rebuilt, "")
	rebuilt = append(rebuilt, lines[endIdx:]...)
	return writeFileAtomic(path, []byte(strings.Join(rebuilt, "\n")), 0o644)
}

// updateFrontmatter merges `updates` into the YAML frontmatter at the
// head of the file. Only keys present in `updates` are mutated. The
// rest of the file (frontmatter or body) is preserved byte-for-byte.
//
// Implementation note: we re-encode the whole frontmatter through
// yaml.Marshal because line-by-line key replacement risks corrupting
// multi-line YAML values (lists, block scalars). The cost is that key
// order is determined by the YAML library's iteration, not the
// original. Acceptable — frontmatter is read by tools, not humans
// scanning for ordering.
func updateFrontmatter(path string, updates map[string]any) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read: %w", err)
	}
	s := string(raw)
	if !strings.HasPrefix(s, "---") {
		return fmt.Errorf("no frontmatter delimiter in %s", filepath.Base(path))
	}
	end := strings.Index(s[3:], "\n---")
	if end < 0 {
		return fmt.Errorf("no closing frontmatter delimiter in %s", filepath.Base(path))
	}
	body := s[end+3+4:] // skip closing "\n---"
	// Tolerate the optional newline after the closing delimiter.
	body = strings.TrimPrefix(body, "\n")

	current, err := parseFrontmatterRaw(raw)
	if err != nil {
		return fmt.Errorf("parse frontmatter: %w", err)
	}
	for k, v := range updates {
		current[k] = v
	}
	encoded, err := marshalFrontmatter(current)
	if err != nil {
		return fmt.Errorf("encode frontmatter: %w", err)
	}
	rebuilt := "---\n" + encoded + "---\n" + body
	return writeFileAtomic(path, []byte(rebuilt), 0o644)
}

// marshalFrontmatter renders a frontmatter map back to YAML. Centralized
// so the test suite can swap encoders without chasing call sites.
//
// The map is converted to an explicit yaml.Node tree first so every
// string containing a line break — keys and values alike — is forced
// into double-quoted style. yaml.v3's emitter renders leading-newline
// strings as literal blocks that silently DROP the leading blank lines
// on re-parse, and inside sequences it can emit output that does not
// re-parse at all ("k:\n    - |4-\n      x\n"). updateFrontmatter
// writes this encoding straight back to disk, so a mis-emitted value
// corrupts the article for every later reader. Double-quoting escapes
// line breaks exactly and reaches a byte-stable fixed point. Found by
// FuzzParseFrontmatter.
func marshalFrontmatter(m map[string]any) (string, error) {
	node, err := yamlSafeNode(m)
	if err != nil {
		return "", err
	}
	out, err := yaml.Marshal(node)
	if err != nil {
		return "", err
	}
	s := string(out)
	// yaml.Marshal already emits a trailing newline, but be defensive
	// — our wrapper expects the closing --- to follow on the next line.
	if !strings.HasSuffix(s, "\n") {
		s += "\n"
	}
	return s, nil
}

// yamlSafeNode converts a decoded YAML/JSON value into an explicit
// yaml.Node tree, forcing double-quoted style on any string scalar
// that contains a line break (see marshalFrontmatter for why). Map
// keys are emitted in sorted order so the encoding stays deterministic
// — yaml.Marshal does the same for plain maps.
func yamlSafeNode(v any) (*yaml.Node, error) {
	switch t := v.(type) {
	case nil:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", Value: "null"}, nil
	case string:
		n := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: t}
		if strings.ContainsAny(t, "\n\r") {
			n.Style = yaml.DoubleQuotedStyle
		}
		return n, nil
	case map[string]any:
		n := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			kn, err := yamlSafeNode(k)
			if err != nil {
				return nil, err
			}
			vn, err := yamlSafeNode(t[k])
			if err != nil {
				return nil, err
			}
			n.Content = append(n.Content, kn, vn)
		}
		return n, nil
	case time.Time:
		// yaml.v3 decodes a bare `2026-04-20` into a midnight-UTC
		// time.Time and its default encoder writes it back as
		// `2026-04-20T00:00:00Z`, so every updateFrontmatter call used
		// to rewrite each date field in the article. A midnight-UTC value
		// goes back out as a plain date. Any other instant keeps the
		// encoder's RFC 3339 form.
		if t.Location() == time.UTC && t.Equal(t.Truncate(24*time.Hour)) {
			return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!timestamp", Value: t.Format(time.DateOnly)}, nil
		}
		n := &yaml.Node{}
		if err := n.Encode(t); err != nil {
			return nil, err
		}
		return n, nil
	case []any:
		n := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		for _, item := range t {
			in, err := yamlSafeNode(item)
			if err != nil {
				return nil, err
			}
			n.Content = append(n.Content, in)
		}
		return n, nil
	default:
		// Scalars the YAML/JSON decoders produce beyond the cases above:
		// bool, int/uint64, float64, time.Time, []byte. Encode handles
		// them all with the emitter's default (stable) styles.
		n := &yaml.Node{}
		if err := n.Encode(v); err != nil {
			return nil, err
		}
		return n, nil
	}
}

// relatedWikiRE matches a [[Wikilink]] token; inner text captured.
var relatedWikiRE = regexp.MustCompile(`\[\[\s*([^\[\]]+?)\s*\]\]`)

// relatedBracketRE matches one […] group; inner text captured. Fallback
// for [Name] or a bare flow list [A, B, C] (one match whose body the
// caller splits on commas).
var relatedBracketRE = regexp.MustCompile(`\[\s*([^\[\]]*?)\s*\]`)

// relatedKeyBoundRE matches a top-level YAML frontmatter key line, used to bound
// the related: value region. Flow/block continuation lines are indented
// or start with -, ", ] and never match this.
var relatedKeyBoundRE = regexp.MustCompile(`^[A-Za-z0-9_.\-]+:`)

// normalizeRelatedFrontmatter rewrites the `related:` value in an
// article's YAML frontmatter into the canonical quoted-wikilink form
// `related: ["[[A]]", "[[B]]"]` (or `related: []`). Local pass-2 models
// corrupt this field in ways the 2026-05-15 A/B cataloged: invalid
// YAML (`related: [][AuthoredUp][LangChain]`), bracket-stripped bare
// lists (`related: [A, B]` → parsed as plain strings, backlink edges
// silently lost), and escaped garbage (`["\[X\]"]`). Each breaks lint /
// qmd / the backlink walker. Rewriting to one valid quoted line is
// strictly safer than letting the corruption hit disk: worst case a
// recovered token is an orphan wikilink (soft, the linker tolerates it)
// rather than unparseable frontmatter (hard, breaks the document).
//
// Model-agnostic and conservative: content without a leading `---`
// block, or frontmatter without a `related:` key, is returned
// byte-for-byte unchanged. Only the first `related:` key's value region
// is touched; the body is never inspected.
func normalizeRelatedFrontmatter(content string) string {
	lines := strings.Split(content, "\n")
	if len(lines) < 2 || strings.TrimSpace(lines[0]) != "---" {
		return content
	}
	closeIdx := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			closeIdx = i
			break
		}
	}
	if closeIdx < 0 {
		return content
	}
	relIdx := -1
	for i := 1; i < closeIdx; i++ {
		if strings.HasPrefix(lines[i], "related:") {
			relIdx = i
			break
		}
	}
	if relIdx < 0 {
		return content
	}
	// Region end: next top-level key, else the closing delimiter.
	end := closeIdx
	for i := relIdx + 1; i < closeIdx; i++ {
		if relatedKeyBoundRE.MatchString(lines[i]) {
			end = i
			break
		}
	}
	region := strings.Join(lines[relIdx:end], "\n")
	region = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(region), "related:"))
	// Strip stray escape backslashes the model injects (`"\[X\]"`) so
	// the bracket regexes see clean delimiters.
	region = strings.ReplaceAll(region, `\`, "")

	var names []string
	if m := relatedWikiRE.FindAllStringSubmatch(region, -1); len(m) > 0 {
		// One [[…]] is one link: a comma inside it belongs to the title
		// ("Default Target Stack (Verified Current Versions, 2026-10-09)").
		// Splitting it here wrote the halves back as two broken links.
		for _, g := range m {
			names = append(names, splitRelatedLines(g[1])...)
		}
	} else if m := relatedBracketRE.FindAllStringSubmatch(region, -1); len(m) > 0 {
		for _, g := range m {
			names = append(names, splitRelatedTokens(g[1])...)
		}
	} else {
		names = splitRelatedTokens(region)
	}

	trimmed := make([]string, 0, len(names))
	for _, n := range names {
		n = strings.TrimSpace(strings.Trim(strings.TrimSpace(n), `"'[]`))
		// A recovered name is about to be embedded in a double-quoted
		// YAML scalar; bytes that can't live there — invalid UTF-8,
		// control characters, embedded double quotes (backslashes were
		// stripped region-wide above) — would make the "canonical" line
		// itself unparseable, the exact failure this function exists to
		// prevent (found by FuzzNormalizeRelatedFrontmatter). Dropping
		// them degrades to an orphan wikilink at worst — soft, the
		// linker tolerates it — never to broken frontmatter.
		n = sanitizeRelatedName(n)
		if n != "" {
			trimmed = append(trimmed, n)
		}
	}
	// A model (or the bare-list fallback above) may still hand over a
	// title cut at its comma; rejoin halves whose brackets only balance
	// together and drop a leftover unbalanced fragment.
	trimmed, _ = repairSplitRelated(trimmed, nil)

	seen := map[string]struct{}{}
	clean := make([]string, 0, len(trimmed))
	for _, n := range trimmed {
		if _, dup := seen[n]; dup {
			continue
		}
		seen[n] = struct{}{}
		clean = append(clean, n)
	}

	newLine := "related: []"
	if len(clean) > 0 {
		quoted := make([]string, len(clean))
		for i, n := range clean {
			quoted[i] = `"[[` + n + `]]"`
		}
		newLine = "related: [" + strings.Join(quoted, ", ") + "]"
	}

	out := make([]string, 0, len(lines))
	out = append(out, lines[:relIdx]...)
	out = append(out, newLine)
	out = append(out, lines[end:]...)
	return strings.Join(out, "\n")
}

// sanitizeRelatedName makes a recovered related: name safe to embed in
// a double-quoted YAML scalar: drops invalid UTF-8, control characters,
// and double quotes, then re-trims. See the call site in
// normalizeRelatedFrontmatter for the reasoning.
func sanitizeRelatedName(s string) string {
	s = strings.ToValidUTF8(s, "")
	s = strings.Map(func(r rune) rune {
		if r == '"' || unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	return strings.TrimSpace(s)
}

// splitRelatedTokens splits a captured group on commas/newlines so a
// flow list captured as one bracket body ("A, B, C") becomes individual
// names. Surrounding quotes/brackets are trimmed by the caller.
func splitRelatedTokens(s string) []string {
	parts := strings.FieldsFunc(s, func(r rune) bool {
		return r == ',' || r == '\n' || r == '\r'
	})
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		t := strings.TrimSpace(p)
		// A block list ("related:\n  - Some Title") reaches the fallthrough
		// path one bullet per line; the bullet dash is list syntax, not part
		// of the title — without this it was recovered as "[[- Some Title]]".
		t = strings.TrimSpace(strings.TrimPrefix(t, "- "))
		if t != "" {
			out = append(out, t)
		}
	}
	return out
}

// splitRelatedLines splits a captured [[…]] body on line breaks only.
func splitRelatedLines(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == '\n' || r == '\r' })
}

// normalizeEnvelopeRelated applies normalizeRelatedFrontmatter to every
// content-bearing action. The absorb pass-2 and single-pass paths call
// this before apply so local-model related: corruption never reaches
// disk. No-op for actions without content (append-to-existing, etc.).
func normalizeEnvelopeRelated(env *WikiActionEnvelope) {
	for i := range env.Actions {
		if env.Actions[i].Content == "" {
			continue
		}
		env.Actions[i].Content = normalizeRelatedFrontmatter(env.Actions[i].Content)
	}
}

// sanitizeEnvelopeContent is the single pre-apply content robustness
// seam. It runs the two local-model content guards over every
// content-bearing action, in order:
//
//  1. stripUnknownFactIDs — drop fabricated [cNN-fM] citation brackets.
//     validFactIDs nil ⇒ strip every bracket (facts pass off / absent).
//  2. normalizeEnvelopeRelated — repair malformed `related:` frontmatter
//     a local model emitted as invalid YAML.
//
// Called from the top of applyWikiActions when opts.SanitizeContent is
// set, so EVERY envelope consumer (dream / assess / extract / deep /
// session-mine, not just absorb pass-2 / single-pass) inherits identical
// content robustness — the same way validateActionPath centralizes the
// path guards. Logs through the "envelope" channel so the operator sees
// what was repaired without an ApplyResult schema change.
func sanitizeEnvelopeContent(env *WikiActionEnvelope, validFactIDs map[string]bool) {
	var totalStripped int
	for i := range env.Actions {
		if env.Actions[i].Content == "" {
			continue
		}
		cleaned, stripped := stripUnknownFactIDs(env.Actions[i].Content, validFactIDs)
		env.Actions[i].Content = cleaned
		totalStripped += len(stripped)
	}
	if totalStripped > 0 {
		if validFactIDs == nil {
			logMsg("envelope", "sanitize: stripped %d fact-ID bracket(s) (no valid-ID set — facts pass not run for this source)", totalStripped)
		} else {
			logMsg("envelope", "sanitize: stripped %d fabricated fact-ID bracket(s)", totalStripped)
		}
	}
	normalizeEnvelopeRelated(env)
}

// dirCanonicalType maps a wiki top-level directory to the single
// frontmatter `type` that directory's articles must carry. It is the
// reverse of typeDirs (write.go) plus ideas/, and is the authoritative
// dir↔type taxonomy — validate.go's comment is explicit that validTypes
// "mirrors the wikiDirs taxonomy". `wiki/` and `sessions/` are
// deliberately absent: they have no single canonical type, so an entity
// landing there with an invalid type was mis-routed by the model and is
// dropped rather than silently mislabeled.
var dirCanonicalType = map[string]string{
	"decisions": "decision",
	"research":  "research",
	"solutions": "solution",
	"tools":     "tool",
	"patterns":  "pattern",
	"people":    "person",
	"projects":  "project",
	"ideas":     "idea",
}

// setFrontmatterScalar rewrites (or inserts) a single top-level scalar
// key in an article's YAML frontmatter, touching nothing else. Same
// conservative line-surgery contract as normalizeRelatedFrontmatter:
// content without a leading `---` block, or without a closing `---`, is
// returned byte-for-byte unchanged (the caller handles unparseable
// frontmatter separately by dropping the action). type/domain values are
// bare identifiers, so the value is written as an unquoted scalar.
func setFrontmatterScalar(content, key, value string) string {
	lines := strings.Split(content, "\n")
	if len(lines) < 2 || strings.TrimSpace(lines[0]) != "---" {
		return content
	}
	closeIdx := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			closeIdx = i
			break
		}
	}
	if closeIdx < 0 {
		return content
	}
	newLine := key + ": " + value
	for i := 1; i < closeIdx; i++ {
		// Top-level key only: a continuation/flow line is indented or
		// starts with -, ", ] and never matches "key:" at column 0.
		if strings.HasPrefix(lines[i], key+":") {
			lines[i] = newLine
			return strings.Join(lines, "\n")
		}
	}
	// Key absent — insert right after the opening delimiter so required
	// fields the model omitted (e.g. type) are repaired in place.
	return strings.Join(slices.Insert(lines, 1, newLine), "\n")
}

// clampEnvelopeFrontmatter is the frontmatter half of the pre-apply
// robustness seam (the content half is sanitizeEnvelopeContent). It runs
// over every content-bearing action that carries a frontmatter block and
// enforces the KB taxonomy the executor can prove from the path:
//
//  1. Unparseable frontmatter (no closing `---`, invalid YAML, an
//     unsubstituted `{{VAR}}` map key) — the action is DROPPED. Writing
//     garbage frontmatter is the hard failure (breaks lint / qmd / the
//     backlink walker for every later run); losing one entity to a
//     re-run is soft. Same trade normalizeRelatedFrontmatter already
//     makes one field over.
//  2. Invalid/missing `type` — clamped to the path's canonical type
//     (decisions/→decision, …). The directory *is* the type taxonomy,
//     so this is lossless, not a silent misrepresentation. wiki/ and
//     sessions/ have no canonical type; they are the general-knowledge
//     dirs, so a botched type there falls back to "research" (the
//     loosest-schema knowledge type) rather than dropping real content.
//     Only unparseable frontmatter (case 1) is unsalvageable.
//  3. Invalid/missing `domain` — clamped to "general", the universal
//     catch-all that is always a valid domain. Kills the domain class
//     plus any residual placeholder/`{{DOMAIN}}` leak that survived
//     loadPrompt's strip as an empty value.
//  4. Missing `created`/`updated`/`confidence` — stamped with the same
//     defaults `lint --fix` assigns (today / today / medium). The
//     executor knows the write time better than the model does, and
//     local models omit all three routinely: scriptorium's lint error
//     count grew 8→25 over 2026-06-08..10 purely from envelope-written
//     articles missing these fields. An *invalid* confidence value is
//     left for lint to flag — silently rewriting a stated value would
//     misrepresent the model's claim (same stance as lint --fix).
//  5. A future `created`/`updated` — set to today, on content and on
//     update_frontmatter maps alike. Unlike a past date, which may be a
//     real backdate, no real date is in the future (#120). A future
//     `created` takes `updated` with it, so the pair stays ordered.
//
// Gated by ApplyOptions.SanitizeContent (set by all 8 envelope
// consumers as of 0.2.24), so every caller inherits identical
// frontmatter robustness the same way validateActionPath centralizes the
// path guards. Logs through the "envelope" channel; no ApplyResult
// schema change, matching sanitizeEnvelopeContent's precedent.
func clampEnvelopeFrontmatter(env *WikiActionEnvelope, root string) {
	domains := validDomainsForRoot(root)
	now := time.Now()
	today := now.UTC().Format(time.DateOnly)
	kept := make([]WikiAction, 0, len(env.Actions))
	var dropped, retyped, redomained, stamped, deduped, nested, refenced, futured, normalized int
	for _, a := range env.Actions {
		if a.Op == "update_frontmatter" {
			var fixed map[string]any
			for _, key := range [...]string{"created", "updated"} {
				if isFutureDate(a.Frontmatter[key], now) {
					if fixed == nil {
						fixed = maps.Clone(a.Frontmatter) // shared with the caller's envelope
					}
					fixed[key] = today
					futured++
				}
			}
			if fixed != nil {
				a.Frontmatter = fixed
			}
		}
		if !strings.HasPrefix(a.Content, "---") {
			kept = append(kept, a) // section body / append fragment — not ours
			continue
		}
		// Normalize a malformed opening fence ("--- \n" trailing whitespace, or
		// a joined "--- title:" fence) to a bare "---\n" before parsing. A local
		// or hosted model has no tool-use schema enforcement, so its raw content
		// string reaches here verbatim — parseFrontmatter tolerates these fences
		// (it prefix-matches "---", not "---\n") and the scalar clamps below only
		// rewrite values, so without this the malformed fence lands on disk.
		if fixed, kind := normalizeOpeningFence(a.Content); kind == fenceTrailingWS || kind == fenceJoined {
			a.Content = fixed
			refenced++
		}
		fm, err := parseFrontmatter([]byte(a.Content))
		if err != nil {
			logMsg("envelope", "clamp: dropped %q — unparseable frontmatter (%v)", a.Path, err)
			dropped++
			continue
		}
		// Collapse duplicate top-level keys before the field clamps run.
		// parseFrontmatter reads a duplicated key last-wins, but the
		// setFrontmatterScalar clamps below rewrite the first occurrence —
		// so a model that emits both `domain: general` and `domain: <x>`
		// would otherwise persist both lines (the historical source of the
		// invalid-domain-that-won't-fix files). Dedup here, then re-parse so
		// the clamps see the surviving values.
		if collapsed, n := dedupeFrontmatterKeys(a.Content); n > 0 {
			a.Content = collapsed
			deduped += n
			if fm2, err2 := parseFrontmatter([]byte(a.Content)); err2 == nil {
				fm = fm2
			}
		}
		// Remove a nested `frontmatter:` map — the artifact where a model
		// wraps an already-frontmattered source file's frontmatter instead of
		// merging it. Promotes a more specific nested domain to the top level
		// first. Re-parse so the field clamps below see the promoted domain.
		if stripped, promoted, ok := stripNestedFrontmatterDoc(a.Content, domains); ok {
			a.Content = stripped
			nested++
			if promoted != "" {
				logMsg("envelope", "clamp: %q — stripped nested frontmatter (promoted domain: %s)", a.Path, promoted)
			}
			if fm2, err2 := parseFrontmatter([]byte(a.Content)); err2 == nil {
				fm = fm2
			}
		}
		top := strings.SplitN(filepath.Clean(a.Path), string(os.PathSeparator), 2)[0]
		if fm.Type == "" || !validTypes[fm.Type] {
			// Path's canonical type if the dir maps to one; otherwise
			// (wiki/, sessions/ — the general-knowledge dirs) fall back to
			// "research", the loosest-schema valid type. Never drop for a
			// bad type: the content is salvageable, only the label is wrong.
			canonical, ok := dirCanonicalType[top]
			if !ok {
				canonical = "research"
			}
			a.Content = setFrontmatterScalar(a.Content, "type", canonical)
			retyped++
		}
		if fm.Domain == "" || !domains[fm.Domain] {
			a.Content = setFrontmatterScalar(a.Content, "domain", "general")
			redomained++
		}
		for _, kv := range [...]struct{ key, val, have string }{
			{"created", today, stringFromAny(fm.Created)},
			{"updated", today, stringFromAny(fm.Updated)},
			{"confidence", "medium", fm.Confidence},
		} {
			if kv.have == "" {
				a.Content = setFrontmatterScalar(a.Content, kv.key, kv.val)
				stamped++
			}
		}
		var n int
		a.Content, n = normalizeEnvelopeValues(a.Content, fm)
		normalized += n
		if createdFuture := isFutureDate(fm.Created, now); createdFuture || isFutureDate(fm.Updated, now) {
			if createdFuture {
				a.Content = setFrontmatterScalar(a.Content, "created", today)
			}
			a.Content = setFrontmatterScalar(a.Content, "updated", today)
			logMsg("envelope", "clamp: %q — future date (created %s, updated %s) set to %s", a.Path, stringFromAny(fm.Created), stringFromAny(fm.Updated), today)
			futured++
		}
		kept = append(kept, a)
	}
	if dropped+retyped+redomained+stamped+deduped+nested+refenced+futured+normalized > 0 {
		logMsg("envelope", "clamp: %d dropped, %d type-clamped, %d domain-clamped, %d field(s) stamped, %d duplicate key(s) collapsed, %d nested frontmatter stripped, %d opening fence(s) normalized, %d future date(s) set to today, %d date/confidence value(s) normalized", dropped, retyped, redomained, stamped, deduped, nested, refenced, futured, normalized)
	}
	env.Actions = kept
}

// normalizeEnvelopeValues makes the value repairs `lint --fix` makes, so
// they never land: a date in an alternate format or with a stray quote, and
// a numeric or synonym confidence. Returns the content and the repair count.
func normalizeEnvelopeValues(content string, fm *Frontmatter) (string, int) {
	n := 0
	for _, kv := range [...]struct{ key, have string }{
		{"created", stringFromAny(fm.Created)},
		{"updated", stringFromAny(fm.Updated)},
	} {
		if fixed, ok := normalizeDateValue(kv.have); ok && kv.have != "" {
			content = setFrontmatterScalar(content, kv.key, fixed)
			n++
		}
	}
	if mapped, ok := normalizeConfidence(fm.Confidence); ok {
		content = setFrontmatterScalar(content, "confidence", mapped)
		n++
	}
	return content, n
}

// parseEnvelope unmarshals one JSON envelope and validates the
// minimum shape pass-2 callers expect: at least one action, every
// action has an op + a path. Detailed per-action validation (heading
// required for replace_section, etc.) happens during apply so a bad
// action doesn't kill the whole envelope.
func parseEnvelope(jsonText string) (WikiActionEnvelope, error) {
	var env WikiActionEnvelope
	if err := json.Unmarshal([]byte(jsonText), &env); err != nil {
		return env, fmt.Errorf("unmarshal envelope: %w", err)
	}
	if len(env.Actions) == 0 {
		return env, errors.New("envelope has no actions")
	}
	for i, a := range env.Actions {
		if a.Op == "" {
			return env, fmt.Errorf("action[%d] missing op", i)
		}
		if a.Path == "" {
			return env, fmt.Errorf("action[%d] missing path", i)
		}
	}
	return env, nil
}

// errBareEmptyEnvelope marks a reply that is valid JSON but carries no
// envelope at all: no version, entity, notes, actions or meta. Every
// envelope prompt asks for at least version and entity, so "{}" is never
// an answer. It is the json_object escape (the grammar only demands valid
// JSON, and "{}" is the cheapest): MiniMax returns it in 1-2s with two
// completion tokens. Accepted as "nothing to extract", it silently lost
// 15 of 25 scriptorium session mines (2026-10-27..11-06); all of the
// sessions re-tested yielded 2-4 articles on a rerun.
var errBareEmptyEnvelope = errors.New("bare empty envelope ({}): no version, entity, actions or meta")

func isBareEmptyEnvelope(env WikiActionEnvelope) bool {
	return env.Version == 0 && env.Entity == "" && env.Notes == "" && len(env.Actions) == 0 && len(env.Meta) == 0
}

// parseEnvelopeV2 is the version-asserting parser for callers that
// depend on the Meta block (dream / assess / deep / session-mine).
// It accepts envelopes with version omitted (V1, no Meta — emits a
// debug log so the operator notices a model that hasn't picked up
// the new prompt) and rejects any explicitly-versioned envelope above
// the highest version this binary understands.
//
// The actual schema rules (actions list may be empty, every action
// needs op+path, etc.) are checked by parseEnvelopeAllowEmpty — V2
// uniquely allows empty actions because mining a session can produce
// zero wiki articles but still record sessions_log_append in Meta.
//
// callerLabel is only used in the warning log so the operator can
// find the misconfigured call site.
func parseEnvelopeV2(jsonText, callerLabel string) (WikiActionEnvelope, error) {
	env, err := parseEnvelopeAllowEmpty(jsonText)
	if err != nil {
		return env, err
	}
	if isBareEmptyEnvelope(env) {
		return env, errBareEmptyEnvelope
	}
	const maxKnownVersion = 2
	switch {
	case env.Version == 0:
		// V1 shape — Meta block will be empty. Log so operators flipping
		// to envelope mode notice models still emitting V1.
		if len(env.Meta) > 0 {
			logMsg("envelope", "%s: V1 envelope with non-empty Meta — set version: 2 in the prompt to silence this", callerLabel)
		}
	case env.Version > maxKnownVersion:
		// Be lenient: log and continue. A future schema bump should not
		// brick today's binary on a forward-compatible envelope.
		logMsg("envelope", "%s: envelope version=%d exceeds max known %d — applying best-effort", callerLabel, env.Version, maxKnownVersion)
	}
	return env, nil
}
