package main

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// SourcesConfig scopes which project paths discovery may enroll. The
// shared-KB use case: a dev runs two KBs (private + team) and uses
// include/exclude to keep personal projects out of the team repo and
// vice versa. Filters apply at discovery time only — projects already
// in the manifest are managed via `scribe projects`. Exclude also applies
// to files inside a project: research files under an excluded path are not
// collected, and raw articles collected from one are not absorbed or
// contextualized (rawExcluder). Patterns are paths on this machine.
//
// Pattern semantics (see sourcePatternMatches):
//   - plain path → matches itself and everything beneath it
//     ("~/work" covers ~/work/api and ~/work/api/sub)
//   - glob (*, ?, [) → filepath.Match against the path and each of its
//     ancestors ("~/work-*" covers ~/work-foo and ~/work-foo/inner)
//   - a trailing "/**" is accepted and means the same as the plain form
type SourcesConfig struct {
	// Include: when non-empty, a project path must match at least one
	// entry to be discovered. Empty = everything allowed.
	Include []string `yaml:"include"`
	// Exclude: a path matching any entry is never discovered, even if
	// it also matches an include. Exclude always wins.
	Exclude []string `yaml:"exclude"`
	// AllowedRemotes: when non-empty, a project must have a git origin
	// remote whose normalized URL (see normalizeRemoteURL) matches one
	// of these entries on a path-segment boundary — "github.com/myorg"
	// covers github.com/myorg/api but not github.com/myorg-fork/api.
	// Repos WITHOUT an origin remote are rejected outright: in a team
	// KB this is the guard that only org repos get discovered, no
	// matter where members keep their checkouts, so an unidentifiable
	// repo can't slip through. Entries accept any remote spelling
	// (https://, git@host:, bare host/org) — both sides normalize.
	AllowedRemotes []string `yaml:"allowed_remotes"`
}

// unionPaths returns base followed by the entries of extra that aren't
// already present, de-duplicated on exact string. Used to merge a local
// scribe.local.yaml sources.include/exclude into the committed list rather
// than replacing it (#41) — yaml.v3 unmarshal REPLACES slices, so without
// this a one-entry local include would silently narrow a team member's
// whole source scope to that single path. Order is stable (committed first)
// so the result reads predictably in `scribe config` output.
func unionPaths(base, extra []string) []string {
	if len(extra) == 0 {
		return base
	}
	seen := make(map[string]bool, len(base)+len(extra))
	out := make([]string, 0, len(base)+len(extra))
	for _, p := range base {
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	for _, p := range extra {
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

// sourceAllowed reports whether discovery may enroll the project at
// path under the configured source filters. Nil config = allow all.
func sourceAllowed(cfg *ScribeConfig, path string) bool {
	return sourceAllowedBy(cfg, path, repoLedgerKey)
}

// sourceAllowedBy is sourceAllowed with the origin-remote lookup supplied
// by the caller. The session gates pass a memoized one (sessionRemoteKey):
// they judge thousands of sessions over a handful of folders, and the
// plain lookup starts a git process each time.
func sourceAllowedBy(cfg *ScribeConfig, path string, remoteKey func(string) string) bool {
	if cfg == nil {
		return true
	}
	for _, pattern := range cfg.Sources.Exclude {
		if sourcePatternMatches(pattern, path) {
			return false
		}
	}
	if !remoteAllowedBy(cfg.Sources.AllowedRemotes, path, remoteKey) {
		return false
	}
	if len(cfg.Sources.Include) == 0 {
		return true
	}
	for _, pattern := range cfg.Sources.Include {
		if sourcePatternMatches(pattern, path) {
			return true
		}
	}
	return false
}

// rawExcluder decides whether a raw article was collected from a path that
// sources.exclude now covers. sources.exclude also filters which research
// files are collected, but copies collected before a pattern was added
// still sit in raw/articles: this keeps absorb and contextualize from
// spending calls on them. Build one per pass with newRawExcluder.
//
// Patterns are paths on this machine (~ expands to this user's home), so
// in a team KB each member's scribe holds only copies that map to its own
// checkouts. Excluding a path removes nothing: pages already absorbed stay,
// and held copies stay in raw/articles.
type rawExcluder struct {
	cfg *ScribeConfig
	// names are the raw/articles names that research collection gives the
	// excluded files still on disk in this machine's projects. They cover
	// old copies whose own frontmatter has no source_path: collection used
	// to add source_path only to files without frontmatter.
	names map[string]bool
}

// newRawExcluder builds the excluder for root. No exclude patterns (the
// common case) means no manifest read, no walk and no file reads later.
func newRawExcluder(root string, cfg *ScribeConfig) rawExcluder {
	ex := rawExcluder{cfg: cfg}
	if cfg == nil || len(cfg.Sources.Exclude) == 0 {
		return ex
	}
	m, err := loadManifest(root)
	if err != nil || m == nil {
		return ex
	}
	// Match both spellings of a plain pattern: the manifest may hold a
	// symlink-resolved path (/private/var vs /var on macOS) or the reverse.
	resolved := *cfg
	resolved.Sources.Exclude = nil
	for _, p := range cfg.Sources.Exclude {
		resolved.Sources.Exclude = append(resolved.Sources.Exclude, p)
		if t := strings.TrimSpace(p); t != "" && !strings.ContainsAny(t, "*?[") {
			resolved.Sources.Exclude = append(resolved.Sources.Exclude, withResolved(filepath.Clean(expandHome(t)))[1:]...)
		}
	}
	cfg = &resolved
	ex.cfg = cfg
	ex.names = map[string]bool{}
	for _, entry := range m.Projects {
		for _, base := range entry.collectionPaths() {
			researchDir := filepath.Join(base, ".claude", "research")
			if !dirExists(researchDir) {
				continue
			}
			_ = filepath.WalkDir(researchDir, func(path string, d os.DirEntry, err error) error {
				if err != nil || d.IsDir() || !strings.HasSuffix(path, ".md") || !sourceExcluded(cfg, path) {
					return nil //nolint:nilerr // unreadable entries are skipped
				}
				rel, rerr := filepath.Rel(researchDir, path)
				if rerr == nil {
					ex.names[researchDestName(entry.Name, rel)] = true
				}
				return nil
			})
		}
	}
	return ex
}

// withResolved returns path and, when it differs, its symlink-free form.
// A path that doesn't exist yet resolves through its nearest existing
// ancestor.
func withResolved(path string) []string {
	rest := ""
	for p := path; ; p = filepath.Dir(p) {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			if full := filepath.Join(r, rest); full != path {
				return []string{path, full}
			}
			return []string{path}
		}
		if p == filepath.Dir(p) {
			return []string{path}
		}
		rest = filepath.Join(filepath.Base(p), rest)
	}
}

// excluded reports whether the raw article at rawPath comes from an
// excluded path. Its frontmatter source_path decides when present; only a
// copy without one falls back to the collected-name set.
func (ex rawExcluder) excluded(rawPath string) bool {
	if ex.cfg == nil || len(ex.cfg.Sources.Exclude) == 0 {
		return false
	}
	if head, err := readFileHead(rawPath, rawFrontmatterProbeBytes); err == nil {
		if fm, err := parseFrontmatterRaw(head); err == nil {
			if sp, _ := fm["source_path"].(string); strings.TrimSpace(sp) != "" {
				return sourceExcluded(ex.cfg, sp)
			}
		}
	}
	return ex.names[filepath.Base(rawPath)]
}

// rawFrontmatterProbeBytes bounds the read in rawExcluder.excluded. Collected
// research frontmatter is a few hundred bytes.
const rawFrontmatterProbeBytes = 16 << 10

// readFileHead returns at most n bytes from the start of path.
func readFileHead(path string, n int) ([]byte, error) {
	f, err := os.Open(path) // #nosec G304 -- path is a raw/articles entry under the KB root
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	buf := make([]byte, n)
	m, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return buf[:m], nil
}

// sourceExcluded reports whether path matches any sources.exclude pattern.
// Split out from sourceAllowed so `scribe projects add` can test the exclude
// gate independently of the include gate it is about to satisfy.
func sourceExcluded(cfg *ScribeConfig, path string) bool {
	if cfg == nil {
		return false
	}
	for _, pattern := range cfg.Sources.Exclude {
		if sourcePatternMatches(pattern, path) {
			return true
		}
	}
	return false
}

// includeCovers reports whether path is already matched by one of the
// include patterns — i.e. adding it again would be redundant.
func includeCovers(include []string, path string) bool {
	for _, pattern := range include {
		if sourcePatternMatches(pattern, path) {
			return true
		}
	}
	return false
}

// remoteAllowed implements sources.allowed_remotes: with a non-empty
// allowlist, the repo's normalized origin remote must prefix-match an
// entry on a segment boundary. No origin remote → rejected (the
// allowlist is exactly the "only repos we can identify" stance).
func remoteAllowed(allowed []string, path string) bool {
	return remoteAllowedBy(allowed, path, repoLedgerKey)
}

// remoteAllowedBy is remoteAllowed with the remote lookup supplied by the
// caller; see sourceAllowedBy. The lookup only runs when an allowlist is
// set.
func remoteAllowedBy(allowed []string, path string, remoteKey func(string) string) bool {
	if len(allowed) == 0 {
		return true
	}
	key := remoteKey(path)
	if key == "" {
		return false
	}
	for _, a := range allowed {
		entry := normalizeRemoteURL(a)
		if entry == "" {
			continue
		}
		if key == entry || strings.HasPrefix(key, entry+"/") {
			return true
		}
	}
	return false
}

// sourcePatternMatches implements the pattern semantics documented on
// SourcesConfig. Both pattern and path get ~ expanded and cleaned, so
// scribe.yaml entries can be written either way.
func sourcePatternMatches(pattern, path string) bool {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		return false
	}
	pattern = filepath.Clean(strings.TrimSuffix(expandHome(pattern), "/**"))
	path = filepath.Clean(expandHome(path))

	if !strings.ContainsAny(pattern, "*?[") {
		return path == pattern || strings.HasPrefix(path, pattern+string(filepath.Separator))
	}
	// Glob: match the path itself, then each ancestor, so a pattern on
	// a parent dir ("~/work-*") covers projects nested anywhere below
	// the matching directory. filepath.Match errors (malformed pattern)
	// read as no-match.
	for p := path; ; p = filepath.Dir(p) {
		if ok, err := filepath.Match(pattern, p); err != nil {
			return false
		} else if ok {
			return true
		}
		if p == filepath.Dir(p) { // reached root
			return false
		}
	}
}
