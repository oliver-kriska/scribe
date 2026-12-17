// sync_discover.go — sync Phase 1/1.5: project discovery (Claude + Codex
// session dirs, worktree folding, source filters) and drop/research file
// collection from tracked projects.
package main

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	_ "github.com/mattn/go-sqlite3"
	"gopkg.in/yaml.v3"
)

// repoYAMLDoc is the wiki/.repo.yaml written for a newly discovered project.
type repoYAMLDoc struct {
	Name   string `yaml:"name"`
	Path   string `yaml:"path"`
	Domain string `yaml:"domain"`
	Remote string `yaml:"remote,omitempty"`
	Branch string `yaml:"branch"`
}

// stripRemoteCredentials drops the userinfo from a git remote URL
// (https://user:token@host/x → https://host/x). scp-style remotes
// (git@host:x) carry a username, never a secret, and pass through.
func stripRemoteCredentials(remote string) string {
	if !strings.Contains(remote, "://") {
		return remote
	}
	u, err := url.Parse(remote)
	if err != nil {
		// Unparseable but URL-shaped: cut everything up to the last '@'
		// of the authority rather than risk writing a token.
		scheme, rest, _ := strings.Cut(remote, "://")
		authority, path, _ := strings.Cut(rest, "/")
		if at := strings.LastIndex(authority, "@"); at >= 0 {
			authority = authority[at+1:]
		}
		return scheme + "://" + authority + "/" + path
	}
	u.User = nil
	return u.String()
}

// discover scans ~/.claude/projects/ for new projects and adds them to the manifest.
func (s *SyncCmd) discover(root string, manifest *Manifest, cfg *ScribeConfig) (int, error) {
	claudeDir := cfg.ClaudeProjectsDir
	if !dirExists(claudeDir) {
		return 0, nil
	}

	entries, err := os.ReadDir(claudeDir)
	if err != nil {
		return 0, fmt.Errorf("read claude projects dir: %w", err)
	}

	discovered := 0
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		// Prefer the verbatim cwd from the session JSONL; fall back to the
		// lossy name-decode. Without this, project paths containing '_' or
		// '.' (which Claude encodes as '-') never resolve and are silently
		// skipped — even though the session file records the exact path.
		decoded := resolveClaudeProjectPath(filepath.Join(claudeDir, entry.Name()), entry.Name())
		if decoded == "" || !dirExists(decoded) {
			continue
		}

		if manifest.isIgnored(decoded) {
			continue
		}

		// Source filters (sources.include / sources.exclude in
		// scribe.yaml) gate discovery before the manifest ever sees the
		// path. Quiet skip — the filter is explicit user config.
		if !sourceAllowed(cfg, decoded) {
			continue
		}

		// Linked worktrees fold into the main repo's project instead of
		// enrolling as their own — see worktreeMainRoot. The worktree
		// path is recorded for drop/research collection.
		if main := worktreeMainRoot(decoded); main != "" {
			if n, changed := s.foldWorktree(root, manifest, cfg, decoded, main, "claude"); changed {
				discovered += n
			}
			continue
		}

		if !hasSignificantContent(decoded) {
			continue
		}

		canon := canonicalizePath(decoded)
		if existing, exists := manifest.Projects[canon]; exists {
			// Project already known. If it was previously surfaced via
			// Codex only, record that Claude has now seen it too (so
			// `discovered_from` promotes to "both") and persist.
			if existing.DiscoveredSource() != "claude" && existing.DiscoveredSource() != "both" {
				if !s.DryRun {
					existing.MergeDiscoveredFrom("claude")
					if err := manifest.save(); err != nil {
						logPhaseFailure("sync", "manifest save", err)
					}
				}
			}
			continue
		}

		domain := manifest.resolveDomain(decoded)
		status := discoveryStatus(cfg)
		pname := manifest.uniqueName(projectName(decoded), decoded)
		logMsg("sync", " DISCOVERED%s: %s -> %s (domain: %s)", pendingTag(status), pname, decoded, domain)
		discovered++

		if s.DryRun {
			continue
		}

		manifest.Projects[canon] = &ProjectEntry{
			Path:           canon,
			Name:           pname,
			Domain:         domain,
			DiscoveredFrom: "claude",
			Status:         status,
		}
		if err := manifest.save(); err != nil {
			logPhaseFailure("sync", "manifest save", err)
		}

		// Create .repo.yaml in the project's wiki directory — approved
		// projects only; a pending project gets its KB dir when the user
		// approves it, not before.
		if status != statusPending {
			ensureRepoYAML(root, decoded, pname, domain)
		}
	}

	codexCount, err := s.discoverCodex(root, manifest, cfg)
	if err != nil {
		logPhaseFailure("sync", "codex discovery", err)
	}
	discovered += codexCount

	return discovered, nil
}

// foldWorktree handles a discovered path that turned out to be a linked
// worktree of `main`: the worktree is recorded on the main project's
// entry (creating that entry first when the main repo was never itself
// discovered). `source` is the scanner that found it ("claude" or
// "codex"). Returns (newProjects, changed). The worktree inherits the
// main repo's filters — a worktree of an ignored/filtered repo is
// dropped entirely.
func (s *SyncCmd) foldWorktree(root string, manifest *Manifest, cfg *ScribeConfig, worktree, main, source string) (int, bool) {
	if manifest.isIgnored(main) || !sourceAllowed(cfg, main) {
		return 0, false
	}
	// The discovered path is a session cwd, which is often a
	// SUBDIRECTORY of the worktree. Drops and .claude/research live at
	// the worktree root — record that, or collection scans the wrong
	// dir forever.
	if top := runCmd(worktree, "git", "rev-parse", "--show-toplevel"); top != "" {
		worktree = top
	}
	worktreeCanon := canonicalizePath(worktree)
	mainCanon := canonicalizePath(main)

	// A pre-existing entry for the worktree itself (enrolled before
	// folding existed) keeps working until the user ignores it — doctor
	// flags those. Don't also record it on the main entry, or its drops
	// would be collected twice.
	if _, ok := manifest.Projects[worktreeCanon]; ok {
		return 0, false
	}

	if existing, ok := manifest.Projects[mainCanon]; ok {
		if s.DryRun || !existing.recordWorktree(worktree) {
			return 0, false
		}
		logMsg("sync", " [%s] %s — recorded for drop/research collection", existing.Name, describeWorktreeFold(worktree, main))
		if err := manifest.save(); err != nil {
			logPhaseFailure("sync", "manifest save", err)
		}
		return 0, true
	}

	if !hasSignificantContent(main) {
		return 0, false
	}
	domain := manifest.resolveDomain(main)
	status := discoveryStatus(cfg)
	mname := manifest.uniqueName(projectName(main), main)
	logMsg("sync", " DISCOVERED (via %s worktree)%s: %s -> %s (domain: %s)", source, pendingTag(status), mname, main, domain)
	if s.DryRun {
		return 1, true
	}
	manifest.Projects[mainCanon] = &ProjectEntry{
		Path:           mainCanon,
		Name:           mname,
		Domain:         domain,
		DiscoveredFrom: source,
		Status:         status,
		Worktrees:      []string{worktree},
	}
	if err := manifest.save(); err != nil {
		logPhaseFailure("sync", "manifest save", err)
	}
	if status != statusPending {
		ensureRepoYAML(root, main, mname, domain)
	}
	return 1, true
}

// discoveryStatus returns the manifest status for a newly discovered
// project: pending by default, empty (= approved, byte-identical to
// pre-approval manifests) when sync.auto_approve is set.
func discoveryStatus(cfg *ScribeConfig) string {
	if cfg != nil && cfg.Sync.AutoApprove {
		return ""
	}
	return statusPending
}

// pendingTag renders the log suffix for a discovery line.
func pendingTag(status string) string {
	if status == statusPending {
		return " (pending approval)"
	}
	return ""
}

// ensureRepoYAML creates a .repo.yaml in the KB project directory if it doesn't exist.
func ensureRepoYAML(root, projectPath, pname, domain string) {
	// Determine the wiki directory for this project.
	wikiDir := filepath.Join(root, "projects", strings.ToLower(filepath.Base(projectPath)))
	if domain != "general" {
		candidate := filepath.Join(root, "projects", strings.ToLower(domain))
		if dirExists(candidate) {
			wikiDir = candidate
		}
	}

	if err := os.MkdirAll(wikiDir, 0o755); err != nil {
		logMsg("sync", "   mkdir %s: %v", wikiDir, err)
		return
	}

	repoYAML := filepath.Join(wikiDir, ".repo.yaml")
	if fileExists(repoYAML) {
		return
	}

	remote := gitRemoteURL(projectPath)
	branch := gitBranch(projectPath)
	if branch == "" {
		branch = "main"
	}

	// wiki/ is committed (and pushed, in a team KB), so the remote loses
	// any userinfo first: an origin like https://user:TOKEN@host/repo
	// would otherwise publish the token. yaml.Marshal quotes the values,
	// so a path or remote with a newline cannot add keys to the file.
	data, err := yaml.Marshal(repoYAMLDoc{
		Name:   pname,
		Path:   projectPath,
		Domain: domain,
		Remote: stripRemoteCredentials(remote),
		Branch: branch,
	})
	if err != nil {
		logMsg("sync", "   encode %s: %v", repoYAML, err)
		return
	}
	if err := writeFileAtomic(repoYAML, data, 0o644); err != nil {
		logMsg("sync", "   write %s: %v", repoYAML, err)
		return
	}
	logMsg("sync", "   created %s", repoYAML)
}

// unprocessedDropFiles returns the drop files in a project's checkout(s)
// that the next sync would collect: top-level *.md under .claude/<kb>/
// in the main checkout plus recorded worktrees (drop files written in a
// worktree can be branch-specific and never appear in the main checkout),
// newer than last_drop_processed, and whose bytes are not already
// processed. Processed bytes are those in the consumed ledger plus those
// of any drop at or before the stamp: a new worktree copies the
// gitignored drop dir, so an old drop reappears there with a fresh
// mtime. Identical new drops in two checkouts are returned once.
// Shared by collectDropFiles and `scribe status` so the status backlog
// counts exactly the set sync will pick up.
func unprocessedDropFiles(kb string, entry *ProjectEntry, consumed dropDigestSet) []string {
	var newer, older []string
	for _, base := range entry.collectionPaths() {
		dropDir := filepath.Join(base, ".claude", kb)
		if !dirExists(dropDir) {
			continue
		}
		drops, err := filepath.Glob(filepath.Join(dropDir, "*.md"))
		if err != nil || len(drops) == 0 {
			continue
		}
		dirNewer := filterNewerThan(drops, entry.LastDropProcessed)
		isNewer := make(map[string]bool, len(dirNewer))
		for _, d := range dirNewer {
			isNewer[d] = true
		}
		for _, d := range drops {
			if !isNewer[d] {
				older = append(older, d)
			}
		}
		newer = append(newer, dirNewer...)
	}
	// Most runs find nothing newer: skip hashing the old drops then.
	if len(newer) == 0 {
		return nil
	}
	processed := dropDigestSet{}
	maps.Copy(processed, consumed)
	for _, d := range older {
		if data, err := readRegularFile(d); err == nil {
			processed[sha256.Sum256(data)] = struct{}{}
		}
	}
	var unprocessed []string
	for _, d := range newer {
		data, err := readRegularFile(d)
		if err != nil {
			continue
		}
		sum := sha256.Sum256(data)
		if _, done := processed[sum]; done {
			continue
		}
		processed[sum] = struct{}{}
		unprocessed = append(unprocessed, d)
	}
	return unprocessed
}

// collectDropFiles gathers unprocessed drop files from each project's
// .claude/<kb-name>/ dir (e.g. .claude/scribe/, or a renamed KB's own
// folder). Returns total count of collected drops.
func (s *SyncCmd) collectDropFiles(root string, manifest *Manifest) int {
	totalDrops := 0
	kb := kbName(root)
	cfg := loadConfig(root)
	consumed := loadConsumedDrops(root)

	// pname comes from entry.Name, NOT the manifest map key: the key is
	// now a canonical filesystem path (see manifest.go), and staging dir
	// / log lines must stay short display names — mirrors the same
	// "never leak the path key into KB naming" rule extractProject's
	// pname parameter follows (sync_extract.go).
	for _, entry := range manifest.Projects {
		if !entry.IsApproved() || !sourceAllowed(cfg, entry.Path) {
			continue
		}
		pname := entry.Name
		unprocessed := unprocessedDropFiles(kb, entry, consumed)
		if len(unprocessed) == 0 {
			continue
		}

		staging := filepath.Join(root, "output", "drops-"+pname)
		if err := os.MkdirAll(staging, 0o755); err != nil {
			logMsg("sync", " [%s] mkdir %s: %v", pname, staging, err)
			continue
		}

		staged := dropDigestSet{}
		for _, d := range stagedDropDigests(staging) {
			staged[d] = struct{}{}
		}
		for _, d := range unprocessed {
			data, err := readRegularFile(d)
			if err != nil {
				continue
			}
			// Collision-safe: a worktree and the main checkout can each
			// carry a same-named drop, and a deferred drop from the
			// previous run may still be staged.
			// A drop still staged from an earlier run (deferred, or its
			// extraction failed) is collected again, because the manifest
			// stamp only advances when something is consumed. Without
			// this check every such run added another suffixed copy:
			// 3 drops became 133 staged files over ~45 failed syncs.
			sum := sha256.Sum256(data)
			if _, ok := staged[sum]; ok {
				continue
			}
			dest := stagedDropDest(staging, d)
			if err := os.WriteFile(dest, data, 0o644); err != nil {
				logMsg("sync", " [%s] write %s: %v", pname, dest, err)
				continue
			}
			staged[sum] = struct{}{}
		}

		logMsg("sync", " [%s] %d drop file(s) collected", pname, len(unprocessed))
		totalDrops += len(unprocessed)
	}

	return totalDrops
}

// filterNewerThan returns the files modified after the RFC3339 cutoff.
// Empty cutoff means everything is new; an unparseable cutoff means
// nothing is (preserving the pre-worktree collector behavior).
func filterNewerThan(files []string, cutoff string) []string {
	if cutoff == "" {
		return files
	}
	t, err := time.Parse(time.RFC3339, cutoff)
	if err != nil {
		return nil
	}
	var out []string
	for _, f := range files {
		info, err := os.Stat(f)
		if err == nil && info.ModTime().After(t) {
			out = append(out, f)
		}
	}
	return out
}

// researchFile is one collected .claude/research/ markdown file: its
// absolute path plus its path relative to the research dir it came from
// (used for the flattened destination name).
type researchFile struct {
	path string
	rel  string
}

// collectResearchFiles gathers unprocessed .claude/research/**/*.md files from tracked projects
// and copies them into raw/articles/ with proper frontmatter for the absorb pipeline.
// comparableResearchBody returns a collected research article's body with
// its leading YAML frontmatter and any inserted retrieval-context block
// stripped, so two copies can be compared for a genuine source change
// regardless of contextualize enrichment or frontmatter timestamp churn.
// Used to make collection idempotent: an mtime bump with identical bytes
// must not clobber the enriched dest.
func comparableResearchBody(content string) string {
	body := content
	// Drop leading frontmatter.
	if strings.HasPrefix(body, "---") {
		if end := strings.Index(body[3:], "\n---"); end >= 0 {
			after := body[3+end+len("\n---"):]
			if _, rest, ok := strings.Cut(after, "\n"); ok {
				body = rest
			} else {
				body = ""
			}
		}
	}
	// Drop an inserted retrieval-context block (marker line + blockquote
	// up to the following blank line).
	if before, after, ok := strings.Cut(body, retrievalContextMarker); ok {
		if _, tail, ok2 := strings.Cut(after, "\n\n"); ok2 {
			body = before + tail
		} else {
			body = before
		}
	}
	return strings.TrimSpace(body)
}

// collectOutcome is the per-file result tallied by collectResearchFiles.
type collectOutcome int

const (
	collectFailed collectOutcome = iota
	collectWrote
	collectSkipped
)

// deriveResearchTitle turns a flattened research filename into a display
// title: strip a trailing .md and any leading YYYY-MM-DD- date prefix, then
// title-case the remaining hyphen-separated words.
func deriveResearchTitle(flatName string) string {
	title := strings.TrimSuffix(flatName, ".md")
	// Strip date prefix if present (e.g. "2026-04-09-topic" → "topic").
	parts := strings.SplitN(title, "-", 4)
	if len(parts) >= 4 && len(parts[0]) == 4 && len(parts[1]) == 2 && len(parts[2]) == 2 {
		title = parts[3]
	}
	title = strings.ReplaceAll(title, "-", " ")
	words := strings.Fields(title)
	for i, w := range words {
		// First rune, not first byte: "élan" used to become "\xc3\x89lan"
		// with a broken lead byte in the title.
		r, size := utf8.DecodeRuneInString(w)
		if size > 0 {
			words[i] = string(unicode.ToUpper(r)) + w[size:]
		}
	}
	return strings.Join(words, " ")
}

// collectOneResearchFile builds the dest article for one research file
// (adding frontmatter when the source lacks it) and writes it unless an
// unchanged copy already exists. The idempotency check skips a source whose
// bytes are unchanged so a mere mtime bump (git checkout, rsync, touch) does
// not clobber the contextualize enrichment and force a re-contextualize.
// researchDestName is the raw/articles name a research file gets: the
// project name plus its path under .claude/research, flattened.
func researchDestName(pname, rel string) string {
	return fmt.Sprintf("research-%s-%s", pname, strings.ReplaceAll(rel, string(filepath.Separator), "-"))
}

// ensureSourcePath adds a source_path line to content's frontmatter when it
// has none. Content without a closed frontmatter block is returned as is.
func ensureSourcePath(content, sourcePath string) string {
	trimmed := strings.TrimLeft(content, " \t\r\n")
	if !strings.HasPrefix(trimmed, "---\n") {
		return content
	}
	rest := trimmed[len("---\n"):]
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return content
	}
	for line := range strings.SplitSeq(rest[:end], "\n") {
		if strings.HasPrefix(line, "source_path:") {
			return content
		}
	}
	return "---\n" + fmt.Sprintf("source_path: %q\n", sourcePath) + rest
}

func (s *SyncCmd) collectOneResearchFile(f researchFile, destDir, domain, pname string) collectOutcome {
	data, err := readRegularFile(f.path)
	if err != nil {
		return collectFailed
	}

	// Build a flat dest filename from the relative path within research/.
	flatName := strings.ReplaceAll(f.rel, string(filepath.Separator), "-")
	content := string(data)

	// Add frontmatter if missing. A file with its own frontmatter still
	// gets source_path, which the sources.exclude hold reads (rawExcluder).
	if strings.HasPrefix(strings.TrimSpace(content), "---") {
		content = ensureSourcePath(content, f.path)
	} else {
		fm := fmt.Sprintf("---\ntitle: %q\nsource_path: %q\ningested_at: %q\nformat: markdown\ndomain: %s\nproject: %s\n---\n\n",
			deriveResearchTitle(flatName), f.path, time.Now().UTC().Format(time.RFC3339), domain, pname)
		content = fm + content
	}

	destName := researchDestName(pname, f.rel)
	dest := filepath.Join(destDir, destName)

	if existing, rerr := os.ReadFile(dest); rerr == nil &&
		comparableResearchBody(string(existing)) == comparableResearchBody(content) {
		return collectSkipped
	}

	if s.DryRun {
		logMsg("sync", " [%s] would collect research: %s", pname, f.rel)
		return collectWrote
	}

	if err := os.WriteFile(dest, []byte(content), 0o644); err != nil {
		logPhaseDegraded("sync", "research collection", " [%s] failed to write %s: %v", pname, destName, err)
		return collectFailed
	}

	logMsg("sync", " [%s] collected research: %s → %s", pname, f.rel, destName)
	return collectWrote
}

func (s *SyncCmd) collectResearchFiles(root string, manifest *Manifest) int {
	total := 0
	cfg := loadConfig(root)

	// pname comes from entry.Name — see the matching comment in
	// collectDropFiles above.
	for _, entry := range manifest.Projects {
		if !entry.IsApproved() || !sourceAllowed(cfg, entry.Path) {
			continue
		}
		pname := entry.Name
		// Scan the main checkout plus recorded worktrees — research
		// written in a worktree can be branch-specific and worth
		// keeping even though extraction only runs on the main path.
		var unscanned []researchFile
		for _, base := range entry.collectionPaths() {
			researchDir := filepath.Join(base, ".claude", "research")
			if !dirExists(researchDir) {
				continue
			}

			// Walk the entire research directory tree for .md files.
			var files []string
			// sources.exclude also covers paths inside a project, so one
			// research subfolder can be kept out without dropping the project.
			_ = filepath.WalkDir(researchDir, func(path string, d os.DirEntry, err error) error {
				if err != nil {
					return nil //nolint:nilerr // skip unreadable entries, continue walk
				}
				if sourceExcluded(cfg, path) {
					if d.IsDir() {
						return filepath.SkipDir
					}
					return nil
				}
				if d.IsDir() {
					return nil
				}
				if strings.HasSuffix(path, ".md") {
					files = append(files, path)
				}
				return nil
			})

			// Filter to files newer than last scan.
			for _, f := range filterNewerThan(files, entry.LastResearchScanned) {
				rel, _ := filepath.Rel(researchDir, f)
				unscanned = append(unscanned, researchFile{path: f, rel: rel})
			}
		}

		if len(unscanned) == 0 {
			continue
		}

		destDir := filepath.Join(root, "raw", "articles")
		domain := entry.Domain
		if domain == "" {
			domain = "general"
		}

		collected := 0
		skipped := 0
		for _, f := range unscanned {
			switch s.collectOneResearchFile(f, destDir, domain, pname) {
			case collectWrote:
				collected++
			case collectSkipped:
				skipped++
			}
		}

		total += collected

		if skipped > 0 {
			logMsg("sync", " [%s] %d research file(s) unchanged, skipped", pname, skipped)
		}

		// Update timestamp in manifest for this project. A skip is a
		// successful no-op, so advance past it too — otherwise an unchanged
		// file with a bumped mtime is re-walked (and re-compared) every sync.
		if !s.DryRun && (collected > 0 || skipped > 0) {
			manifestMu.Lock()
			entry.LastResearchScanned = time.Now().UTC().Format(time.RFC3339)
			if err := manifest.save(); err != nil {
				logPhaseFailure("sync", "manifest save", err)
			}
			manifestMu.Unlock()
		}
	}

	return total
}
