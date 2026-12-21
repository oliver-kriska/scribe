package main

import (
	"bufio"
	"embed"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"text/template"
	"time"
)

// templateFS carries every *template file* embedded in the binary. Kept here
// (rather than in templates/ next to each consumer) so the same embed.FS
// serves `scribe init` for a fresh KB bootstrap AND the CLAUDE.md block
// sync for existing KBs.
//
//go:embed templates/*.md templates/*.yaml templates/gitignore
var templateFS embed.FS

const (
	claudeMDMarkerBegin = "<!-- scribe:begin — managed by `scribe init`, do not edit by hand -->"
	claudeMDMarkerEnd   = "<!-- scribe:end -->"
)

// depSpec describes an external binary scribe depends on. Shared between
// `scribe init` and `scribe doctor` so the two can't drift.
type depSpec struct {
	Name     string
	Binary   string
	Required bool
	Note     string
	Fix      string
}

var scribeDeps = []depSpec{
	{Name: "claude", Binary: "claude", Required: true, Note: "Claude Code CLI — required only when using the anthropic provider", Fix: "curl -fsSL https://claude.ai/install.sh | bash"},
	{Name: "ccrider", Binary: "ccrider", Required: true, Note: "session database — required for `scribe triage`", Fix: "brew install --cask neilberkman/tap/ccrider"},
	{Name: "qmd", Binary: "qmd", Required: true, Note: "semantic search index over the KB", Fix: "npm install -g @tobilu/qmd"},
	{Name: "sqlite3", Binary: "sqlite3", Required: true, Note: "required by ccrider + capture", Fix: "brew install sqlite3 / apt install sqlite3"},
	{Name: "git", Binary: "git", Required: true, Note: "KB auto-commit + cron sync", Fix: "install git"},
	{Name: "trafilatura", Binary: "trafilatura", Required: false, Note: "URL → markdown (fallback: Jina Reader)", Fix: "pipx install trafilatura"},
	{Name: "jq", Binary: "jq", Required: false, Note: "JSON helpers in fzf preview + manual triage", Fix: "brew install jq / apt install jq"},
	{Name: "fzf", Binary: "fzf", Required: false, Note: "`scribe triage --interactive` requires this", Fix: "brew install fzf / apt install fzf"},
}

// configNeedsClaudeCLI reports whether any LLM operation in cfg routes
// through the Anthropic provider (which invokes `claude -p`). Nil cfg or an
// empty top-level llm.provider defaults to anthropic. When top-level
// llm.provider is non-anthropic (e.g. ollama, together, groq, fireworks,
// openai-compat), claude is only required if a per-op override explicitly
// selects anthropic.
func configNeedsClaudeCLI(cfg *ScribeConfig) bool {
	if cfg == nil {
		return true
	}
	base := strings.ToLower(strings.TrimSpace(cfg.LLM.Provider))
	if base == "" || base == "anthropic" {
		return true
	}
	overrides := []string{
		cfg.Absorb.Contextualize.Provider,
		cfg.Absorb.FactsProvider,
		cfg.Absorb.Pass1Provider,
		cfg.Absorb.Pass2Provider,
		cfg.Absorb.SinglePassProvider,
		cfg.Relations.Provider,
		cfg.SessionMine.Provider,
		cfg.Dream.Provider,
		cfg.Assess.Provider,
		cfg.DeepIngest.Provider,
		cfg.Extract.Provider,
	}
	for _, p := range overrides {
		if strings.EqualFold(strings.TrimSpace(p), "anthropic") {
			return true
		}
	}
	return false
}

// depRequired reports whether d is required for cfg. The claude CLI is only
// required when cfg routes at least one LLM op through anthropic.
func depRequired(d depSpec, cfg *ScribeConfig) bool {
	if d.Binary == "claude" {
		return configNeedsClaudeCLI(cfg)
	}
	return d.Required
}

// InitCmd creates a new scribe knowledge base, or checks/upgrades an existing
// one. Running inside an existing KB acts as status/check; running elsewhere
// creates a fresh KB from embedded templates. `--path` at an existing KB
// (scribe.yaml or scripts/projects.json present) refuses without --force.
type InitCmd struct {
	Path         string   `help:"Create a fresh KB at this path. Defaults to current directory when bootstrapping." short:"p"`
	OwnerName    string   `help:"Owner name (e.g. your display name)."`
	OwnerContext string   `help:"One-paragraph owner context (role, projects, preferences)."`
	Handle       string   `help:"iMessage self-chat handle for capture (phone or email; optional)."`
	Domains      []string `help:"Domains this KB uses (comma-separated). 'personal' and 'general' are always added."`
	KBName       string   `help:"Display name for the KB (defaults to the directory basename)."`
	Check        bool     `help:"Only check status; never prompt or write files." short:"c"`
	Yes          bool     `help:"Assume yes to prompts (non-interactive). Never retargets global state away from another KB — that needs --bind or --force." short:"y"`
	NoGit        bool     `help:"Skip git init in the new KB." name:"no-git"`
	NoCron       bool     `help:"Skip cron setup instructions." name:"no-cron"`
	Force        bool     `help:"Overwrite existing KB files during bootstrap."`
	Bind         bool     `help:"Repoint ~/.claude/CLAUDE.md and ~/.config/scribe/config.yaml at the new KB. Required to move them away from another KB, and for /tmp/ and other temp paths."`
	NoClaudeMD   bool     `help:"Never refresh the scribe block in ~/.claude/CLAUDE.md, regardless of --bind/--yes/--force." name:"no-claude-md"`
	NoCodexMD    bool     `help:"Never refresh the scribe block in ~/.codex/AGENTS.md, regardless of --bind/--yes/--force." name:"no-codex-md"`
	NoAmpMD      bool     `help:"Never refresh the scribe block in ~/.config/amp/AGENTS.md, regardless of --bind/--yes/--force." name:"no-amp-md"`
	// Phase 5: top-level LLM provider for the new KB. When set to
	// "ollama" the rendered scribe.yaml has `llm.provider: ollama`
	// uncommented and the bootstrap pre-pulls the recommended local
	// model so the first sync run doesn't pause on /api/pull.
	Provider string `help:"LLM provider for the KB. anthropic (default) | ollama." enum:"anthropic,ollama," default:""`
	Model    string `help:"Default model for the picked provider. Empty falls back to provider-specific recommendation."`
	// Allow/Disallow seed sources.include / sources.exclude in the
	// scaffolded scribe.yaml, so the very first `scribe sync` never
	// enrolls folders the user doesn't want (work-only KB, no
	// ~/personal, etc.). Repeatable; values may use ~ and globs.
	Allow    []string `help:"Only discover projects under these paths/globs (writes sources.include). Repeatable." placeholder:"~/work"`
	Disallow []string `help:"Never discover projects under these paths/globs (writes sources.exclude). Repeatable." placeholder:"~/personal"`
	// Team scaffolds a KB meant to be shared by several people through
	// a git remote: the per-machine manifest (scripts/projects.json) is
	// gitignored so each member keeps their own discovery/approval
	// state, and the next-steps output prints the remote + member-clone
	// recipe from the README. Combine with --allow to scope sources.
	Team bool `help:"Scaffold a shared team KB (gitignores the per-machine manifest, prints the team setup steps)."`
}

// allowGlobalStateWrites decides whether bootstrap may touch the
// machine-global files (~/.config/scribe/config.yaml kb_dir and the
// CLAUDE.md/AGENTS.md handshake blocks).
//
// --yes means "skip the prompts", not "retarget my globals": when this
// machine already points at a DIFFERENT KB, only an explicit --bind or
// --force may move it (issue #13 — `init -p <path> --yes` while
// creating a *secondary* KB silently re-bound every future agent
// session and cron run to the new, empty KB). Fresh machines (no
// kb_dir yet) and idempotent re-runs on the same path keep working
// with --yes alone. Throwaway paths refuse everything (the 2026-05-13
// /tmp/freshkb incident).
func allowGlobalStateWrites(force, yes, bind, throwaway bool, existingKBDir, abs string) bool {
	if throwaway {
		return false
	}
	if force || bind {
		return true
	}
	retarget := existingKBDir != "" && !samePath(existingKBDir, abs)
	return yes && !retarget
}

// writeGlobalState is the single chokepoint for writing machine-global
// files — anything outside the KB root that binds this machine to a KB:
// ~/.config/scribe/config.yaml, the ~/.claude/CLAUDE.md and
// ~/.codex/AGENTS.md handshake blocks, and the ~/Library/LaunchAgents
// plists. Every such write MUST route through here so the shared safety
// logic lives in one place instead of being re-derived per command.
//
// Command-specific consent (init's allowGlobalStateWrites, cron
// install's otherKBServedByAgents guard) stays at the call sites; this
// is the backstop they all inherit: a throwaway KB root (/tmp, /var/
// folders, $TMPDIR — the 2026-05-13 incident class) may never own
// machine-global state unless the caller carries an explicit bind
// consent (init's --bind). servesRoot is the KB the file will point
// at; empty means the write is not KB-binding.
func writeGlobalState(servesRoot string, bound bool, path string, data []byte, perm os.FileMode) error {
	if !bound && servesRoot != "" && isThrowawayPath(servesRoot) {
		return fmt.Errorf("refusing to write %s: it would bind this machine's global state to throwaway KB %s (temp paths are smoke tests — `scribe init --bind` is the explicit opt-in when a temp-path KB really is meant to be primary)", path, servesRoot)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("mkdir %s: %w", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, data, perm); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

// templateVars is what every embedded template receives. One struct is easier
// to reason about than threading a map through every template call site, and
// Go's text/template rejects unknown fields at parse time — so a typo fails
// fast rather than silently emitting "<no value>".
type templateVars struct {
	OwnerName            string
	OwnerContext         string
	OwnerContextIndented string
	KBName               string
	KBDir                string
	Domains              []string
	DomainsCSV           string
	DomainsPipe          string
	SelfChatHandle       string
	CodePatternKeywords  string
	Today                string
	// LLMProvider + LLMModel populate the rendered scribe.yaml's
	// top-level `llm:` block. Phase 5 onboarding: --provider ollama
	// flips the template to emit the local-default block uncommented.
	LLMProvider string
	LLMModel    string
	// SourcesInclude / SourcesExclude come from `init --allow` /
	// `--disallow` and render the `sources:` discovery filter in the
	// scaffolded scribe.yaml. Empty slices leave only the commented
	// documentation block.
	SourcesInclude []string
	SourcesExclude []string
	// TeamMode (init --team) gitignores scripts/projects.json in the
	// scaffolded KB so each member of a shared KB keeps a per-machine
	// manifest.
	TeamMode bool
}

func (c *InitCmd) Run() error {
	// Decide between status-mode (existing KB) and bootstrap-mode (new KB).
	root, err := kbDir()
	bootstrap := err != nil
	if c.Path != "" {
		bootstrap = true
	}
	if bootstrap {
		return c.runBootstrap()
	}
	return c.runStatus(root)
}

// --- bootstrap mode ---

// existingKBMarker returns the KB-relative path of the first file that
// marks root as an existing scribe KB, or "" when there is none.
func existingKBMarker(root string) string {
	for _, rel := range []string{"scribe.yaml", filepath.Join("scripts", "projects.json")} {
		if fileExists(filepath.Join(root, rel)) {
			return rel
		}
	}
	return ""
}

func (c *InitCmd) runBootstrap() error {
	target := c.Path
	if target == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return fmt.Errorf("resolve cwd: %w", err)
		}
		target = cwd
	}
	abs, err := filepath.Abs(target)
	if err != nil {
		return fmt.Errorf("resolve path: %w", err)
	}

	// Refuse to overwrite an existing KB unless --force was given. Either
	// marker counts: a team clone gitignores scripts/projects.json, so a
	// fresh checkout has scribe.yaml but no manifest, and the scaffold
	// write would replace the committed scribe.yaml, CLAUDE.md, .gitignore
	// and log.md.
	if !c.Force {
		if marker := existingKBMarker(abs); marker != "" {
			return fmt.Errorf("%s already looks like a scribe KB (%s exists)\nRe-run with --force to overwrite, or drop --path and run init inside it for status checks (team clone: `scribe init --bind --yes`)", abs, marker)
		}
	}

	// Phase 1 — collect: every prompt happens here, before anything is
	// written, so the plan below is derived from final answers.
	vars, err := c.collectVars(abs)
	if err != nil {
		return err
	}

	// Bootstrap never silently re-points an existing user config or
	// CLAUDE.md block away from another KB — that would be destructive to
	// someone with multiple scribes. Require --force or --yes to proceed.
	//
	// Throwaway paths (/tmp/, /var/folders/, $TMPDIR/...) are treated as
	// smoke tests and refuse to retarget global scribe state regardless of
	// --yes/--force. The 2026-05-13 incident: `scribe init -p /tmp/freshkb
	// --yes` quietly repointed ~/.claude/CLAUDE.md + the user config; the
	// `scribe watch` daemon then noticed the kb_dir change and ran a
	// 76-minute sync against the throwaway, burning anthropic tokens
	// overnight. `--bind` is the explicit opt-in for the rare case where
	// a /tmp/ KB really is meant to be primary.
	throwaway := isThrowawayPath(abs) && !c.Bind
	uc := loadUserConfig()
	allowUserWrites := allowGlobalStateWrites(c.Force, c.Yes, c.Bind, throwaway, uc.KBDir, abs)

	// Phase 2 — plan + consent: print every action (including the
	// global-state writes and the ones being skipped) and get one
	// consent for the whole plan. --yes and --check skip the prompt but
	// still print the plan; --check stops here entirely.
	plan := c.buildInitPlan(abs, vars, uc.KBDir, allowUserWrites, throwaway)
	printInitPlan(abs, plan)
	if c.Check {
		fmt.Println("\n(--check: plan only — nothing written)")
		return nil
	}
	if !c.Yes && !promptInitProceed(plan) {
		fmt.Println("aborted — nothing written")
		return nil
	}

	// Phase 3 — execute: one line per action as it lands, in plan order.
	if err := os.MkdirAll(abs, 0o755); err != nil {
		return fmt.Errorf("mkdir %s: %w", abs, err)
	}

	fmt.Printf("\nBootstrapping KB at %s\n\n", abs)
	if err := writeEmbeddedTemplates(abs, vars); err != nil {
		return err
	}
	if err := createKBSkeleton(abs); err != nil {
		return err
	}
	if c.Team {
		// Before initGit, so the first commit carries the merge=scribe lines.
		if _, err := ensureGitattributes(abs); err != nil {
			fmt.Printf("  warning: could not write .gitattributes: %v\n", err)
		} else {
			fmt.Println("  wrote .gitattributes (scribe merge driver)")
		}
	}
	if !c.NoGit {
		if err := initGit(abs); err != nil {
			fmt.Printf("  git init skipped: %v\n", err)
		} else if err := ensureMergeDriver(abs); err != nil {
			fmt.Printf("  warning: merge driver not configured: %v\n", err)
		}
	}
	switch {
	case uc.KBDir == abs:
		// Idempotent re-install on the same path — always safe.
		if err := installUserConfig(abs, c.Check, true, c.Bind); err != nil {
			fmt.Printf("  warning: %s\n", err)
		}
	case allowUserWrites:
		if uc.KBDir != "" && uc.KBDir != abs {
			fmt.Printf("\n~/.config/scribe/config.yaml currently points at %s — switching to %s.\n", uc.KBDir, abs)
		}
		if err := installUserConfig(abs, c.Check, true, c.Bind); err != nil {
			fmt.Printf("  warning: %s\n", err)
		}
	case uc.KBDir != "" && uc.KBDir != abs:
		fmt.Printf("\n~/.config/scribe/config.yaml already points at %s.\n", uc.KBDir)
		fmt.Printf("Not re-pointing to %s — pass --bind to switch, or manually edit the file.\n", abs)
	default:
		fmt.Println("\n  (skipping ~/.config/scribe/config.yaml — pass --bind to point it at the new KB)")
	}
	switch {
	case c.NoClaudeMD:
		fmt.Println("  (--no-claude-md: skipping ~/.claude/CLAUDE.md block)")
	case allowUserWrites:
		if err := installClaudeMD(abs, vars, c.Check, true, c.Bind); err != nil {
			fmt.Printf("  warning: %s\n", err)
		}
	default:
		fmt.Println("  (skipping ~/.claude/CLAUDE.md block — pass --bind to install)")
	}
	switch {
	case c.NoCodexMD:
		fmt.Println("  (--no-codex-md: skipping ~/.codex/AGENTS.md block)")
	case allowUserWrites:
		if err := installCodexMD(vars, c.Check, true, c.Bind); err != nil {
			fmt.Printf("  warning: %s\n", err)
		}
	default:
		fmt.Println("  (skipping ~/.codex/AGENTS.md block — pass --bind to install)")
	}
	switch {
	case c.NoAmpMD:
		fmt.Println("  (--no-amp-md: skipping ~/.config/amp/AGENTS.md block)")
	case allowUserWrites:
		if err := installAmpMD(vars, c.Check, true, c.Bind); err != nil {
			fmt.Printf("  warning: %s\n", err)
		}
	default:
		fmt.Println("  (skipping ~/.config/amp/AGENTS.md block — pass --bind to install)")
	}

	// Phase 5: when the user picked Ollama, probe the server and
	// pre-pull the recommended model so the first sync run doesn't
	// pause on /api/pull. Non-fatal — if Ollama isn't running yet,
	// just print a hint.
	if strings.EqualFold(vars.LLMProvider, "ollama") {
		ensureOllamaReadyOrHint(vars.LLMModel)
	}

	// Phase 4 — self-test: the dependency probe doctor would run,
	// inline, so a missing required binary surfaces now instead of on
	// the first cron-driven sync.
	fmt.Println("\nSelf-test (dependencies):")
	if missing := printDepsCheck(loadConfig(abs)); missing > 0 {
		fmt.Printf("  %d required dependency(ies) missing — install them before `scribe sync`\n", missing)
	}

	fmt.Println()
	fmt.Println("Next steps:")
	fmt.Println("  1. Review the generated scribe.yaml and tweak domains/triage keywords.")
	if other := otherKBServedByAgents(abs); other != "" {
		fmt.Printf("  2. Cron: this machine's scribe LaunchAgents already serve %s —\n", other)
		fmt.Println("     one agent set per machine for now (issue #26). Run this KB manually,")
		fmt.Printf("     e.g. SCRIBE_KB=%s scribe sync\n", abs)
	} else {
		fmt.Println("  2. Install cron: scribe cron install")
		fmt.Println("     (On Linux, `scribe cron install` prints crontab entries you paste manually.)")
	}
	fmt.Println("  3. Run `scribe doctor` to verify dependencies + freshness checks.")
	if strings.EqualFold(vars.LLMProvider, "ollama") {
		fmt.Println("  4. Ollama mode: `ollama serve` must be running when sync fires; `scribe doctor` probes it.")
	}
	if c.Team {
		fmt.Println()
		fmt.Println("Team KB setup (this KB is in shared mode — scripts/projects.json is gitignored):")
		fmt.Println("  push it:        git remote add origin git@github.com:yourorg/team-kb.git && git push -u origin main")
		fmt.Println("  members clone:  git clone <remote> ~/team-kb && SCRIBE_KB=~/team-kb scribe sync")
		fmt.Println("  approvals:      each member runs `scribe projects review` after their first sync")
		fmt.Println("  config trust:   sensitive scribe.yaml keys are locked per-machine; review pushed")
		fmt.Println("                  changes with `scribe config diff`, accept with `scribe config trust`")
		fmt.Println("  personal bits:  per-user settings (capture handles, extra filters) go in the")
		fmt.Println("                  gitignored scribe.local.yaml — they always win over scribe.yaml")
		fmt.Println("  secret gate:    staged articles are scanned for credential-shaped values before")
		fmt.Println("                  every commit; offending files are held back and logged. Decide as")
		fmt.Println("                  a team whether to also enable secret_scan.generic (catches")
		fmt.Println("                  unprefixed `password = ...` leaks, at the cost of noise)")
		fmt.Println("  consolidation:  `scribe dream` coordinates itself via a committed lease — the")
		fmt.Println("                  first machine claims the weekly cycle, the rest skip")
	}

	// Offer to walk the user through Full Disk Access right now. Only on
	// macOS with capture enabled (handle was set); Linux capture uses a
	// different path that doesn't need TCC, and a KB with no handle has no
	// capture pipeline to worry about.
	if runtime.GOOS == "darwin" && vars.SelfChatHandle != "" {
		fmt.Println()
		if c.Yes || promptYesNo("Grant Full Disk Access now? (required for scribe capture on macOS)", true) {
			cmd := &FDACmd{}
			if err := cmd.Run(); err != nil {
				fmt.Printf("  FDA setup reported: %v\n", err)
				fmt.Println("  Re-run later: scribe fda")
			}
		} else {
			fmt.Println("  Skipped. Run later: scribe fda")
		}
	}
	return nil
}

// collectVars gathers template values from flags + prompts. In --yes or
// --check mode any missing value falls back to a safe default so init can
// run unattended (CI, shell scripts).
func (c *InitCmd) collectVars(abs string) (templateVars, error) {
	interactive := !c.Yes && !c.Check
	kbName := c.KBName
	if kbName == "" {
		kbName = filepath.Base(abs)
	}
	owner := c.OwnerName
	if owner == "" && interactive {
		owner = prompt("Owner name", os.Getenv("USER"))
	}
	if owner == "" {
		owner = os.Getenv("USER")
	}
	ownerCtx := c.OwnerContext
	if ownerCtx == "" && interactive {
		ownerCtx = prompt("Owner context (one sentence about your role/projects)", "Knowledge base owner.")
	}
	if ownerCtx == "" {
		ownerCtx = "Knowledge base owner."
	}
	domains := c.Domains
	if len(domains) == 0 && interactive {
		raw := prompt("Domains (comma-separated, e.g. work, oss, personal)", "")
		for d := range strings.SplitSeq(raw, ",") {
			d = strings.TrimSpace(d)
			if d != "" {
				domains = append(domains, d)
			}
		}
	}
	handle := c.Handle
	if handle == "" && interactive {
		handle = prompt("iMessage self-chat handle (leave empty to disable capture)", "")
	}

	// Phase 5 onboarding: provider picker. When the user passes
	// --provider on the CLI, that wins. Otherwise prompt in
	// interactive mode; default anthropic.
	provider := strings.ToLower(strings.TrimSpace(c.Provider))
	if provider == "" && interactive {
		provider = prompt("LLM provider (anthropic | ollama)", "anthropic")
	}
	if provider == "" {
		provider = "anthropic"
	}
	model := c.Model
	if model == "" && provider == "ollama" {
		model = ollamaRecommendedModel
	}

	// Universal domains are always appended.
	seen := map[string]bool{}
	dedup := []string{}
	for _, d := range domains {
		if !seen[d] {
			seen[d] = true
			dedup = append(dedup, d)
		}
	}
	for _, d := range universalDomains {
		if !seen[d] {
			seen[d] = true
			dedup = append(dedup, d)
		}
	}
	sort.Strings(dedup)

	return templateVars{
		OwnerName:            owner,
		OwnerContext:         ownerCtx,
		OwnerContextIndented: indent(ownerCtx, "  "),
		KBName:               kbName,
		KBDir:                abs,
		Domains:              dedup,
		DomainsCSV:           strings.Join(dedup, ", "),
		DomainsPipe:          strings.Join(dedup, " | "),
		SelfChatHandle:       handle,
		CodePatternKeywords:  defaultTriageKeywords["code_pattern"],
		Today:                time.Now().UTC().Format("2006-01-02"),
		LLMProvider:          provider,
		LLMModel:             model,
		SourcesInclude:       c.Allow,
		SourcesExclude:       c.Disallow,
		TeamMode:             c.Team,
	}, nil
}

// writeEmbeddedTemplates renders each embedded template against `vars` and
// writes it to its target path under `root`. File mapping is explicit so
// renames are discoverable by reading this one table.
func writeEmbeddedTemplates(root string, vars templateVars) error {
	mapping := []struct {
		Src, Dst string
	}{
		{"templates/kb-CLAUDE.md", "CLAUDE.md"},
		{"templates/scribe.yaml", "scribe.yaml"},
		{"templates/gitignore", ".gitignore"},
		{"templates/wiki-index.md", "wiki/_index.md"},
		{"templates/wiki-hot.md", "wiki/_hot.md"},
		{"templates/log.md", "log.md"},
	}
	for _, m := range mapping {
		out, err := renderTemplate(m.Src, vars)
		if err != nil {
			return err
		}
		dst := filepath.Join(root, m.Dst)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return fmt.Errorf("mkdir %s: %w", filepath.Dir(dst), err)
		}
		if err := os.WriteFile(dst, []byte(out), 0o644); err != nil {
			return fmt.Errorf("write %s: %w", dst, err)
		}
		fmt.Printf("  wrote %s\n", m.Dst)
	}
	return nil
}

func renderTemplate(name string, vars templateVars) (string, error) {
	data, err := templateFS.ReadFile(name)
	if err != nil {
		return "", fmt.Errorf("read template %s: %w", name, err)
	}
	tmpl, err := template.New(name).Parse(string(data))
	if err != nil {
		return "", fmt.Errorf("parse template %s: %w", name, err)
	}
	var buf strings.Builder
	if err := tmpl.Execute(&buf, vars); err != nil {
		return "", fmt.Errorf("render template %s: %w", name, err)
	}
	return buf.String(), nil
}

// createKBSkeleton ensures all wiki directories exist and seeds the two
// JSON state files with empty objects so downstream scribe commands don't
// crash on missing files.
func createKBSkeleton(root string) error {
	dirs := append([]string{}, wikiDirs...)
	dirs = append(dirs, "raw/articles", "raw/imports", "raw/assets", "scripts", "output/runs")
	for _, d := range dirs {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			return fmt.Errorf("mkdir %s: %w", d, err)
		}
	}
	// Seed empty state files so scribe sync / lint / triage work out of the box.
	seeds := []struct {
		rel, body string
	}{
		{"scripts/projects.json", seedProjectsJSON()},
		{"wiki/_backlinks.json", "{}\n"},
		{"wiki/_sessions_log.json", `{"processed":{}}` + "\n"},
		{"wiki/_codex_sessions_log.json", `{"processed":{}}` + "\n"},
	}
	for _, s := range seeds {
		path := filepath.Join(root, s.rel)
		if _, err := os.Stat(path); err == nil {
			continue
		}
		if err := os.WriteFile(path, []byte(s.body), 0o644); err != nil {
			return fmt.Errorf("write %s: %w", s.rel, err)
		}
	}
	return nil
}

// seedProjectsJSON produces an empty, well-formed manifest so the scan/sync
// pipeline can run immediately without a special "file missing" branch.
func seedProjectsJSON() string {
	return `{
  "domain_aliases": {},
  "ignored_paths": [],
  "projects": {}
}
`
}

func initGit(root string) error {
	if _, err := os.Stat(filepath.Join(root, ".git")); err == nil {
		fmt.Println("  .git already exists — skipping git init")
		return nil
	}
	if _, err := exec.LookPath("git"); err != nil {
		return errors.New("git not in PATH")
	}
	out, err := exec.Command("git", "-C", root, "init", "-b", "main").CombinedOutput() //nolint:noctx // one-shot init
	if err != nil {
		return fmt.Errorf("git init: %w\n%s", err, out)
	}
	fmt.Println("  git init done")

	// Make the first commit so the documented team flow works immediately:
	// `git remote add origin … && git push -u origin main` needs a ref to
	// push, and members can only `git clone` a KB that has at least one
	// commit. Only reached on a fresh init (the .git-exists branch above
	// returns early), so this never sweeps an existing repo's history.
	// Non-fatal — a failure just leaves the user to commit by hand.
	if err := initialScaffoldCommit(root); err != nil {
		fmt.Printf("  initial commit skipped: %v (commit + push manually)\n", err)
	}
	return nil
}

// initialScaffoldCommit stages the freshly scaffolded KB and records the
// first commit. It injects a neutral committer identity ONLY when the
// machine has none configured, so a bare box can still bootstrap a
// pushable team KB; a real git identity is always preferred. .gitignore
// (written by the skeleton before this runs) keeps per-machine state like
// scripts/projects.json out of the commit.
func initialScaffoldCommit(root string) error {
	if out, err := exec.Command("git", "-C", root, "add", "-A").CombinedOutput(); err != nil { //nolint:noctx // one-shot
		return fmt.Errorf("git add: %w\n%s", err, strings.TrimSpace(string(out)))
	}
	args := []string{"-C", root}
	if !gitIdentityConfigured(root) {
		args = append(args, "-c", "user.name=scribe", "-c", "user.email=scribe@localhost")
	}
	args = append(args, "commit", "-q", "-m", "chore: initial KB scaffold (scribe init)", "-m", versionTrailer())
	if out, err := exec.Command("git", args...).CombinedOutput(); err != nil { //nolint:noctx // one-shot
		return fmt.Errorf("git commit: %w\n%s", err, strings.TrimSpace(string(out)))
	}
	fmt.Println("  initial commit created")
	return nil
}

// gitIdentityConfigured reports whether git can resolve a committer identity
// (local, global, or system) for root — decides whether the scaffold commit
// needs the fallback identity.
func gitIdentityConfigured(root string) bool {
	out, err := exec.Command("git", "-C", root, "config", "user.email").Output() //nolint:noctx // one-shot
	return err == nil && strings.TrimSpace(string(out)) != ""
}

// --- status mode ---

func (c *InitCmd) runStatus(root string) error {
	fmt.Printf("KB root: %s\n\n", root)

	cfgPath := filepath.Join(root, "scribe.yaml")
	fmt.Println("Config (scribe.yaml):")
	if fileExists(cfgPath) {
		fmt.Printf("  %s (present)\n", cfgPath)
		// Top up missing sections with their commented defaults so long-
		// running KBs don't drift behind new config knobs.
		if !c.Check {
			if added, err := ensureAbsorbSection(cfgPath, c.Yes); err != nil {
				fmt.Printf("  warning: could not merge absorb defaults: %v\n", err)
			} else if added {
				fmt.Println("  added missing `absorb:` section with commented defaults")
			}
		}
	} else {
		fmt.Printf("  %s MISSING\n", cfgPath)
		if !c.Check && (c.Yes || promptYesNo("  create default scribe.yaml?", true)) {
			vars, err := c.collectVars(root)
			if err != nil {
				return err
			}
			out, err := renderTemplate("templates/scribe.yaml", vars)
			if err != nil {
				return err
			}
			if err := os.WriteFile(cfgPath, []byte(out), 0o644); err != nil {
				return fmt.Errorf("write %s: %w", cfgPath, err)
			}
			fmt.Printf("  wrote %s\n", cfgPath)
		}
	}

	cfg := loadConfig(root)

	fmt.Println("\nDependencies:")
	missingRequired := printDepsCheck(cfg)

	fmt.Printf("\n  owner_name:          %s\n", cfg.OwnerName)
	fmt.Printf("  domains:             %s\n", strings.Join(cfg.AllDomains(), ", "))
	fmt.Printf("  claude_projects_dir: %s\n", cfg.ClaudeProjectsDir)
	codexStatus := cfg.CodexSessionsDir
	switch {
	case codexStatus == "":
		codexStatus = "(unset — Codex discovery off)"
	case !dirExists(codexStatus):
		codexStatus += "  (not present — install Codex CLI to enable, optional)"
	}
	fmt.Printf("  codex_sessions_dir:  %s\n", codexStatus)
	fmt.Printf("  ccrider_db:          %s\n", cfg.CcriderDB)
	fmt.Printf("  default_model:       %s\n", cfg.DefaultModel)
	fmt.Printf("  capture.self_chat:   %s\n", cfg.Capture.SelfChatHandle)
	fmt.Printf("  contextualize:       %s/%s\n", cfg.Absorb.Contextualize.Provider, cfg.Absorb.Contextualize.Model)
	if strings.EqualFold(cfg.Absorb.Contextualize.Provider, "anthropic") {
		fmt.Println("                       tip: set absorb.contextualize.provider: ollama in scribe.yaml for free local mode")
		fmt.Println("                            (one-time: `brew install ollama`; scribe auto-pulls the model on first run)")
	}

	if !c.Check {
		initMergeDriver(root, cfg.Team)
	}

	fmt.Println("\nUser config (~/.config/scribe/config.yaml):")
	if err := installUserConfig(root, c.Check, c.Yes, c.Bind); err != nil {
		fmt.Printf("  warning: %s\n", err)
	}

	// Collect vars once and reuse for both agent handshakes — calling
	// collectVars twice would re-prompt in interactive status mode.
	var agentVars templateVars
	if !c.NoClaudeMD || !c.NoCodexMD || !c.NoAmpMD {
		agentVars, _ = c.collectVars(root)
		// In status mode, prefer the stored config over fresh prompts.
		if cfg.OwnerName != "" {
			agentVars.OwnerName = cfg.OwnerName
		}
		if cfg.OwnerContext != "" {
			agentVars.OwnerContext = cfg.OwnerContext
		}
		agentVars.KBDir = root
		agentVars.Domains = cfg.AllDomains()
		agentVars.DomainsCSV = strings.Join(agentVars.Domains, ", ")
		agentVars.DomainsPipe = strings.Join(agentVars.Domains, " | ")
	}

	fmt.Println("\nUser CLAUDE.md (~/.claude/CLAUDE.md):")
	if c.NoClaudeMD {
		fmt.Println("  (--no-claude-md: skipping)")
	} else if err := installClaudeMD(root, agentVars, c.Check, c.Yes, c.Bind); err != nil {
		fmt.Printf("  warning: %s\n", err)
	}

	fmt.Println("\nCodex AGENTS.md (~/.codex/AGENTS.md):")
	if c.NoCodexMD {
		fmt.Println("  (--no-codex-md: skipping)")
	} else if err := installCodexMD(agentVars, c.Check, c.Yes, c.Bind); err != nil {
		fmt.Printf("  warning: %s\n", err)
	}

	fmt.Println("\nAmp AGENTS.md (~/.config/amp/AGENTS.md):")
	if c.NoAmpMD {
		fmt.Println("  (--no-amp-md: skipping)")
	} else if err := installAmpMD(agentVars, c.Check, c.Yes, c.Bind); err != nil {
		fmt.Printf("  warning: %s\n", err)
	}

	if !c.NoCron {
		fmt.Println("\nCron:")
		fmt.Println("  Install with:  scribe cron install")
		fmt.Println("  Check status:  scribe cron status")
	}

	fmt.Println()
	if missingRequired > 0 {
		return fmt.Errorf("%d required dependency(ies) missing — install them before running scribe sync", missingRequired)
	}
	fmt.Println("KB is ready.")
	return nil
}

// ensureAbsorbSection appends the commented absorb-defaults block to
// scribe.yaml if it has no top-level `absorb:` key. Never mutates an
// existing absorb section — user values win. When yes is true or stdin
// is non-interactive, skips the confirmation prompt.
//
// Returns (added, err). `added == true` means the block was written. A
// best-effort atomic write: original bytes + block, swapped via temp file.
func ensureAbsorbSection(cfgPath string, yes bool) (bool, error) {
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		return false, err
	}
	if hasTopLevelKey(string(data), "absorb") {
		return false, nil
	}
	if !yes && !promptYesNo("  append commented `absorb:` defaults to scribe.yaml?", true) {
		return false, nil
	}
	block := absorbDefaultYAMLBlock()
	// Ensure file ends with a newline before appending.
	merged := string(data)
	if !strings.HasSuffix(merged, "\n") {
		merged += "\n"
	}
	merged += block

	tmp := cfgPath + ".tmp"
	if err := os.WriteFile(tmp, []byte(merged), 0o644); err != nil {
		return false, err
	}
	if err := os.Rename(tmp, cfgPath); err != nil {
		_ = os.Remove(tmp)
		return false, err
	}
	return true, nil
}

// isThrowawayPath reports whether abs looks like a scratch/temp location
// where `scribe init -p` was almost certainly invoked as a smoke test
// rather than a "make this my primary KB" command. When this returns
// true, runBootstrap refuses to retarget ~/.claude/CLAUDE.md and
// ~/.config/scribe/config.yaml unless --bind is also passed.
//
// The 2026-05-13 incident: `scribe init -p /tmp/freshkb --yes` silently
// repointed both globals; `scribe watch` then ran a 76-minute sync
// against the throwaway KB overnight, burning anthropic tokens.
func isThrowawayPath(abs string) bool {
	if abs == "" {
		return false
	}
	// macOS resolves /tmp → /private/tmp via symlink; canonicalise so a
	// path supplied as either form trips the same guard.
	if canon, err := filepath.EvalSymlinks(abs); err == nil {
		abs = canon
	}
	prefixes := []string{"/tmp", "/private/tmp", "/var/folders", "/private/var/folders"}
	if tmp := os.TempDir(); tmp != "" {
		if canon, err := filepath.EvalSymlinks(tmp); err == nil {
			prefixes = append(prefixes, canon)
		} else {
			prefixes = append(prefixes, tmp)
		}
	}
	for _, prefix := range prefixes {
		clean := filepath.Clean(prefix)
		if abs == clean || strings.HasPrefix(abs, clean+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// hasTopLevelKey returns true if any line of the YAML document starts with
// `<key>:` at column zero (ignoring leading BOM and blank-line padding).
// Comments (#-prefixed) are skipped so a commented-out key doesn't count as
// present. Good enough for our single-level config structure.
func hasTopLevelKey(yaml, key string) bool {
	prefix := key + ":"
	for line := range strings.SplitSeq(yaml, "\n") {
		trimmed := strings.TrimRight(line, "\r")
		if strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasPrefix(trimmed, prefix) {
			return true
		}
	}
	return false
}

// --- helpers shared with doctor ---

func claudeMDPath() string {
	return filepath.Join(os.Getenv("HOME"), ".claude", "CLAUDE.md")
}

// codexAgentsMDPath returns ~/.codex/AGENTS.md — Codex CLI's global
// instructions file, the analog of ~/.claude/CLAUDE.md. Codex merges
// this with any project-root AGENTS.md; only the global file is
// scribe-managed.
func codexAgentsMDPath() string {
	return filepath.Join(os.Getenv("HOME"), ".codex", "AGENTS.md")
}

// ampAgentsMDPath returns ~/.config/amp/AGENTS.md — Amp's user-level
// instructions file. Amp also reads ~/.config/AGENTS.md and any
// project-root AGENTS.md walked up to $HOME; scribe manages only the
// amp-scoped user file, so the block can't leak into a repo or collide
// with a generic ~/.config/AGENTS.md the user keeps for other tools.
//
// $HOME (not $XDG_CONFIG_HOME) is deliberate: Amp's manual documents
// this path as `$HOME/.config/amp/AGENTS.md` verbatim. Honoring XDG
// here would, on a machine that sets it, write a file Amp never reads
// while doctor happily reported the block installed.
func ampAgentsMDPath() string {
	return filepath.Join(os.Getenv("HOME"), ".config", "amp", "AGENTS.md")
}

// buildAgentMDBlock renders an embedded block template against the given
// vars and wraps it in the shared idempotency markers. The markers are
// HTML comments, valid in any markdown file, so the same pair works for
// both ~/.claude/CLAUDE.md and ~/.codex/AGENTS.md.
func buildAgentMDBlock(tmpl string, vars templateVars) (string, error) {
	body, err := renderTemplate(tmpl, vars)
	if err != nil {
		return "", err
	}
	body = strings.TrimRight(body, "\n")
	return claudeMDMarkerBegin + "\n" + body + "\n" + claudeMDMarkerEnd, nil
}

// installClaudeMD syncs the scribe block in ~/.claude/CLAUDE.md.
func installClaudeMD(_ string, vars templateVars, check, yes, bound bool) error {
	return installAgentMD(claudeMDPath(), "templates/claude-md-kb.md", vars, check, yes, bound)
}

// installCodexMD syncs the scribe block in ~/.codex/AGENTS.md so Codex
// CLI sessions get the same KB handshake (query before decisions, write
// drop files) Claude Code sessions get from ~/.claude/CLAUDE.md.
func installCodexMD(vars templateVars, check, yes, bound bool) error {
	return installAgentMD(codexAgentsMDPath(), "templates/codex-agents-md.md", vars, check, yes, bound)
}

// installAmpMD syncs the scribe block in ~/.config/amp/AGENTS.md so Amp
// sessions get the same KB handshake. The Amp template carries one
// instruction the others don't: Amp threads live server-side and reach
// ccrider only via its opt-in Amp importer, so an Amp session can't
// count on being mined — which makes drop files the load-bearing path.
func installAmpMD(vars templateVars, check, yes, bound bool) error {
	return installAgentMD(ampAgentsMDPath(), "templates/amp-agents-md.md", vars, check, yes, bound)
}

// installAgentMD syncs the scribe block in an agent's global
// instructions file. Four cases: missing, present-without-markers,
// present-in-sync, present-drifted. User content outside the markers
// is never touched. `bound` carries the caller's explicit --bind
// consent through to the writeGlobalState chokepoint.
func installAgentMD(path, tmpl string, vars templateVars, check, yes, bound bool) error {
	block, err := buildAgentMDBlock(tmpl, vars)
	if err != nil {
		return err
	}

	existing, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read %s: %w", path, err)
	}

	if os.IsNotExist(err) {
		fmt.Printf("  %s MISSING\n", path)
		if check {
			fmt.Println("  (check mode — not creating)")
			return nil
		}
		if !yes && !promptYesNo("  create with scribe block?", true) {
			return nil
		}
		if err := writeGlobalState(vars.KBDir, bound, path, []byte(block+"\n"), 0o644); err != nil {
			return err
		}
		fmt.Printf("  wrote %s\n", path)
		return nil
	}

	content := string(existing)
	beginIdx := strings.Index(content, claudeMDMarkerBegin)
	if beginIdx < 0 {
		fmt.Printf("  %s (no scribe block)\n", path)
		if check {
			fmt.Println("  (check mode — not appending)")
			return nil
		}
		if !yes && !promptYesNo("  append scribe block to the end?", true) {
			return nil
		}
		sep := "\n\n"
		switch {
		case strings.HasSuffix(content, "\n\n"):
			sep = ""
		case strings.HasSuffix(content, "\n"):
			sep = "\n"
		}
		if err := writeGlobalState(vars.KBDir, bound, path, []byte(content+sep+block+"\n"), 0o644); err != nil {
			return err
		}
		fmt.Printf("  appended scribe block to %s\n", path)
		return nil
	}

	endIdx := strings.Index(content[beginIdx:], claudeMDMarkerEnd)
	if endIdx < 0 {
		return fmt.Errorf("found %q but no matching %q in %s — refusing to touch a malformed block",
			claudeMDMarkerBegin, claudeMDMarkerEnd, path)
	}
	endIdx += beginIdx + len(claudeMDMarkerEnd)
	currentBlock := content[beginIdx:endIdx]

	if currentBlock == block {
		fmt.Printf("  %s (scribe block up to date)\n", path)
		return nil
	}

	fmt.Printf("  %s (scribe block out of date)\n", path)
	if check {
		fmt.Println("  (check mode — not refreshing)")
		return nil
	}
	if !yes && !promptYesNo("  refresh scribe block?", true) {
		return nil
	}
	updated := content[:beginIdx] + block + content[endIdx:]
	if err := writeGlobalState(vars.KBDir, bound, path, []byte(updated), 0o644); err != nil {
		return err
	}
	fmt.Printf("  refreshed scribe block in %s\n", path)
	return nil
}

// installUserConfig writes ~/.config/scribe/config.yaml with kb_dir set to
// the current KB root. Lets scribe work from any directory without env vars.
func installUserConfig(root string, check, yes, bound bool) error {
	path := userConfigPath()
	uc := loadUserConfig()

	if uc.KBDir == root {
		fmt.Printf("  %s (kb_dir up to date)\n", path)
		return nil
	}

	if uc.KBDir != "" {
		fmt.Printf("  %s (kb_dir: %s → %s)\n", path, uc.KBDir, root)
	} else {
		fmt.Printf("  %s (kb_dir not set)\n", path)
	}

	if check {
		fmt.Println("  (check mode — not writing)")
		return nil
	}
	if !yes && !promptYesNo(fmt.Sprintf("  set kb_dir to %s?", root), true) {
		return nil
	}

	// Re-point kb_dir while PRESERVING every other field. A wholesale
	// rewrite here used to discard kbs (the #26 registry), the hosted
	// llm_api_key/llm_api_keys, and contributor — so `scribe init --yes`
	// run inside a second KB silently wiped the machine's API key and KB
	// list. Marshal the loaded config back instead; omitempty keeps the
	// file minimal when those fields are unset.
	//
	// Preserve the previous default as an explicit registry member before
	// repointing. Otherwise binding a cloned team KB would make a personal KB
	// disappear from `scribe each` whenever it was represented only by kb_dir.
	if uc.KBDir != "" && !samePath(uc.KBDir, root) {
		alreadyListed := false
		for _, kb := range uc.KBs {
			if samePath(kb, uc.KBDir) {
				alreadyListed = true
				break
			}
		}
		if !alreadyListed {
			uc.KBs = append(uc.KBs, uc.KBDir)
		}
	}
	uc.KBDir = root
	// One serialiser for every writer of this file (marshalUserConfig):
	// the registry used to splice its own 2-space list items next to
	// yaml.Marshal's 4-space ones, and the mix parsed as a single folded
	// entry that emptied the registry.
	content, perm, err := marshalUserConfig(uc)
	if err != nil {
		return err
	}
	if err := writeGlobalState(root, bound, path, content, perm); err != nil {
		return err
	}
	fmt.Printf("  wrote %s\n", path)
	return nil
}

// initMergeDriver sets merge.scribe.driver in the KB's .git/config and,
// for a team KB, adds the merge=scribe lines to .gitattributes.
func initMergeDriver(root string, team bool) {
	if !isGitRepoRoot(root) {
		return
	}
	fmt.Println("\nMerge driver:")
	if err := ensureMergeDriver(root); err != nil {
		fmt.Printf("  warning: %v\n", err)
	} else {
		fmt.Println("  merge.scribe.driver set in .git/config")
	}
	if !team {
		return
	}
	switch wrote, err := ensureGitattributes(root); {
	case err != nil:
		fmt.Printf("  warning: could not write .gitattributes: %v\n", err)
	case wrote:
		fmt.Println("  added merge=scribe lines to .gitattributes — commit and push it so every member uses the driver")
	}
}

// --- prompt helpers ---

func promptYesNo(question string, defaultYes bool) bool {
	suffix := " [Y/n] "
	if !defaultYes {
		suffix = " [y/N] "
	}
	fmt.Print(question + suffix)
	reader := bufio.NewReader(os.Stdin)
	line, err := reader.ReadString('\n')
	if err != nil {
		return defaultYes
	}
	line = strings.ToLower(strings.TrimSpace(line))
	if line == "" {
		return defaultYes
	}
	return line == "y" || line == "yes"
}

func prompt(question, defaultValue string) string {
	if defaultValue != "" {
		fmt.Printf("%s [%s]: ", question, defaultValue)
	} else {
		fmt.Printf("%s: ", question)
	}
	reader := bufio.NewReader(os.Stdin)
	line, err := reader.ReadString('\n')
	if err != nil {
		return defaultValue
	}
	line = strings.TrimSpace(line)
	if line == "" {
		return defaultValue
	}
	return line
}

func indent(s, prefix string) string {
	lines := strings.Split(s, "\n")
	for i, ln := range lines {
		lines[i] = prefix + ln
	}
	return strings.Join(lines, "\n")
}
