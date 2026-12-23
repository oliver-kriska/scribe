package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
)

// merge_driver.go — `scribe merge-file`, a git merge driver for team KBs.
//
// Git calls a merge driver for each conflicting file in every operation
// that merges (rebase, merge, cherry-pick, stash apply), including a
// member's manual `git pull`. The KB's .gitattributes maps files to
// `merge=scribe`, and each clone's .git/config names this binary
// (ensureMergeDriver). A clone without that config falls back to git's
// built-in merge, so nothing gets worse when the driver is missing.
//
// Every merger here is a pure function of (base, side A, side B, path)
// with no LLM or network call, and is symmetric: two machines merging
// the same conflict from opposite sides write the same bytes.

// MergeFileCmd is the merge driver: `scribe merge-file -- %O %A %B %P`.
type MergeFileCmd struct {
	Base    string `arg:"" help:"Common ancestor version (git's %O)."`
	Current string `arg:"" help:"Current version (git's %A); the result is written here."`
	Other   string `arg:"" help:"Other branch's version (git's %B)."`
	Path    string `arg:"" help:"Repo-relative path of the file (git's %P)."`
}

// ReadOnly keeps the driver out of the run records: git calls it once
// per conflicted file and it writes only git's own temp file.
func (c *MergeFileCmd) ReadOnly() bool { return true }

// errMergeUnresolved makes the driver exit 1, which tells git the file
// still conflicts.
var errMergeUnresolved = errors.New("merge-file: conflict left for git")

// mergeFileFailure is any other driver failure (a read or write error).
// It exits 2: exit 1 tells the driver line that %A holds conflict
// markers, and a failure that never wrote %A would then leave one side
// silently; any other code makes the line run git merge-file instead.
type mergeFileFailure struct{ err error }

func (e mergeFileFailure) Error() string { return "merge-file: " + e.err.Error() }
func (e mergeFileFailure) Unwrap() error { return e.err }
func (e mergeFileFailure) ExitCode() int { return 2 }

func (c *MergeFileCmd) Run() error {
	base, err := os.ReadFile(c.Base)
	if err != nil {
		base = nil // add/add conflicts have an empty or missing base
	}
	current, err := os.ReadFile(c.Current)
	if err != nil {
		return mergeFileFailure{err}
	}
	other, err := os.ReadFile(c.Other)
	if err != nil {
		return mergeFileFailure{err}
	}
	rel := filepath.ToSlash(c.Path)
	// %P comes from the tree a teammate pushed: one safe line in the log.
	shown := sanitizeLogLine(rel)
	merged, class, ok := mergeKBFile(rel, base, current, other)
	if !ok {
		if class == "" {
			class = "unclassified"
		}
		// git's built-in text merge: clean when the edits do not overlap
		// (exit 0); otherwise it leaves the usual conflict markers, so the
		// pull fallback (or a person) sees what git alone would have left.
		cmd := exec.Command("git", "merge-file", "-L", "current", "-L", "base", "-L", "other", c.Current, c.Base, c.Other) //nolint:noctx // local, bounded subprocess
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		err := cmd.Run()
		if err == nil {
			fmt.Fprintf(os.Stderr, "%s%s %s merged as text\n", mergeDriverLogPrefix, class, shown)
			return nil
		}
		// git merge-file exits with the number of conflicts (1..127) after
		// writing them with markers; anything else is a failure that left
		// %A as it was, which exit 1 would pass off as a conflict.
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() < 1 || exitErr.ExitCode() > 127 {
			return mergeFileFailure{fmt.Errorf("git merge-file: %w: %s", err, redactGitOutput(stderr.String()))}
		}
		fmt.Fprintf(os.Stderr, "%s%s %s unresolved\n", mergeDriverLogPrefix, class, shown)
		return errMergeUnresolved
	}
	if err := os.WriteFile(c.Current, merged, 0o644); err != nil {
		return mergeFileFailure{err}
	}
	fmt.Fprintf(os.Stderr, "%s%s %s resolved\n", mergeDriverLogPrefix, class, shown)
	return nil
}

// mergeDriverLogPrefix starts every line the driver prints. Git passes
// the driver's stderr through; relayMergeDriverLines copies these lines
// into the sync log.
const mergeDriverLogPrefix = "merge-file: "

// relayMergeDriverLines logs the driver's per-file lines from captured git
// output, so the sync log records what the driver resolved, and returns
// git's other non-empty lines, so an error message shows git's own reason.
func relayMergeDriverLines(gitOutput string) string {
	var rest []string
	// git's progress lines end in \r, so a driver line can follow one.
	for line := range strings.SplitSeq(strings.ReplaceAll(gitOutput, "\r", "\n"), "\n") {
		switch {
		case strings.HasPrefix(line, mergeDriverLogPrefix):
			logMsg("git", "%s", sanitizeLogLine(line))
		case strings.TrimSpace(line) != "":
			rest = append(rest, line)
		}
	}
	return strings.Join(rest, "\n")
}

// mergeKBFile merges one conflicted file by its path class. ok is false
// when no merger applies; the caller then leaves the conflict to git.
func mergeKBFile(rel string, base, current, other []byte) ([]byte, specialFileClass, bool) {
	spec, found := specialFileFor(rel)
	if !found {
		return nil, "", false
	}
	switch spec.Class {
	case classDerivedRegenerable:
		// Either side is fine (it regenerates); pick one deterministically.
		first, _ := lexOrder(current, other)
		return first, spec.Class, true
	case classSemanticMerge:
		// Existing mergers keep their own side rules (ours = current). A
		// nil result means a side would not parse: leave it to git.
		merged := spec.Merge(current, other)
		if merged == nil && (len(current) > 0 || len(other) > 0) {
			return nil, spec.Class, false
		}
		return merged, spec.Class, true
	case classAppendOnly:
		return mergeAppendOnly(base, current, other, spec.Merge), spec.Class, true
	case classArticle, classRawArticle:
		if spec.Class == classArticle && len(base) == 0 {
			if raw, ok := sharedRawSource(current, other); ok {
				kept, dropped := lexOrder(current, other)
				// Read by relayMergeDriverLines into the sync log; the dropped
				// title is the only trace left for links that pointed at it.
				fmt.Fprintf(os.Stderr, "%swarning: %s: both machines absorbed %s; kept one page, dropped the one titled %q\n",
					mergeDriverLogPrefix, sanitizeLogLine(rel), sanitizeLogLine(raw), sanitizeLogLine(frontmatterTitle(dropped)))
				return kept, spec.Class, true
			}
		}
		var picked []string
		merge := mergeArticle
		if spec.Class == classRawArticle {
			merge = mergeRawArticle
		}
		merged, ok := merge(string(base), string(current), string(other), &picked)
		if ok {
			for _, key := range picked {
				// Read by relayMergeDriverLines into the sync log.
				fmt.Fprintf(os.Stderr, "%swarning: %s: both machines changed %s; kept the value that sorts first\n",
					mergeDriverLogPrefix, sanitizeLogLine(rel), sanitizeLogLine(key))
			}
		}
		return []byte(merged), spec.Class, ok
	default:
		return nil, spec.Class, false
	}
}

// sharedRawSource reports a raw article that both pages cite in `sources`.
// Two machines that absorb one raw article before either pulls each add
// the same page (#194). Absorb writes each machine's absolute path, so
// entries match by file name. Returns the file name.
func sharedRawSource(a, b []byte) (string, bool) {
	inA := map[string]bool{}
	for _, name := range rawSourceNames(a) {
		inA[name] = true
	}
	for _, name := range rawSourceNames(b) {
		if inA[name] {
			return name, true
		}
	}
	return "", false
}

// rawSourceNames returns the file names of the raw/articles/ entries in
// an article's `sources`.
func rawSourceNames(article []byte) []string {
	fm, err := parseFrontmatter(article)
	if err != nil {
		return nil
	}
	var names []string
	for _, source := range toStringSlice(fm.Sources) {
		source = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(source), "[["), "]]")
		if isRawArticle(source) {
			names = append(names, strings.TrimSuffix(path.Base(filepath.ToSlash(source)), ".md"))
		}
	}
	return names
}

// frontmatterTitle returns an article's title, or "" when it has none.
func frontmatterTitle(article []byte) string {
	if fm, err := parseFrontmatter(article); err == nil {
		return fm.Title
	}
	return ""
}

// lexOrder returns a and b sorted lexically: the symmetric tie-break
// every merger here uses when the sides truly disagree.
func lexOrder[T ~string | ~[]byte](a, b T) (T, T) {
	if string(a) <= string(b) {
		return a, b
	}
	return b, a
}

// pickThreeWay resolves one value from three versions: equal sides or a
// one-sided change win; ok is false when both sides changed it.
func pickThreeWay(base, a, b string) (string, bool) {
	switch {
	case a == b, b == base:
		return a, true
	case a == base:
		return b, true
	}
	return "", false
}

// mergeArticle merges a markdown article: frontmatter field by field,
// the body as a 3-way text merge. ok is false when a side's frontmatter
// is broken or not valid YAML, when only one side has frontmatter, or
// when the body merge cannot be parsed.
//
// picked collects the frontmatter keys where both sides set different
// machine-maintained values and one was picked (nil to ignore).
func mergeArticle(base, a, b string, picked *[]string) (string, bool) {
	if merged, ok := pickThreeWay(base, a, b); ok {
		return merged, true
	}
	fmBase, bodyBase, _, errBase := splitArticle(base)
	fmA, bodyA, hasA, errA := splitArticle(a)
	fmB, bodyB, hasB, errB := splitArticle(b)
	// A broken fence is not "no frontmatter": read that way, the merge
	// would delete every key. Same when one side dropped the block.
	if errBase != nil || errA != nil || errB != nil || hasA != hasB {
		return "", false
	}
	fm, keys, ok := mergeFrontmatter(fmBase, fmA, fmB)
	if !ok {
		return "", false
	}
	if picked != nil {
		*picked = append(*picked, keys...)
	}
	body, ok := mergeBody(bodyBase, bodyA, bodyB)
	if !ok {
		return "", false
	}
	if fm == "" {
		return body, true
	}
	return "---\n" + fm + "---\n" + body, true
}

// splitArticle returns the frontmatter YAML (without fences) and the body.
// A file that does not open with a fence is all body (has is false); a
// fence that opens but is broken (no or a loose closing fence) is an error.
func splitArticle(s string) (fm, body string, has bool, err error) {
	span, err := frontmatterSpan(s)
	if errors.Is(err, errNoFrontmatter) {
		return "", s, false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	return s[span.YAMLStart:span.YAMLEnd], s[span.BodyStart:], true, nil
}

// mergeListKeys are frontmatter lists merged as an ordered union.
var mergeListKeys = map[string]bool{"related": true, "sources": true, "tags": true, "aliases": true}

// mergeFrontmatter merges frontmatter YAML key by key. Keys keep base
// order; keys new on either side follow, sorted.
// picked lists the keys settled by a deterministic pick
// (mergeFrontmatterValue).
func mergeFrontmatter(base, a, b string) (merged string, picked []string, ok bool) {
	if merged, ok := pickThreeWay(base, a, b); ok {
		return merged, nil, true
	}
	baseMap, okBase := parseYAMLMapping(base)
	aMap, okA := parseYAMLMapping(a)
	bMap, okB := parseYAMLMapping(b)
	if !okBase || !okA || !okB {
		return "", nil, false
	}
	var keys []string
	seen := map[string]bool{}
	for _, k := range baseMap.keys {
		seen[k] = true
		keys = append(keys, k)
	}
	var added []string
	for _, k := range append(append([]string{}, aMap.keys...), bMap.keys...) {
		if !seen[k] {
			seen[k] = true
			added = append(added, k)
		}
	}
	sort.Strings(added)
	keys = append(keys, added...)

	out := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for _, k := range keys {
		value, pick, ok := mergeFrontmatterValue(k, baseMap.values[k], aMap.values[k], bMap.values[k])
		if !ok {
			return "", nil, false
		}
		if pick {
			picked = append(picked, k)
		}
		if value == nil {
			continue
		}
		out.Content = append(out.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: k}, value)
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(out); err != nil {
		return "", nil, false
	}
	return buf.String(), picked, true
}

// yamlMapping is a parsed frontmatter mapping that keeps key order.
type yamlMapping struct {
	keys   []string
	values map[string]*yaml.Node
}

func parseYAMLMapping(s string) (yamlMapping, bool) {
	m := yamlMapping{values: map[string]*yaml.Node{}}
	if strings.TrimSpace(s) == "" {
		return m, true
	}
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(s), &doc); err != nil || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return m, false
	}
	mapping := doc.Content[0]
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		key := mapping.Content[i].Value
		if _, dup := m.values[key]; !dup {
			m.keys = append(m.keys, key)
		}
		m.values[key] = mapping.Content[i+1]
	}
	return m, true
}

// yamlText renders a node for comparison; "" means absent.
func yamlText(n *yaml.Node) string {
	if n == nil {
		return ""
	}
	out, err := yaml.Marshal(n)
	if err != nil {
		return ""
	}
	return string(out)
}

// humanOwnedKeys are frontmatter keys people set by hand (the KB rules:
// status: superseded with its superseded_by, a tool's verdict, a pinned index tier, the title).
// Two different values there are a real disagreement.
var humanOwnedKeys = map[string]bool{
	"title": true, "status": true, "superseded_by": true, "verdict": true, "index_tier_override": true,
}

// mergeFrontmatterValue merges one key. nil means the key is dropped.
//
// When both sides set the key to different values: a human-owned key
// (humanOwnedKeys) gives ok=false, so the file falls back to a conflict
// for a person; any other key is machine-maintained (confidence, summary,
// domain, type, contributor, …) and the value that sorts first is kept
// (picked=true, so the caller can log it) — a conflict there would stop
// every scheduled sync of the team on a value no person chose.
func mergeFrontmatterValue(key string, base, a, b *yaml.Node) (value *yaml.Node, picked, ok bool) {
	textBase, textA, textB := yamlText(base), yamlText(a), yamlText(b)
	switch {
	case textA == textB, textB == textBase:
		return a, false, true
	case textA == textBase:
		return b, false, true
	}
	// Both sides changed the key.
	switch {
	case a == nil:
		return b, false, true
	case b == nil:
		return a, false, true
	case key == "updated" && a.Kind == yaml.ScalarNode && b.Kind == yaml.ScalarNode:
		// The later date wins; equal dates written differently ('…' vs
		// "…") compare by their YAML text, so the pick is symmetric.
		if a.Value > b.Value || (a.Value == b.Value && textA >= textB) {
			return a, false, true
		}
		return b, false, true
	case mergeListKeys[key] && a.Kind == yaml.SequenceNode && b.Kind == yaml.SequenceNode:
		return unionSequence(base, a, b), false, true
	case humanOwnedKeys[key]:
		return nil, false, false
	}
	if textA <= textB {
		return a, true, true
	}
	return b, true, true
}

// unionSequence merges two YAML lists three-way: base items both sides
// still have first (base order), then the new items of the side that
// sorts first, then the other side's. A base item either side removed
// stays removed. Items are compared after normalizing wikilinks.
func unionSequence(base, a, b *yaml.Node) *yaml.Node {
	first, second := a, b
	if yamlText(b) < yamlText(a) {
		first, second = b, a
	}
	keys := func(n *yaml.Node) map[string]bool {
		out := map[string]bool{}
		if n != nil && n.Kind == yaml.SequenceNode {
			for _, item := range n.Content {
				out[normalizeListItem(item)] = true
			}
		}
		return out
	}
	inBase, inA, inB := keys(base), keys(a), keys(b)
	out := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Style: first.Style}
	seen := map[string]bool{}
	add := func(item *yaml.Node) {
		key := normalizeListItem(item)
		if seen[key] {
			return
		}
		seen[key] = true
		out.Content = append(out.Content, item)
	}
	if base != nil && base.Kind == yaml.SequenceNode {
		for _, item := range base.Content {
			if key := normalizeListItem(item); inA[key] && inB[key] {
				add(item)
			}
		}
	}
	for _, side := range []*yaml.Node{first, second} {
		for _, item := range side.Content {
			if !inBase[normalizeListItem(item)] {
				add(item)
			}
		}
	}
	return out
}

// normalizeListItem keys a list item for dedupe: "[[Foo Bar]]" and
// "foo bar" are the same entry.
func normalizeListItem(n *yaml.Node) string {
	if n.Kind != yaml.ScalarNode {
		return yamlText(n)
	}
	v := strings.TrimSpace(n.Value)
	v = strings.TrimSuffix(strings.TrimPrefix(v, "[["), "]]")
	return strings.ToLower(strings.TrimSpace(v))
}

// conflictMarkerSize is wider than any marker an article shows in prose,
// so mergeBody never mistakes article text for git's markers.
const conflictMarkerSize = 41

// mergedSectionHeading starts the section that keeps the other side's
// text of a hunk both machines edited.
const mergedSectionHeading = "## Merged from another machine"

// mergeBody merges article bodies with `git merge-file`. Clean hunks
// merge as usual. For a hunk both sides changed, the side that sorts
// first keeps its text in place and the other side's text goes into a
// dated section at the end, unless the body already has that text.
func mergeBody(base, a, b string) (string, bool) {
	if merged, ok := pickThreeWay(base, a, b); ok {
		return merged, true
	}
	primary, secondary := lexOrder(a, b)
	out, err := gitMergeFileText(primary, base, secondary, fmt.Sprintf("--marker-size=%d", conflictMarkerSize))
	if err != nil {
		return "", false
	}
	kept, otherHunks, ok := splitConflictHunks(out)
	if !ok {
		return "", false
	}
	var extra []string
	for _, hunk := range otherHunks {
		text := strings.TrimSpace(hunk)
		if text != "" && !containsLineBlock(kept, text) && !containsLineBlock(strings.Join(extra, "\n"), text) {
			extra = append(extra, text)
		}
	}
	if len(extra) == 0 {
		return kept, true
	}
	date := time.Now().UTC().Format("2006-01-02")
	return strings.TrimRight(kept, "\n") + "\n\n" + mergedSectionHeading + " (" + date + ")\n\n" + strings.Join(extra, "\n\n") + "\n", true
}

// gitMergeFileText runs `git merge-file -p` on three texts and returns
// the merged text; conflicts (exit 1..127) are not an error. The conflict
// style is pinned to plain "merge": git runs the driver from the repo
// root, where merge.conflictStyle=diff3/zdiff3 would change the markers.
func gitMergeFileText(current, base, other string, flags ...string) (string, error) {
	dir, err := os.MkdirTemp("", "scribe-merge-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	files := []struct{ name, content string }{{"current", current}, {"base", base}, {"other", other}}
	args := append([]string{"-c", "merge.conflictStyle=merge", "merge-file", "-p"}, flags...)
	for _, f := range files {
		p := filepath.Join(dir, f.name)
		if err := os.WriteFile(p, []byte(f.content), 0o600); err != nil {
			return "", err
		}
		args = append(args, p)
	}
	cmd := exec.Command("git", args...) //nolint:noctx // local, bounded subprocess
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		// Exit code = number of conflicts (1..127); anything else is a failure.
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() <= 0 || exitErr.ExitCode() > 127 {
			return "", fmt.Errorf("git merge-file: %w", err)
		}
	}
	return stdout.String(), nil
}

// mergeAppendOnly merges a log or rolling file three-way with git's union
// merge: hunks both machines added at the same place (log lines at the
// end, rolling entries right after the frontmatter) are kept whole, the
// side that sorts first ahead; blank lines and --- separators survive,
// and a deletion one side made (an archived entry) sticks. Falls back to
// the base-less line union when git cannot run.
func mergeAppendOnly(base, a, b []byte, fallback func(ours, theirs []byte) []byte) []byte {
	first, second := lexOrder(a, b)
	// add/add: with no base the union would concatenate both whole files
	// (two frontmatter blocks, two headers). The lines both sides start
	// with stand in as the base, so the shared head stays once and each
	// side's entries stay whole after it.
	if len(bytes.TrimSpace(base)) == 0 {
		base = commonLeadingLines(first, second)
	}
	// --diff3 caps xdiff at its "eager" level: the default "zealous"
	// level trims lines both inserted blocks share (the blank line and
	// --- that end every rolling entry) out of the conflict, and the
	// union then runs two entries together.
	out, err := gitMergeFileText(string(first), string(base), string(second), "--diff3", "--union")
	if err != nil {
		return fallback(first, second)
	}
	return []byte(out)
}

// commonLeadingLines returns the whole lines a and b both start with.
func commonLeadingLines(a, b []byte) []byte {
	n := 0
	for i := 0; i < len(a) && i < len(b) && a[i] == b[i]; i++ {
		if a[i] == '\n' {
			n = i + 1
		}
	}
	return a[:n:n]
}

// containsLineBlock reports whether block's lines appear, in order and
// as whole lines, somewhere in text (line ends and trailing blanks
// ignored), so a hunk is not taken as present just because its text is a
// substring of a longer line.
func containsLineBlock(text, block string) bool {
	split := func(s string) []string {
		lines := strings.Split(s, "\n")
		for i, l := range lines {
			lines[i] = strings.TrimRight(l, " \t\r")
		}
		return lines
	}
	hay, needle := split(text), split(block)
	for i := 0; i+len(needle) <= len(hay); i++ {
		match := true
		for j := range needle {
			if hay[i+j] != needle[j] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

// splitConflictHunks walks merge-file output: lines outside conflicts and
// the primary side of each conflict go to kept; the secondary side of
// each conflict is returned on its own. A diff3 base section is dropped.
// ok is false when the markers do not parse (a stray marker line, or a
// conflict that never closes): the caller then leaves the conflict to git
// rather than commit markers.
func splitConflictHunks(merged string) (kept string, otherHunks []string, ok bool) {
	open := strings.Repeat("<", conflictMarkerSize) + " "
	baseSep := strings.Repeat("|", conflictMarkerSize)
	mid := strings.Repeat("=", conflictMarkerSize)
	closing := strings.Repeat(">", conflictMarkerSize) + " "
	const (
		outside = iota
		inPrimary
		inBase
		inSecondary
	)
	isMarker := func(s string) bool {
		return strings.HasPrefix(s, strings.TrimSpace(open)) || strings.HasPrefix(s, baseSep) ||
			s == mid || strings.HasPrefix(s, strings.TrimSpace(closing))
	}
	state := outside
	var out, hunk strings.Builder
	for _, line := range strings.SplitAfter(merged, "\n") {
		// CRLF files get CRLF markers.
		trimmed := strings.TrimRight(line, "\r\n")
		switch {
		case state == outside && strings.HasPrefix(trimmed, open):
			state = inPrimary
		case state == inPrimary && strings.HasPrefix(trimmed, baseSep):
			state = inBase
		case (state == inPrimary || state == inBase) && trimmed == mid:
			state = inSecondary
			hunk.Reset()
		case state == inSecondary && strings.HasPrefix(trimmed, closing):
			state = outside
			otherHunks = append(otherHunks, hunk.String())
		case isMarker(trimmed):
			return "", nil, false
		case state == inSecondary:
			hunk.WriteString(line)
		case state == inBase:
		default:
			out.WriteString(line)
		}
	}
	if state != outside {
		return "", nil, false
	}
	return out.String(), otherHunks, true
}

// retrievalContextRE matches the block contextualize inserts
// (retrievalContextBlock). shortcut: a multi-paragraph context keeps its
// later paragraphs in the body; upgrade if contextualize starts writing them.
var retrievalContextRE = regexp.MustCompile(`\n` + regexp.QuoteMeta(retrievalContextMarker) + `\n> \*\*Retrieval context \(auto\):\*\* ([^\n]*)\n\n`)

// splitRetrievalContext removes the auto block from a raw article and
// returns its paragraph ("" when there is none) and the remaining text.
func splitRetrievalContext(content string) (paragraph, rest string) {
	loc := retrievalContextRE.FindStringSubmatchIndex(content)
	if loc == nil {
		return "", content
	}
	return content[loc[2]:loc[3]], content[:loc[0]] + content[loc[1]:]
}

// mergeRawArticle merges a raw article like an article, with the
// contextualize auto block taken out first and put back after: a
// one-sided block wins, and when both sides wrote different blocks the
// one that sorts first is kept, so both machines converge.
func mergeRawArticle(base, a, b string, picked *[]string) (string, bool) {
	if merged, ok := pickThreeWay(base, a, b); ok {
		return merged, true
	}
	paraBase, restBase := splitRetrievalContext(base)
	paraA, restA := splitRetrievalContext(a)
	paraB, restB := splitRetrievalContext(b)
	rest, ok := mergeArticle(restBase, restA, restB, picked)
	if !ok {
		return "", false
	}
	para, ok := pickThreeWay(paraBase, paraA, paraB)
	if !ok {
		first, second := lexOrder(paraA, paraB)
		para = first
		if para == "" {
			para = second
		}
	}
	if para == "" {
		return rest, true
	}
	merged, err := insertRetrievalContext(rest, para)
	if err != nil {
		return "", false
	}
	return merged, true
}

// mergeDriverCommand is the merge.scribe.driver value. A var so tests can
// point git at the test binary. The absolute path matters: LaunchAgents
// run with a short PATH.
var mergeDriverCommand = defaultMergeDriverCommand

func defaultMergeDriverCommand() string {
	binary := resolveScribeBinary()
	// Under launchd a Homebrew install is off the short PATH, and
	// resolveScribeBinary then names a missing ~/.local/bin/scribe. An
	// older scribe there predates merge-file; a path with a newline cannot
	// sit in a one-line shell command. This binary is the next best.
	if !fileExists(binary) || strings.ContainsAny(binary, "\n\r") || !binaryHasMergeFile(binary) {
		if self, err := os.Executable(); err == nil {
			binary = self
		}
	}
	return mergeDriverCommandFor(binary)
}

// mergeFileProbeTimeout bounds one binaryHasMergeFile probe. A var so a
// test can shorten it.
var mergeFileProbeTimeout = 5 * time.Second

// mergeFileProbes caches binaryHasMergeFile per path: sync registers the
// driver before every pull and doctor compares it, so probe once.
var mergeFileProbes sync.Map

// binaryHasMergeFile reports whether binary knows the merge-file command
// (`merge-file --help` exits 0).
func binaryHasMergeFile(binary string) bool {
	if v, ok := mergeFileProbes.Load(binary); ok {
		ok, _ := v.(bool)
		return ok
	}
	// Bounded: sync runs this before every pull and doctor runs it too.
	ctx, cancel := context.WithTimeout(context.Background(), mergeFileProbeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "merge-file", "--help")
	cmd.Stdout, cmd.Stderr = nil, nil
	ok := cmd.Run() == nil
	mergeFileProbes.Store(binary, ok)
	return ok
}

// mergeDriverCommandFor builds the driver line for binary. Git runs it
// through the shell. When the binary is gone (uninstalled, moved), git's
// own text merge runs instead: a driver that cannot start leaves %A
// untouched and marks the file conflicted with no markers, which a
// manual pull would then commit as one side silently. The same fallback
// runs when the binary exits with anything but 0 (merged) or 1 (conflict
// left with markers): a binary that predates merge-file fails with a
// usage error and leaves %A untouched. "--" keeps a %P that starts with
// "-" from parsing as a flag. Git expands %O/%A/%B/%P anywhere in the
// line, quotes included, so a "%" in the path is written "%%".
func mergeDriverCommandFor(binary string) string {
	q := strings.ReplaceAll(shellQuote(binary), "%", "%%")
	return "if [ -x " + q + " ]; then " + q + " merge-file -- %O %A %B %P; rc=$?; " +
		"if [ $rc -le 1 ]; then exit $rc; fi; " +
		"fi; " + // closes the -x test
		"git merge-file -L ours -L base -L theirs %A %O %B"
}

// ensureMergeDriver writes merge.scribe.driver into the KB's .git/config
// when it is missing or stale. Without .gitattributes lines that name
// merge=scribe the setting is inert, so it is safe on any KB.
func ensureMergeDriver(root string) error {
	if !isGitRepoRoot(root) {
		return nil
	}
	want := mergeDriverCommand()
	if runCmd(root, "git", "config", "--get", "merge.scribe.driver") == want {
		return nil
	}
	if out, err := runCmdErr(root, "git", "config", "merge.scribe.name", "scribe KB merge driver"); err != nil {
		return fmt.Errorf("git config merge.scribe.name: %s", redactGitOutput(out))
	}
	if out, err := runCmdErr(root, "git", "config", "merge.scribe.driver", want); err != nil {
		return fmt.Errorf("git config merge.scribe.driver: %s", redactGitOutput(out))
	}
	return nil
}

// dreamLeaseRel is the dream lease file (special_files.go).
const dreamLeaseRel = "scripts/dream-lease.json"

// gitattributesLines lists the .gitattributes lines a team KB needs: one
// for markdown (the driver picks the class) and one per registered
// non-markdown file it can merge. The dream lease stays out: its
// "remote wins" rule needs to know which side is upstream, which only
// the rebase fallback knows (in a manual `git merge` %A is the local side).
func gitattributesLines() []string {
	lines := []string{"*.md merge=scribe"}
	for rel, spec := range specialKBFiles {
		if strings.HasSuffix(rel, ".md") || strings.Contains(rel, "*") || spec.Class == classMachineLocal || rel == dreamLeaseRel {
			continue
		}
		lines = append(lines, rel+" merge=scribe")
	}
	sort.Strings(lines[1:])
	return lines
}

// gitattributesHeader is the comment line above the merge=scribe lines.
const gitattributesHeader = "# scribe merge driver (scribe merge-file); see `scribe doctor`"

// ensureGitattributes appends the missing merge=scribe lines to the KB's
// .gitattributes. Returns true when it wrote the file.
//
// .gitattributes is tracked, so a teammate can push it as a symlink: it
// is read with readWithinKB, and a non-regular file is never written.
func ensureGitattributes(root string) (bool, error) {
	path := filepath.Join(root, ".gitattributes")
	if fi, err := os.Lstat(path); err == nil && !fi.Mode().IsRegular() {
		return false, fmt.Errorf("%s is not a regular file (symlink or special): not touching it", path)
	}
	existing, err := readWithinKB(root, ".gitattributes")
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	missing, kept := gitattributesGaps(string(existing))
	if len(kept) > 0 {
		logGitattributesKeptOnce(root, kept)
	}
	if len(missing) == 0 {
		return false, nil
	}
	content := string(existing)
	if content != "" && !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	if !strings.Contains(content, gitattributesHeader) {
		content += gitattributesHeader + "\n"
	}
	content += strings.Join(missing, "\n") + "\n"
	return true, writeFileAtomic(path, []byte(content), 0o644)
}

// gitattributesGaps compares a .gitattributes with gitattributesLines by
// pattern, ignoring spacing. A pattern with a line that already sets
// merge=scribe is covered. One with a line that sets another merge
// attribute (merge=<driver>, -merge, !merge, plain merge) is the user's
// choice: it is returned in kept, and its line is never added.
func gitattributesGaps(existing string) (missing, kept []string) {
	ours := map[string]bool{}
	theirs := map[string]bool{}
	for line := range strings.SplitSeq(existing, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		for _, attr := range fields[1:] {
			switch {
			case attr == "merge=scribe":
				ours[fields[0]] = true
			case attr == "merge" || attr == "-merge" || attr == "!merge" || strings.HasPrefix(attr, "merge="):
				theirs[fields[0]] = true
			}
		}
	}
	for _, line := range gitattributesLines() {
		pattern := strings.Fields(line)[0]
		switch {
		case ours[pattern]:
		case theirs[pattern]:
			kept = append(kept, pattern)
		default:
			missing = append(missing, line)
		}
	}
	return missing, kept
}

// gitattributesKeptLogged holds the KBs whose kept patterns this process
// already logged, so a sync with several callers says it once.
var gitattributesKeptLogged sync.Map

func logGitattributesKeptOnce(root string, kept []string) {
	if _, seen := gitattributesKeptLogged.LoadOrStore(root, true); seen {
		return
	}
	logMsg("git", "not adding merge=scribe for %s: .gitattributes already sets a merge attribute there (your choice is kept)", sanitizeLogLine(strings.Join(kept, ", ")))
}

// mergeDriverCheck is the doctor `merge-driver` row. It shows for team
// KBs and for any KB whose .gitattributes names merge=scribe. Doctor only
// reports: sync sets the driver before every pull, and init sets it too.
func mergeDriverCheck(root string, team bool) (check, bool) {
	if !isGitRepoRoot(root) {
		return check{}, false
	}
	// readWithinKB: a pushed symlink (to /dev/zero, say) must not hang
	// or leak into doctor.
	attrs, readErr := readWithinKB(root, ".gitattributes")
	mentioned := false
	for line := range strings.SplitSeq(string(attrs), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "#") && strings.Contains(line, "merge=scribe") {
			mentioned = true
		}
	}
	missing, kept := gitattributesGaps(string(attrs))
	if !team && !mentioned {
		return check{}, false
	}
	row := check{Section: "state", Name: "merge-driver", Status: statusOK, Detail: "merge.scribe.driver set; .gitattributes maps KB files to merge=scribe"}
	driver := runCmd(root, "git", "config", "--get", "merge.scribe.driver")
	switch {
	case readErr != nil && !errors.Is(readErr, fs.ErrNotExist):
		row.Status, row.Detail = statusWarn, "cannot read .gitattributes: "+sanitizeLogLine(readErr.Error())
		row.Fix = "replace .gitattributes with a regular file; " + gitattributesFix(team)
	case len(missing) > 0:
		row.Status, row.Detail = statusWarn, fmt.Sprintf(".gitattributes lacks %d merge=scribe line(s) (e.g. %q): content conflicts stop the pull", len(missing), missing[0])
		row.Fix = gitattributesFix(team)
	case runCmd(root, "git", "--no-optional-locks", "status", "--porcelain", "--", ".gitattributes") != "":
		row.Status, row.Detail = statusWarn, ".gitattributes has merge=scribe lines that are not committed: other members do not get them"
		row.Fix = "commit and push .gitattributes"
	case driver == "":
		row.Status, row.Detail = statusWarn, "merge.scribe.driver is not set: git uses its built-in merge"
		row.Fix = "run `scribe sync`: it sets the driver in .git/config before each pull"
	case driver != mergeDriverCommand():
		row.Status, row.Detail = statusWarn, fmt.Sprintf("merge.scribe.driver is %q, expected %q", driver, mergeDriverCommand())
		row.Fix = "run `scribe sync`: it sets the driver in .git/config before each pull"
	}
	if row.Status == statusOK && len(kept) > 0 {
		row.Detail += fmt.Sprintf("; %s keep their own merge setting", sanitizeLogLine(strings.Join(kept, ", ")))
	}
	return row, true
}

// gitattributesFix says how a KB gets the missing merge=scribe lines. A
// team KB's sync adds and commits them; another KB that names the driver
// adds them by hand. Neither needs scribe init, which also rewrites the
// global agent handshake files.
func gitattributesFix(team bool) string {
	if team {
		return "run `scribe sync`: a team KB's sync adds the missing lines and commits them"
	}
	return "add these lines to .gitattributes, then commit and push it: " + strings.Join(gitattributesLines(), "; ")
}
