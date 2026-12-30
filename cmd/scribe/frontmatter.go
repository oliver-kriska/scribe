// frontmatter.go — article-level primitives shared by every command:
// frontmatter parsing, wikilink/title extraction, and the markdown
// walkers over the KB content dirs.
package main

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"

	"gopkg.in/yaml.v3"
)

// Frontmatter represents YAML frontmatter from a wiki article.
// Note: Created/Updated use `any` because Go's YAML parser auto-converts
// YYYY-MM-DD to time.Time. We handle both string and time.Time in code.
type Frontmatter struct {
	Title      string `yaml:"title"`
	Type       string `yaml:"type"`
	Created    any    `yaml:"created"`
	Updated    any    `yaml:"updated"`
	Domain     string `yaml:"domain"`
	Confidence string `yaml:"confidence"`
	Tags       any    `yaml:"tags"`
	Related    any    `yaml:"related"`
	Sources    any    `yaml:"sources"`
	// Aliases lists alternate titles that wikilinks may use to reference
	// this article. Borrowed from zk's `aliases:` convention: lets absorbed
	// content refer to an article by a variant spelling (e.g. "Hlidac shopu"
	// vs "Hlidac Shopu") without generating a missing-link warning. Orphan
	// and lint passes treat aliases as valid existing titles.
	Aliases any    `yaml:"aliases,omitempty"`
	Status  string `yaml:"status,omitempty"`
	Rolling bool   `yaml:"rolling,omitempty"`
	// Contributor records who first created the article — stamped
	// automatically at commit time (stampContributor) from the user
	// config or git identity. In shared team KBs this is the provenance
	// signal beyond git blame; dream's contradiction resolution may
	// consult it when weighing competing claims.
	Contributor string `yaml:"contributor,omitempty"`
	// Stack is intentionally `any`: scaffolding (project overview frontmatter,
	// LLM-written drops) sometimes ships it as a YAML list (`stack: [Go, ...]`)
	// and sometimes as a plain string ("Go + SQLite + CGO"). Both shapes are
	// valid in the corpus today; the lint pass walks frontmatter as raw maps,
	// so the typed struct only needs to *accept* the value, not normalize it.
	// Fields like Tags/Related/Sources use the same approach.
	Stack   any    `yaml:"stack,omitempty"`
	Verdict string `yaml:"verdict,omitempty"`
	Problem string `yaml:"problem,omitempty"`
	Depth   string `yaml:"depth,omitempty"`
	// Authority marks how load-bearing an article's claims are when two
	// sources contradict. Used by `scribe lint --resolve` to pick a winner.
	//   canonical — intentional decisions/policies; wins over everything
	//   opinion — raw captures, tweets, excerpts; loses by default
	//   contextual — curated solutions/patterns; wins over opinion
	// Absent = "contextual" for wiki pages, "opinion" for raw articles.
	Authority string `yaml:"authority,omitempty"`
	// IndexTier (Phase 5B) controls qmd ranking weight. Computed by
	// scribe from body length, heading count, and article type unless
	// the human pinned a specific value via IndexTierOverride.
	//   stub      — ≤80 words OR fetched_via=stub; excluded from search
	//   brief     — 81–199 words OR fxtwitter capture
	//   standard  — 200–1999 words; ordinary article
	//   deep      — 2000+ words OR ≥5 sections in sidecar
	//   reference — explicit human marker for canonical artifacts
	IndexTier         string `yaml:"index_tier,omitempty"`
	IndexTierOverride string `yaml:"index_tier_override,omitempty"`

	// Phase 6A typed relations. Each field replaces a slice of the
	// generic `related:` list with a typed edge whose semantics
	// `scribe lint --resolve` and Phase 6B contradiction detection
	// can reason about. Type-specific allowed sets:
	//   decision  — supersedes, superseded_by, contradicts
	//   solution  — applies_to (pattern), derived_from (research)
	//   pattern   — instance_of, specializes
	//   research  — extends, cited_by, informs
	// Untyped `related:` stays as the easy-out for genuinely loose
	// connections. Each typed field carries [[Wikilinks]] just like
	// related:; the typing is purely about what the edge *means*.
	Supersedes   any `yaml:"supersedes,omitempty"`
	SupersededBy any `yaml:"superseded_by,omitempty"`
	Contradicts  any `yaml:"contradicts,omitempty"`
	AppliesTo    any `yaml:"applies_to,omitempty"`
	DerivedFrom  any `yaml:"derived_from,omitempty"`
	InstanceOf   any `yaml:"instance_of,omitempty"`
	Specializes  any `yaml:"specializes,omitempty"`
	Extends      any `yaml:"extends,omitempty"`
	CitedBy      any `yaml:"cited_by,omitempty"`
	Informs      any `yaml:"informs,omitempty"`
	// RelationsLocked tells the LLM relation migrator (Phase 6A v2)
	// to leave this article alone. Useful for hand-curated cases.
	RelationsLocked bool `yaml:"relations_locked,omitempty"`
}

// statusSuperseded marks an article that a newer one replaces: a thin
// stub left by a merge, or a full decision/research record kept for
// history. The KB is append-only, so it stays on disk and resolvable by
// title, but scribe leaves it out of its generated outputs (_index.md,
// _backlinks.json) and of duplicate and orphan reports.
const statusSuperseded = "superseded"

// isSuperseded reports whether an article is marked superseded. The match
// ignores case and surrounding whitespace, so `status: Superseded` on a
// pattern (a type with no status enum to catch it) is still left out of the
// generated outputs; lint warns about the variant so the KB converges on the
// canonical lowercase spelling.
func isSuperseded(fm *Frontmatter) bool {
	return fm != nil && isSupersededStatus(fm.Status)
}

// isSupersededStatus is isSuperseded for a bare status value.
func isSupersededStatus(status string) bool {
	return strings.EqualFold(strings.TrimSpace(status), statusSuperseded)
}

// fmSpan locates a frontmatter block inside a file.
type fmSpan struct {
	YAMLStart int // first byte after the opening fence line
	YAMLEnd   int // start of the closing fence line (the YAML keeps its final "\n")
	BodyStart int // first byte after the closing fence line; len(s) at EOF
}

// looseFenceError names a line that sits where the closing fence
// belongs but is not one: "-----", "--- x", "---x". lint --fix rewrites
// it to a bare fence; the validator reports it by name.
type looseFenceError struct {
	Line       string
	Start, End int // byte offsets of the line (End excludes the newline)
}

func (e *looseFenceError) Error() string {
	return fmt.Sprintf("closing frontmatter fence must be exactly --- (found %q)", e.Line)
}

var (
	errNoFrontmatter   = errors.New("no frontmatter delimiter")
	errNoClosingFence  = errors.New("no closing frontmatter delimiter")
	fenceTrailingChars = " \t"
)

// isBareFence reports whether line is "---" plus optional trailing
// whitespace (CRLF tolerated).
func isBareFence(line string) bool {
	return strings.TrimRight(strings.TrimSuffix(line, "\r"), fenceTrailingChars) == "---"
}

// isLooseFence reports whether line starts with "---" and carries one
// more token and nothing else: the shapes a hand edit or a model
// produces when it means a fence.
func isLooseFence(line string) bool {
	t := strings.TrimRight(strings.TrimSuffix(line, "\r"), fenceTrailingChars)
	if !strings.HasPrefix(t, "---") || isBareFence(t) {
		return false
	}
	rest := strings.TrimLeft(t[3:], fenceTrailingChars)
	return rest != "" && !strings.ContainsAny(rest, fenceTrailingChars)
}

// frontmatterSpan is the one fence parser shared by the validator
// (parseFrontmatter, parseFrontmatterRaw), the fixer (autoFixArticle)
// and the duplicate scanner (stripFrontmatterBody). Three private
// variants used to disagree — the validator accepted any line starting
// with "---" as the close, the fixer required a bare fence — so --fix
// SKIPped files lint called clean, and a file closed with "-----"
// validated with the body folded into its YAML. The rule: the first
// line is a bare fence; the closing fence is the first later bare-fence
// line. A loose fence in that position is an error the fixer can repair.
func frontmatterSpan(s string) (fmSpan, error) {
	first, _, hasNL := strings.Cut(s, "\n")
	if !hasNL || !isBareFence(first) {
		return fmSpan{}, errNoFrontmatter
	}
	yamlStart := len(first) + 1
	pos := yamlStart
	for pos <= len(s) {
		line := s[pos:]
		next := len(s)
		if nl := strings.IndexByte(line, '\n'); nl >= 0 {
			line = line[:nl]
			next = pos + nl + 1
		}
		if isBareFence(line) {
			return fmSpan{YAMLStart: yamlStart, YAMLEnd: pos, BodyStart: next}, nil
		}
		if isLooseFence(line) {
			return fmSpan{}, &looseFenceError{Line: line, Start: pos, End: pos + len(line)}
		}
		if next == len(s) {
			break
		}
		pos = next
	}
	return fmSpan{}, errNoClosingFence
}

// parseFrontmatter extracts YAML frontmatter from markdown content.
func parseFrontmatter(content []byte) (*Frontmatter, error) {
	s := string(content)
	span, err := frontmatterSpan(s)
	if err != nil {
		return nil, err
	}
	yamlBytes := []byte(s[span.YAMLStart:span.YAMLEnd])
	var fm Frontmatter
	if err := yaml.Unmarshal(yamlBytes, &fm); err != nil {
		// Handle duplicate keys
		deduped := deduplicateYAMLKeys(string(yamlBytes))
		if err2 := yaml.Unmarshal([]byte(deduped), &fm); err2 != nil {
			return nil, fmt.Errorf("invalid YAML: %w", err)
		}
	}
	return &fm, nil
}

// parseFrontmatterRaw extracts raw YAML map for field presence checking.
// Handles duplicate keys (common in LLM-generated frontmatter) by deduplicating
// before parsing — last value wins, matching Python's yaml.safe_load behavior.
func parseFrontmatterRaw(content []byte) (map[string]any, error) {
	s := string(content)
	span, err := frontmatterSpan(s)
	if err != nil {
		return nil, err
	}
	yamlBytes := []byte(s[span.YAMLStart:span.YAMLEnd])
	var raw map[string]any
	if err := yaml.Unmarshal(yamlBytes, &raw); err != nil {
		// Go's yaml.v3 rejects duplicate keys. Try deduplicating.
		deduped := deduplicateYAMLKeys(string(yamlBytes))
		if err2 := yaml.Unmarshal([]byte(deduped), &raw); err2 != nil {
			return nil, fmt.Errorf("invalid YAML: %w", err)
		}
	}
	return raw, nil
}

// deduplicateYAMLKeys removes duplicate top-level keys, keeping the last occurrence.
func deduplicateYAMLKeys(yamlStr string) string {
	// YAML that already parses needs no repair — and the line surgery
	// below can only damage it. A flow collection or quoted scalar that
	// spans lines puts value text at column 0, which the line scanner
	// misreads as a top-level key: on "a: {x: 1,\ny: 2}\ny: 9" it would
	// blank the continuation line as a "duplicate" of the real y: key
	// and corrupt the flow map (found by FuzzDeduplicateYAMLKeys). Both
	// callers only invoke dedup after a parse failure, so this guard is
	// normally a no-op; it exists to keep the function's contract honest
	// standalone — output is parseable whenever the input was.
	var probe map[string]any
	if yaml.Unmarshal([]byte(yamlStr), &probe) == nil {
		return yamlStr
	}
	lines := strings.Split(yamlStr, "\n")
	seen := make(map[string]int) // key -> last line index
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		// Only top-level keys (no leading whitespace, has colon)
		if !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "\t") {
			if colonIdx := strings.Index(trimmed, ":"); colonIdx > 0 {
				key := trimmed[:colonIdx]
				if prev, exists := seen[key]; exists {
					lines[prev] = "" // blank out earlier occurrence
				}
				seen[key] = i
			}
		}
	}
	var result []string
	for _, line := range lines {
		if line != "" || len(result) == 0 {
			result = append(result, line)
		}
	}
	return strings.Join(result, "\n")
}

// extractWikilinks returns all [[Target]] links from markdown content.
// Strips fenced code blocks AND inline code spans before scanning to avoid
// false positives from code (see codeRanges). A code span inside the link
// text stays: [[The `foo` flag]] yields "The `foo` flag".
// Handles piped links [[Target|Display]] by extracting just the target, and
// titles hard-wrapped over two or three lines (see unwrapLinkText).
func extractWikilinks(content []byte) []string {
	cleaned := stripCode(content)
	matches := wikilinkRE.FindAllSubmatch(cleaned, -1)
	seen := make(map[string]bool)
	var links []string
	for _, m := range matches {
		target := unwrapLinkText(string(m[1]))
		// Handle piped links: [[Target|Display Text]]
		if idx := strings.Index(target, "|"); idx > 0 {
			target = target[:idx]
		}
		target = strings.TrimSpace(target)
		if target != "" && !seen[target] {
			seen[target] = true
			links = append(links, target)
		}
	}
	return links
}

// extractTitleFast extracts the title from frontmatter using regex.
// Faster than full YAML parsing when only the title is needed.
func extractTitleFast(content []byte) string {
	m := titleLineRE.FindSubmatch(content)
	if m == nil {
		return ""
	}
	return string(m[1])
}

// walkArticles walks all .md files in wiki dirs, skipping meta files and _-prefixed files.
// Use this for title collection and article enumeration.
// readRegularFile is os.ReadFile that refuses symlinks. Use it for any
// path that content from outside this process can place: raw/ and wiki/
// in a team KB, and the README/CLAUDE.md of a project being extracted.
// errNotRegularFile is readRegularFile's refusal: path is a symlink or
// a special file. Callers that skip such files on purpose test for it
// with errors.Is so they can tell a refusal from a failed read.
var errNotRegularFile = errors.New("not a regular file (symlink or special) — refusing to read")

func readRegularFile(path string) ([]byte, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: %w", path, errNotRegularFile)
	}
	return os.ReadFile(path)
}

// readWithinKB reads rel, a KB-relative path taken from KB content (a
// tracked file a teammate can push), refusing anything that leaves the KB:
// absolute paths, ".." traversal, a symlinked parent that resolves
// outside root, and a symlink or special file at rel itself.
func readWithinKB(root, rel string) ([]byte, error) {
	if rel == "" || filepath.IsAbs(rel) {
		return nil, fmt.Errorf("%q: not a KB-relative path", rel)
	}
	abs := filepath.Join(root, filepath.Clean(rel))
	if !pathWithinRoot(root, abs) || symlinkEscapes(root, abs) {
		return nil, fmt.Errorf("%q resolves outside the KB", rel)
	}
	return readRegularFile(abs)
}

func walkArticles(root string, fn func(path string, content []byte) error) error {
	return walkMarkdown(root, true, fn)
}

// walkAllMarkdown walks all .md files in wiki dirs, including _-prefixed files.
// Use this for wikilink scanning (links in _index.md should still count).
func walkAllMarkdown(root string, fn func(path string, content []byte) error) error {
	return walkMarkdown(root, false, fn)
}

func walkMarkdown(root string, skipUnderscored bool, fn func(path string, content []byte) error) error {
	_, err := walkMarkdownCounting(root, skipUnderscored, fn)
	return err
}

// walkMarkdownCounting is walkMarkdown that also reports how many
// directories or files it could not read, so callers can say so instead of
// silently under-counting.
func walkMarkdownCounting(root string, skipUnderscored bool, fn func(path string, content []byte) error) (int, error) {
	skipped := 0
	walkSkipped, err := walkMarkdownPaths(root, skipUnderscored, func(path string) error {
		content, err := os.ReadFile(path)
		if err != nil {
			skipped++
			return nil //nolint:nilerr // count unreadable, continue walk
		}
		return fn(path, content)
	})
	return skipped + walkSkipped, err
}

// walkMarkdownPaths is the walk behind walkMarkdown without the read:
// it hands fn each markdown path walkMarkdown would read, in the same
// order, and counts the directories it could not list. Callers that
// read in bulk (findSecretsInKB) use it to dedupe paths before paying
// for the read.
func walkMarkdownPaths(root string, skipUnderscored bool, fn func(path string) error) (int, error) {
	skipped := 0
	for _, dir := range wikiDirs {
		dirPath := filepath.Join(root, dir)
		if _, err := os.Stat(dirPath); os.IsNotExist(err) {
			continue
		}
		// WalkDir, not Walk: it takes file types from the directory
		// listing instead of an lstat per file, which on a 17k-article
		// KB is most of the walk's cost (#178). Like Walk it does not
		// follow symlinks, including a symlinked dirPath itself.
		err := filepath.WalkDir(dirPath, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				skipped++
				return nil //nolint:nilerr // count unreadable, continue walk
			}
			if d.IsDir() {
				return nil
			}
			// A symlinked file shows up here with its link type;
			// ReadFile would follow it out of the KB.
			if d.Type()&fs.ModeSymlink != 0 {
				return nil
			}
			if !strings.HasSuffix(path, ".md") {
				return nil
			}
			if skipFiles[d.Name()] {
				return nil
			}
			if strings.HasPrefix(d.Name(), ".") {
				return nil
			}
			if skipUnderscored && strings.HasPrefix(d.Name(), "_") {
				return nil
			}
			return fn(path)
		})
		if err != nil {
			return skipped, err
		}
	}
	return skipped, nil
}

// readFilesParallel reads paths on GOMAXPROCS workers and calls fn with
// each file's index and content. Reads go through readRegularFile, so a
// symlink (which could point out of the KB) or a special file such as a
// FIFO (which would block the read) is skipped on purpose rather than
// followed. fn runs concurrently, so it must only write to state owned
// by index i. doctor's whole-KB scans (secrets, conflict markers) read
// ~18k files on a large KB, and one after another that read alone ate
// the sub-second budget (#178).
//
// unreadable[i] is true when paths[i] should have been read but could
// not be (permissions, EMFILE), so a caller can say its scan was
// incomplete instead of reporting clean. A file skipped on purpose is
// not unreadable, and neither is a missing one: git ls-files --cached
// still lists a tracked file deleted in the working tree until the
// deletion is committed, and a missing file has no content to scan.
func readFilesParallel(paths []string, fn func(i int, content []byte)) (unreadable []bool) {
	unreadable = make([]bool, len(paths))
	workers := min(runtime.GOMAXPROCS(0), len(paths))
	var next atomic.Int64
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for {
				i := int(next.Add(1)) - 1
				if i >= len(paths) {
					return
				}
				content, err := readRegularFile(paths[i])
				if err != nil {
					unreadable[i] = !errors.Is(err, errNotRegularFile) && !errors.Is(err, fs.ErrNotExist)
					continue
				}
				fn(i, content)
			}
		})
	}
	wg.Wait()
	return unreadable
}

// countLines counts lines in a byte slice.
func countLines(content []byte) int {
	scanner := bufio.NewScanner(strings.NewReader(string(content)))
	n := 0
	for scanner.Scan() {
		n++
	}
	return n
}

// relPath returns path relative to root, or the original path on error.
func relPath(root, path string) string {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return path
	}
	return rel
}
