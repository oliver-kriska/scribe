package main

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

// DoctorCmd is a read-only health check for a scribe KB checkout. It audits
// dependencies, config, LaunchAgents, state files, and run freshness, then
// prints each check with an exact remediation command. Doctor never mutates
// anything unless --write-attention explicitly requests a KB report.
//
// Exit code is non-zero only on hard failures (FAIL). Freshness drift is a
// warning, not a failure — cron might simply not have fired yet because the
// Mac was asleep.
type DoctorCmd struct {
	WriteAttention bool          `help:"Write fail-level checks to NEEDS-ATTENTION.md; remove the generated report when no failures remain (requires all sections)."`
	JSON           bool          `help:"Emit structured JSON instead of text."`
	Section        string        `help:"Run only one section: deps | config | cron | state | freshness | errors | telemetry | convert | contradictions | stale | vault | localmode." enum:"deps,config,cron,state,freshness,errors,telemetry,convert,contradictions,stale,vault,localmode," default:""`
	ErrorWindow    time.Duration `help:"How long to display recovered errors (max 720h); ongoing streaks use a 30-day scan." default:"24h"`
}

type checkStatus string

const (
	statusOK   checkStatus = "ok"
	statusWarn checkStatus = "warn"
	statusFail checkStatus = "FAIL"
)

// check is one line of doctor's report. Each check carries enough context to
// render itself in either text or JSON mode without the formatter needing to
// know about the underlying probe.
type check struct {
	Section string      `json:"section"`
	Name    string      `json:"name"`
	Status  checkStatus `json:"status"`
	Detail  string      `json:"detail,omitempty"`
	Fix     string      `json:"fix,omitempty"`
}

// ReadOnly suppresses run records for plain diagnostic invocations.
func (c *DoctorCmd) ReadOnly() bool { return !c.WriteAttention }

func (c *DoctorCmd) Run() error {
	if c.WriteAttention && c.Section != "" {
		return errors.New("--write-attention requires all sections (omit --section)")
	}
	if c.ErrorWindow <= 0 || c.ErrorWindow > 30*24*time.Hour {
		return errors.New("--error-window must be greater than zero and at most 720h")
	}
	root, err := kbDir()
	if err != nil {
		return fmt.Errorf("not inside a scribe KB checkout: %w", err)
	}
	cfg := loadConfig(root)

	// Sections are independent read-only probes, and most of their time
	// is spent waiting on subprocesses (git, launchctl, qmd, a login
	// shell) or the disk, so they run concurrently and are reported in
	// the fixed order below. One after another they summed past the
	// sub-second budget (#178). The status scoreboard joins them,
	// rendered into a buffer that is printed after the checks.
	sectionOrder := []string{"deps", "config", "localmode", "convert", "cron", "state", "freshness", "errors", "telemetry", "contradictions", "stale", "vault"}
	results := make([][]check, len(sectionOrder))
	// One qmd lookup serves the freshness check and the status block.
	qmd := sync.OnceValue(func() qmdLookup { return lookupQMDCollection(root) })
	var statusBuf bytes.Buffer
	wantStatus := !c.JSON && c.Section == ""
	var wg sync.WaitGroup
	for i, name := range sectionOrder {
		if c.Section != "" && c.Section != name {
			continue
		}
		wg.Go(func() { results[i] = c.runSection(name, root, cfg, qmd) })
	}
	if wantStatus {
		wg.Go(func() { _ = renderStatusWith(&statusBuf, root, qmd) })
	}
	wg.Wait()
	var all []check
	for _, r := range results {
		all = append(all, r...)
	}

	if c.WriteAttention {
		if err := writeAttentionReport(root, all); err != nil {
			return err
		}
	}
	if c.JSON {
		printChecksJSON(all, root)
	} else {
		printChecksText(all, root)
		// Append the status scoreboard in text mode (skipped under --section
		// filters so section-targeted runs stay focused; skipped under --json
		// so the JSON shape stays stable).
		if wantStatus {
			fmt.Println()
			_, _ = os.Stdout.Write(statusBuf.Bytes())
		}
	}

	fails := 0
	for _, ck := range all {
		if ck.Status == statusFail {
			fails++
		}
	}
	if fails > 0 {
		return fmt.Errorf("%d check(s) failed — see output above", fails)
	}
	return nil
}

// runSection runs one doctor section's checks. Run calls it from one
// goroutine per section, so a section must not write state another
// section reads.
func (c *DoctorCmd) runSection(name, root string, cfg *ScribeConfig, qmd func() qmdLookup) []check {
	switch name {
	case "deps":
		return checkDeps(cfg)
	case "config":
		return checkConfig(root, cfg)
	case "localmode":
		return checkLocalMode(cfg)
	case "convert":
		return checkConvert()
	case "cron":
		return checkCron(root)
	case "state":
		return concatChecks(
			func() []check { return checkState(root, cfg) },
			func() []check { return checkUnpushedWork(root, time.Now(), unpushedKeptLocal(root, cfg)) },
		)
	case "freshness":
		return concatChecks(
			func() []check { return checkFreshness(root, time.Now(), cfg.Team) },
			func() []check { return checkQMDIndexWith(root, time.Now(), qmd()) },
			func() []check { return checkProviderMining(cfg, time.Now()) },
		)
	case "errors":
		return checkRecentErrors(root, time.Now(), c.ErrorWindow)
	case "telemetry":
		return concatChecks(
			func() []check { return checkTelemetry(root, time.Now()) },
			func() []check { return checkFactsYield(root, cfg, time.Now()) },
		)
	case "contradictions":
		return checkContradictions(root)
	case "stale":
		return checkStale(root)
	case "vault":
		return checkVaultScaffolding(root)
	}
	return nil
}

// concatChecks runs independent probes concurrently and concatenates
// their checks in argument order, as if they had run one after another.
func concatChecks(probes ...func() []check) []check {
	results := make([][]check, len(probes))
	var wg sync.WaitGroup
	for i, probe := range probes {
		wg.Go(func() { results[i] = probe() })
	}
	wg.Wait()
	var out []check
	for _, r := range results {
		out = append(out, r...)
	}
	return out
}

// ---- Dependencies ----

// runtimeGOOS is runtime.GOOS, indirected through a package var so the
// capability-aware FDA branch can be exercised for non-darwin in tests
// without a cross-compile. Production never reassigns it.
var runtimeGOOS = runtime.GOOS

// cronPATH returns the PATH a scribe LaunchAgent actually receives, and
// whether it could be determined.
//
// doctor used to probe every dependency with exec.LookPath, which reads
// the PATH of the *interactive* shell doctor was typed into. That is the
// wrong environment: launchd starts jobs with a minimal env and scribe's
// plists run `/bin/zsh -lc`, which is non-interactive and so never
// sources ~/.zshrc. Anything a version manager adds to PATH from there
// (npm shims under nvm/fnm/volta) is therefore invisible to cron while
// looking perfectly fine to doctor — which is exactly how a qmd that
// could not be executed by any scheduled run kept reporting [ok].
//
// Reproducing it is one subprocess: strip the environment the way launchd
// does and ask the same login shell the plists use what PATH it ends up
// with. PATH is seeded with launchd's default for user agents rather than
// left unset: with no PATH, zsh falls back to its own compiled-in default
// (which adds /usr/local/bin and /usr/ucb), so the probe would report
// directories cron never actually gets.
func cronPATH() (string, bool) {
	if runtimeGOOS != "darwin" {
		// LaunchAgents are the macOS-only cron mechanism; on Linux the
		// scheduler and its environment differ, so claiming to know
		// cron's PATH would be a guess. Stay silent instead.
		return "", false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	// os.UserHomeDir rather than os.Getenv("HOME"): same value, but it
	// keeps an environment read from flowing straight into an exec
	// argument, which gosec flags as G702 taint.
	home, hErr := os.UserHomeDir()
	if hErr != nil {
		return "", false
	}
	cmd := exec.CommandContext(ctx, "env", "-i", "HOME="+home, "PATH="+launchdDefaultPATH, "/bin/zsh", "-lc", "printf %s \"$PATH\"")
	out, err := cmd.Output()
	if err != nil || len(out) == 0 {
		return "", false
	}
	return string(out), true
}

// launchdDefaultPATH is what launchd hands a user agent that sets no
// EnvironmentVariables (`launchctl print gui/<uid>` → default environment).
const launchdDefaultPATH = "/usr/bin:/bin:/usr/sbin:/sbin"

// qmdCronProbe executes the resolved qmd the way runQMD would from a
// scheduled run: HOME plus cron's PATH, run through qmdEnv. Finding the
// file is not the same as being able to run it. qmd's launcher execs node
// or bun, and a bun global install keeps bun outside ~/.bun/bin, so a
// qmd that resolves can still die with `exec: bun: not found` on every
// cron run. `--version` touches no index, so it cannot contend with a
// running sync for qmd's SQLite WAL. A var so tests can stub it.
var qmdCronProbe = func(bin, cronPath string) error {
	qmdProcMu.Lock() // one qmd at a time, like runQMD
	defer qmdProcMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, bin, "--version")
	cmd.Env = qmdEnv(bin, []string{"HOME=" + home, "PATH=" + cronPath})
	out, err := cmd.CombinedOutput()
	if err != nil {
		if msg := lastLine(strings.TrimSpace(string(out))); msg != "" {
			return fmt.Errorf("%w: %s", err, msg)
		}
		return err
	}
	return nil
}

// checkQMDDep resolves qmd the way a scheduled run would when cron's PATH
// is known, so an install only the interactive shell can see is reported
// as the failure it is under launchd rather than as OK. When it resolves,
// it is also executed under cron's environment (qmdCronProbe), because a
// qmd whose runtime cron cannot find fails just the same.
func checkQMDDep(d depSpec, explicit, cronPath string, cronKnown bool) check {
	const localHint = " (or set qmd_path in scribe.local.yaml)"
	interactive := resolveQMDBinaryWith(explicit)
	if !cronKnown {
		if filepath.IsAbs(interactive) {
			return check{Section: "deps", Name: d.Name, Status: statusOK, Detail: interactive}
		}
		return check{Section: "deps", Name: d.Name, Status: statusFail, Detail: "not found in PATH or any known node install", Fix: d.Fix + localHint}
	}
	scheduled := resolveQMDBinaryOnPath(explicit, cronPath)
	switch {
	case filepath.IsAbs(scheduled):
		if err := qmdCronProbe(scheduled, cronPath); err != nil {
			return check{
				Section: "deps", Name: d.Name, Status: statusFail,
				Detail: scheduled + " — found, but fails to run under cron's environment, so every scheduled reindex fails: " + err.Error(),
				Fix:    "make its runtime (node or bun) reachable: add its directory to PATH in ~/.zprofile (scheduled jobs run `zsh -l`, which reads it), or reinstall qmd with npm under a node on that PATH",
			}
		}
		detail := scheduled
		if !reachableFromCron(scheduled, cronPath) {
			detail += " (not on cron PATH — scribe invokes it by absolute path)"
		}
		return check{Section: "deps", Name: d.Name, Status: statusOK, Detail: detail}
	case filepath.IsAbs(interactive):
		return check{
			Section: "deps", Name: d.Name, Status: statusFail,
			Detail: interactive + " — on your PATH but scheduled runs cannot find it, so every cron reindex fails",
			Fix:    "set qmd_path: " + interactive + " in scribe.local.yaml",
		}
	default:
		return check{Section: "deps", Name: d.Name, Status: statusFail, Detail: "not found in PATH or any known node install", Fix: d.Fix + localHint}
	}
}

// checkLiteralTildePATH flags PATH entries that start with a literal "~".
// `export PATH="$PATH:~/.local/bin"` looks right, but zsh does not expand
// a tilde inside double quotes, and exec never expands one, so the entry
// names a directory called "~" that does not exist. Everything the user
// meant to add stays invisible to cron, and nothing says why.
func checkLiteralTildePATH(pathList string) (check, bool) {
	var bad []string
	for entry := range strings.SplitSeq(pathList, string(os.PathListSeparator)) {
		if strings.HasPrefix(entry, "~") {
			bad = append(bad, entry)
		}
	}
	if len(bad) == 0 {
		return check{}, false
	}
	return check{
		Section: "deps", Name: "cron PATH", Status: statusWarn,
		Detail: "cron's PATH has an unexpanded ~ entry (" + strings.Join(bad, ", ") + ") — it matches no directory, so nothing in it is reachable",
		Fix:    `in ~/.zprofile write $HOME instead of ~ inside double quotes, e.g. export PATH="$PATH:$HOME/.local/bin"`,
	}, true
}

// reachableFromCron reports whether binPath's directory is on cronPath.
func reachableFromCron(binPath, cronPath string) bool {
	dir := filepath.Dir(binPath)
	for entry := range strings.SplitSeq(cronPath, string(os.PathListSeparator)) {
		if entry != "" && filepath.Clean(entry) == filepath.Clean(dir) {
			return true
		}
	}
	return false
}

func checkDeps(cfg *ScribeConfig) []check {
	var out []check
	cronPath, cronKnown := cronPATH()
	if cronKnown {
		if c, bad := checkLiteralTildePATH(cronPath); bad {
			out = append(out, c)
		}
	}
	for _, d := range scribeDeps {
		// qmd is resolved by scribe itself (see qmd.go: probe the node
		// version managers, then put the binary's directory on the
		// child's PATH for its `env node` shebang), so PATH reachability
		// is not what decides whether cron can run it.
		if d.Binary == "qmd" {
			out = append(out, checkQMDDep(d, cfg.QMDPath, cronPath, cronKnown))
			continue
		}

		required := depRequired(d, cfg)
		path, err := exec.LookPath(d.Binary)
		switch {
		case d.Binary == "claude" && !required && err != nil:
			out = append(out, check{
				Section: "deps", Name: d.Name, Status: statusOK,
				Detail: "not installed (not required for provider: " + strings.TrimSpace(cfg.LLM.Provider) + ")",
			})
		case err == nil && (d.Binary != "claude" || required) && cronKnown && !reachableFromCron(path, cronPath):
			// Found interactively but unreachable from a scheduled run:
			// the failure mode that hid a dead qmd for weeks. Warn rather
			// than FAIL — an interactive-only install still works for
			// everything the user runs by hand.
			out = append(out, check{
				Section: "deps", Name: d.Name, Status: statusWarn,
				Detail: path + " — on your PATH but NOT on cron's; scheduled runs cannot execute it",
				Fix:    "add " + filepath.Dir(path) + " to PATH in ~/.zprofile — scheduled jobs run `zsh -l`, which reads ~/.zprofile but not ~/.zshrc",
			})
		case err == nil:
			out = append(out, check{Section: "deps", Name: d.Name, Status: statusOK, Detail: path})
		case required:
			out = append(out, check{Section: "deps", Name: d.Name, Status: statusFail, Detail: "not found in PATH", Fix: d.Fix})
		default:
			out = append(out, check{Section: "deps", Name: d.Name, Status: statusWarn, Detail: "not found (optional)", Fix: d.Fix})
		}
	}

	// Full Disk Access probe is macOS- AND capture-specific. README
	// documents capture as optional and Linux as supported, and
	// `scribe fda` is macOS-only — so an unreadable chat.db is only a
	// hard FAIL when the user is actually on macOS *and* has capture
	// configured. Off that happy-path it's a skip/warn, never a FAIL
	// (Codex finding, 2026-05-15: doctor reported a false hard failure
	// on Linux and on macOS with capture intentionally unused).
	captureConfigured := len(resolveSelfChatHandles(cfg.Capture)) > 0
	switch {
	case runtimeGOOS != "darwin":
		// chat.db / TCC Full Disk Access is a macOS concept; there is
		// nothing to probe on Linux. Stay silent rather than emit a
		// confusing row on a platform where it can never apply.
	case !captureConfigured:
		out = append(out, check{
			Section: "deps", Name: "chat.db (FDA)", Status: statusWarn,
			Detail: "capture not configured (no capture.self_chat_handles) — FDA probe skipped",
			Fix:    "only needed if you want iMessage capture: set capture.self_chat_handles in scribe.yaml",
		})
	default:
		// On modern macOS (10.15+) TCC tracks the *binary being
		// executed*, not the parent Terminal, so the fix is always
		// "grant FDA to the scribe binary itself", which `scribe fda`
		// drives interactively. Official release binaries carry a stable
		// Developer ID designated requirement, so that grant survives
		// later upgrades signed by the same team.
		if live, reason := probeFDAIsolated(selfBinaryPath()); live {
			out = append(out, check{Section: "deps", Name: "chat.db (FDA)", Status: statusOK, Detail: "readable"})
		} else {
			out = append(out, check{
				Section: "deps", Name: "chat.db (FDA)", Status: statusFail,
				Detail: "unreadable in launchd context — `scribe capture` will fail: " + reason,
				Fix:    "run `scribe fda` (grants Full Disk Access to the scribe binary)",
			})
		}

		// Developer ID signing stabilizes the executable's code
		// requirement, but TCC also records a raw CLI's resolved path.
		// Homebrew changes that versioned Cellar path on every upgrade,
		// so the new path must still be verified independently.
		if exe, err := os.Executable(); err == nil {
			if resolved, err := filepath.EvalSymlinks(exe); err == nil && strings.Contains(resolved, "/Cellar/scribe/") {
				out = append(out, check{
					Section: "deps", Name: "FDA (brew upgrade)", Status: statusWarn,
					Detail: "running from versioned Homebrew path " + resolved + " — signing stabilizes code identity, but TCC also records this path",
					Fix:    "run `scribe fda` after `brew upgrade scribe` to verify and re-grant the new Cellar path if needed",
				})
			}
		}
	}
	return out
}

// ---- Config ----

// checkUserConfig judges ~/.config/scribe/config.yaml itself. Every
// consumer (registry, API keys, machine budget) used to read it through a
// swallowed yaml error, so a corrupt file looked like a fresh install:
// cron ran zero KBs, hosted calls went out unauthenticated, and nothing
// said why. The folded-kbs case is the corruption scribe itself produced
// (mixed 2-/4-space list indent); loadUserConfigChecked heals it in
// memory, but the file should be rewritten before that heal is all that
// keeps cron alive.
func checkUserConfig() check {
	path := userConfigPath()
	if !fileExists(path) {
		return check{Section: "config", Name: "user-config", Status: statusOK, Detail: "not present — single-KB defaults"}
	}
	if _, err := loadUserConfigChecked(); err != nil {
		return check{
			Section: "config", Name: "user-config", Status: statusFail,
			Detail: fmt.Sprintf("%s does not parse — registry, API keys and budget ceiling are all unset: %v", path, err),
			Fix:    "fix the YAML by hand (a backup copy first), then `scribe kb list` to confirm",
		}
	}
	if userConfigFolded() {
		return check{
			Section: "config", Name: "user-config", Status: statusWarn,
			Detail: "kbs: list has mixed indentation and parses as one folded entry — scribe repairs it in memory on every read",
			Fix:    "scribe kb add <any registered KB> (rewrites the file with consistent indentation)",
		}
	}
	return check{Section: "config", Name: "user-config", Status: statusOK, Detail: path}
}

func checkConfig(root string, cfg *ScribeConfig) []check {
	var out []check

	cfgPath := filepath.Join(root, "scribe.yaml")
	if fileExists(cfgPath) {
		out = append(out, check{Section: "config", Name: "scribe.yaml", Status: statusOK, Detail: relPath(root, cfgPath)})
	} else {
		out = append(out, check{Section: "config", Name: "scribe.yaml", Status: statusWarn, Detail: "missing — using defaults", Fix: "scribe init"})
	}
	out = append(out, checkUserConfig())
	if row, ok := costCeilingPricingRow(cfg, loadUserConfig().DailyCostCeilingUSD); ok {
		out = append(out, row)
	}

	// Team-KB config trust (config_trust.go): drifted sensitive keys mean
	// scribe is deliberately ignoring part of the repo config — the user
	// must review. A team KB with no trust record yet hasn't synced since
	// the flag was set; nudge so the lock actually engages.
	if current, ok := repoSensitiveView(root); ok {
		rec := loadTrustRecord(root)
		switch {
		case rec != nil && rec.Sensitive.Team:
			if drift := sensitiveDiff(rec.Sensitive, current); len(drift) > 0 {
				out = append(out, check{
					Section: "config", Name: "config-trust", Status: statusWarn,
					Detail: fmt.Sprintf("repo scribe.yaml drifted from trusted snapshot (%d key(s)) — running on trusted values", len(drift)),
					Fix:    "review with `scribe config diff`, accept with `scribe config trust`, or revert the repo file",
				})
			} else {
				out = append(out, check{Section: "config", Name: "config-trust", Status: statusOK, Detail: "team KB — sensitive keys locked, no drift"})
			}
		case current.Team:
			out = append(out, check{
				Section: "config", Name: "config-trust", Status: statusWarn,
				Detail: "team: true but no trust record on this machine yet",
				Fix:    "run `scribe config trust` (or the next `scribe sync` records it)",
			})
		}
	}

	// Claude Code projects dir: optional. Discovery already treats an
	// absent directory as empty, so Codex/Amp/Ollama users without
	// Claude Code installed should get WARN, not FAIL (matching
	// codex_sessions_dir below).
	if dirExists(cfg.ClaudeProjectsDir) {
		out = append(out, check{Section: "config", Name: "claude_projects_dir", Status: statusOK, Detail: cfg.ClaudeProjectsDir})
	} else {
		out = append(out, check{
			Section: "config", Name: "claude_projects_dir", Status: statusWarn,
			Detail: cfg.ClaudeProjectsDir + " does not exist (optional — Claude Code project discovery skipped)",
			Fix:    "only needed if you use Claude Code; set claude_projects_dir in scribe.yaml or install Claude Code",
		})
	}

	// Codex sessions: optional. Missing dir / zero rollouts is WARN,
	// not FAIL — users without Codex CLI should still get a clean
	// doctor. When rollouts exist, we probe one to assert the
	// `cwd` field still parses non-empty so a future Codex schema
	// rename shows up here instead of silently breaking discovery.
	out = append(out, checkCodexSessions(cfg)...)

	if fileExists(cfg.CcriderDB) {
		out = append(out, check{Section: "config", Name: "ccrider_db", Status: statusOK, Detail: cfg.CcriderDB})
	} else {
		out = append(out, check{
			Section: "config", Name: "ccrider_db", Status: statusFail,
			Detail: cfg.CcriderDB + " does not exist",
			Fix:    "run ccrider once to initialize the database",
		})
	}

	// Agent handshakes. Every row reports *presence of the scribe block*,
	// never "the agent is reading it" — we can't probe the latter. Codex
	// and Amp are softer contracts than CLAUDE.md: Codex churned
	// codex.md → instructions.md → AGENTS.md and Desktop/managed installs
	// may manage their own, while Amp merges several AGENTS.md sources
	// (project-root, ~/.config/AGENTS.md, system-wide) of which scribe
	// manages exactly one. Both are optional, hence WARN-only — a user
	// without Codex or Amp still gets a clean doctor. The Amp row carries
	// the most weight: Amp threads are server-side and reach ccrider only
	// through its opt-in importer, so drop files carry more of the load
	// than they do for a local-transcript agent, and a missing block
	// leaves that path uninstructed.
	out = append(out,
		checkAgentMDHandshake(claudeMDPath(), "~/.claude/CLAUDE.md", "agent", "not found", root),
		checkAgentMDHandshake(codexAgentsMDPath(), "~/.codex/AGENTS.md", "Codex", "not found (Codex CLI not set up?)", root),
		checkAgentMDHandshake(ampAgentsMDPath(), "~/.config/amp/AGENTS.md", "Amp", "not found (Amp not set up?)", root),
	)

	return out
}

// checkAgentMDHandshake audits one agent's global instructions file for
// the scribe handshake block. Four states: file missing, block missing,
// block present but pointing at another KB (#27), block present and
// pointing here. display is the ~-style path used in the row name, agent
// names whose sessions read the file, and missingDetail is the WARN
// detail when the file itself is absent (each agent phrases "you may
// simply not use me" differently).
func checkAgentMDHandshake(path, display, agent, missingDetail, root string) check {
	data, err := os.ReadFile(path)
	switch {
	case err != nil:
		return check{Section: "config", Name: display, Status: statusWarn, Detail: missingDetail, Fix: "scribe init"}
	case strings.Contains(string(data), claudeMDMarkerBegin) && strings.Contains(string(data), claudeMDMarkerEnd):
		if blockReferencesKB(string(data), root) {
			return check{Section: "config", Name: display + " block", Status: statusOK, Detail: "installed"}
		}
		return check{
			Section: "config", Name: display + " block", Status: statusWarn,
			Detail: "installed but references another KB — " + agent + " sessions query that one, not this",
			Fix:    "scribe init --bind  (repoints the block at this KB)",
		}
	default:
		return check{Section: "config", Name: display + " block", Status: statusWarn, Detail: "scribe block not found", Fix: "scribe init"}
	}
}

// blockReferencesKB reports whether the scribe handshake block mentions
// this KB's root path. The block embeds {{.KBDir}} when written, so a
// present-but-foreign block on a multi-KB machine means agent sessions
// query a different KB than the one doctor is auditing (#27).
func blockReferencesKB(data, root string) bool {
	begin := strings.Index(data, claudeMDMarkerBegin)
	end := strings.Index(data, claudeMDMarkerEnd)
	if begin < 0 || end < begin {
		return false
	}
	return strings.Contains(data[begin:end], root)
}

// checkCodexSessions probes the Codex CLI sessions root. Three states:
//
//	OK    — dir exists, contains at least one rollout-*.jsonl, and the
//	        most recent rollout's session_meta payload parses with a
//	        non-empty cwd (schema-drift sentinel — a future Codex
//	        rename of the `cwd` field would flip this to WARN).
//	WARN  — dir missing, contains zero rollouts, or the schema probe
//	        fails. Codex is optional; users without Codex CLI installed
//	        should still get a clean doctor.
//	(never FAIL — see WARN reasoning above.)
//
// Empty `codex_sessions_dir` in scribe.yaml is treated the same as a
// missing directory.
func checkCodexSessions(cfg *ScribeConfig) []check {
	dir := cfg.CodexSessionsDir
	if dir == "" {
		return []check{{
			Section: "config", Name: "codex_sessions_dir", Status: statusWarn,
			Detail: "unset in scribe.yaml — Codex discovery disabled",
			Fix:    "set codex_sessions_dir: ~/.codex/sessions or install Codex CLI",
		}}
	}
	if !dirExists(dir) {
		return []check{{
			Section: "config", Name: "codex_sessions_dir", Status: statusWarn,
			Detail: dir + " does not exist (Codex CLI not installed?)",
			Fix:    "install Codex CLI, or edit scribe.yaml to point at the right path",
		}}
	}

	probe := codexProbeRollout(dir)
	if probe == "" {
		return []check{{
			Section: "config", Name: "codex_sessions_dir", Status: statusWarn,
			Detail: dir + " — no rollouts yet",
		}}
	}
	meta, err := readCodexSessionMeta(probe)
	switch {
	case err != nil:
		return []check{{
			Section: "config", Name: "codex_sessions_dir", Status: statusWarn,
			Detail: fmt.Sprintf("%s — schema probe failed: %v", dir, err),
			Fix:    "Codex may have changed its session_meta schema — file an issue",
		}}
	case meta == nil || meta.Cwd == "":
		return []check{{
			Section: "config", Name: "codex_sessions_dir", Status: statusWarn,
			Detail: dir + " — probed rollout has empty/missing cwd (Codex schema may have changed)",
			Fix:    "file an issue at github.com/oliver-kriska/scribe",
		}}
	}

	// OK row. Capped rollout count is a cheap signal — full count for
	// huge histories is wasted work in the hot doctor path.
	count := codexRolloutCount(dir, 5000)
	suffix := fmt.Sprintf("%d rollout(s)", count)
	if count >= 5000 {
		suffix = "5000+ rollouts"
	}
	return []check{
		{
			Section: "config", Name: "codex_sessions_dir", Status: statusOK,
			Detail: fmt.Sprintf("%s (%s)", dir, suffix),
		},
		codexMiningCheck(cfg),
	}
}

// codexMiningCheck surfaces C3 session-mining status. Always statusOK:
// disabled is a deliberate opt-out, not a misconfiguration. Only
// reached when codex_sessions_dir exists, so "enabled" here means the
// pass will actually run.
func codexMiningCheck(cfg *ScribeConfig) check {
	if !cfg.Codex.Mine {
		return check{
			Section: "config", Name: "codex mining", Status: statusOK,
			Detail: "disabled (opt-in: set `codex: { mine: true }` in scribe.yaml)",
		}
	}
	return check{
		Section: "config", Name: "codex mining", Status: statusOK,
		Detail: fmt.Sprintf("enabled — lookback %dh, max %d/run, min_score %d",
			cfg.Codex.LookbackHours, cfg.Codex.SessionsMax, cfg.Codex.MinScore),
	}
}

// ---- Local-mode coherence ----

// checkLocalMode validates the absorb pipeline's local-provider knobs
// against the runtime environment. Misconfigured KBs surface here
// before a 20-min sync wastes wallclock: ollama daemon offline, the
// chosen model never pulled, atomic_facts left off when the pass-2
// provider is ollama (which fabricates fact-IDs without grounding),
// or no anthropic budget ceiling configured after the 2026-05-11
// runaway. One /api/tags probe is shared across the checks that need
// the model list. SCRIBE_DOCTOR_SKIP_OLLAMA=1 skips the network call
// for offline CI.
func checkLocalMode(cfg *ScribeConfig) []check {
	var out []check
	// Resolve the EFFECTIVE pass-2 provider through the LLMConfig
	// inheritance chain (Phase 4A.5). Raw Absorb.Pass2Provider misses
	// the common 100%-Ollama case where the user flips
	// `llm.provider: ollama` and leaves absorb.pass2_provider empty.
	effPass2Provider, effPass2Model, effOllamaURL := inheritProviderFromLLM(
		"absorb.pass2",
		cfg.Absorb.Pass2Provider, cfg.Absorb.Pass2Model, cfg.Absorb.Contextualize.OllamaURL,
		cfg.LLM,
	)
	pass2Ollama := strings.EqualFold(effPass2Provider, "ollama")
	if !pass2Ollama {
		// No local mode to validate. Only the metered-ceiling INFO
		// applies in that branch — emit it and return.
		if effectiveOutputTokenCeiling(cfg.Sync) == 0 {
			out = append(out, check{
				Section: "localmode", Name: "output_token_ceiling",
				Status: statusWarn,
				Detail: "no daily_output_token_ceiling configured",
				Fix:    "add sync.daily_output_token_ceiling: 2000000 to scribe.yaml (or larger). After the 2026-05-11 runaway this is the recommended backstop; it gates anthropic and hosted providers alike.",
			})
		}
		return out
	}

	url := effOllamaURL
	if url == "" {
		url = defaultOllamaURL
	}
	model := effPass2Model

	if os.Getenv("SCRIBE_DOCTOR_SKIP_OLLAMA") != "1" {
		probe := &ollamaProvider{baseURL: url}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		models, err := probe.listedModels(ctx)
		switch {
		case err != nil:
			out = append(out, check{
				Section: "localmode", Name: "ollama_daemon",
				Status: statusWarn,
				Detail: "unreachable at " + url + ": " + err.Error(),
				Fix:    "brew services start ollama",
			})
		default:
			out = append(out, check{
				Section: "localmode", Name: "ollama_daemon",
				Status: statusOK, Detail: url,
			})
			if model != "" && !probe.modelListContains(models, model) {
				out = append(out, check{
					Section: "localmode", Name: "pass2_model_pulled",
					Status: statusWarn,
					Detail: "absorb.pass2_model=" + model + " not present locally",
					Fix:    "ollama pull " + model,
				})
			} else if model != "" {
				out = append(out, check{
					Section: "localmode", Name: "pass2_model_pulled",
					Status: statusOK, Detail: model,
				})
			}
		}
	}

	// Phase 5: also probe the top-level LLM model. Users running the
	// 100%-Ollama config typically set `llm.model: qwen2.5-coder:14b`
	// and leave per-op model fields empty — the per-op probe above
	// would miss that case.
	if strings.EqualFold(cfg.LLM.Provider, "ollama") && cfg.LLM.Model != "" && cfg.LLM.Model != model && os.Getenv("SCRIBE_DOCTOR_SKIP_OLLAMA") != "1" {
		probe := &ollamaProvider{baseURL: url}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		models, err := probe.listedModels(ctx)
		switch {
		case err != nil:
			// Already reported above.
		case !probe.modelListContains(models, cfg.LLM.Model):
			out = append(out, check{
				Section: "localmode", Name: "llm_model_pulled",
				Status: statusWarn,
				Detail: "llm.model=" + cfg.LLM.Model + " not present locally",
				Fix:    "ollama pull " + cfg.LLM.Model,
			})
		default:
			out = append(out, check{
				Section: "localmode", Name: "llm_model_pulled",
				Status: statusOK, Detail: cfg.LLM.Model,
			})
		}
	}

	if cfg.Absorb.AtomicFacts == nil || !*cfg.Absorb.AtomicFacts {
		// Phrase the warning by *effective* routing so users on the
		// top-level `llm.provider: ollama` switch (with empty
		// absorb.pass2_provider) see the right hint.
		detail := "absorb pass-2 routed to ollama but atomic_facts is off — model will fabricate [cN-fM] citations without ground-truth fact IDs to cite"
		if strings.EqualFold(cfg.Absorb.Pass2Provider, "ollama") {
			detail = "absorb.pass2_provider=ollama but atomic_facts is off — model will fabricate [cN-fM] citations without ground-truth fact IDs to cite"
		} else if strings.EqualFold(cfg.LLM.Provider, "ollama") {
			detail = "llm.provider=ollama (inherited by pass-2) but atomic_facts is off — model will fabricate [cN-fM] citations without ground-truth fact IDs to cite"
		}
		out = append(out, check{
			Section: "localmode", Name: "atomic_facts_with_ollama",
			Status: statusWarn,
			Detail: detail,
			Fix:    "set absorb.atomic_facts: true in scribe.yaml so pass-2 has real fact IDs to ground its citations",
		})
	}

	if effectiveOutputTokenCeiling(cfg.Sync) == 0 {
		out = append(out, check{
			Section: "localmode", Name: "output_token_ceiling",
			Status: statusWarn,
			Detail: "no daily_output_token_ceiling configured",
			Fix:    "add sync.daily_output_token_ceiling: 2000000 to scribe.yaml. After the 2026-05-11 runaway this is the recommended backstop; it gates anthropic and hosted providers alike.",
		})
	}

	return out
}

// ---- Convert (file ingestion coverage) ----

// checkConvert reports per-format conversion coverage. Each row tells
// the user whether the format has a working path on this system, which
// tier handles it, and what to install if the answer is "no path".
//
// The reasoning the matrix encodes:
//
//	HTML/MD/TXT             always green (in-process)
//	PDF                     green if marker present (best quality);
//	                        yellow if tier 0 only (text-only, no OCR)
//	DOCX/EPUB               green if marker present;
//	                        yellow if tier 0 only (Phase 1B Go-native, decent on
//	                        common docs, weak on heavy styling)
//	PPTX/XLSX               green if marker present;
//	                        FAIL if marker absent (no tier 0 path)
//
// The marker probe also surfaces the binary version line so users can
// tell at a glance whether they're on the version scribe was tested
// against (relevant when Phase 5 starts pinning a known-good range).
func checkConvert() []check {
	var out []check

	// Marker presence + version. Frames every other row's verdict.
	if markerTierAvailable() {
		// The second element surfaces the device pin + retry policy so
		// users can tell at a glance whether the unattended drain has
		// the MPS-crash safety net in play. Only matters when marker is
		// installed — no point reporting a knob that's never read.
		out = append(out, check{
			Section: "convert", Name: "marker (tier 1)", Status: statusOK,
			Detail: markerVersionLine(),
		}, markerDeviceCheck())
	} else {
		out = append(out, check{
			Section: "convert", Name: "marker (tier 1)", Status: statusWarn,
			Detail: "not installed (tier 0 fallback active where supported)",
			Fix:    "pipx install marker-pdf  # for top-quality PDF/DOCX/PPTX/XLSX/EPUB",
		})
	}

	// Per-format coverage rows. routedTo describes what actually
	// happens — not what the user might assume:
	//   - "in-process" — never touches an external converter (.md, .txt)
	//   - "tier 0 (html-to-markdown)" — always tier 0 (HTML special-cased)
	//   - "marker | tier 0" — prefers marker, falls back to tier 0 PDF
	//   - "marker only" — no tier 0 path at all
	hasMarker := markerTierAvailable()
	type formatRow struct {
		ext       string
		needName  string
		routedTo  string
		needsTool bool // true if format is unusable without marker
	}
	rows := []formatRow{
		{".md", "markdown", "in-process passthrough", false},
		{".txt", "plain text", "in-process passthrough", false},
		{".html/.htm", "HTML", "tier 0 (html-to-markdown)", false},
		{".pdf", "PDF", routePDF(hasMarker), false},
		{".docx", "DOCX", routeDocOrEpub(hasMarker), false},
		{".epub", "EPUB", routeDocOrEpub(hasMarker), false},
		{".pptx", "PowerPoint", "marker only", true},
		{".xlsx", "Excel", "marker only", true},
	}
	for _, r := range rows {
		switch {
		case strings.HasPrefix(r.routedTo, "in-process") || strings.HasPrefix(r.routedTo, "tier 0"):
			out = append(out, check{
				Section: "convert", Name: r.ext, Status: statusOK,
				Detail: r.needName + " — " + r.routedTo,
			})
		case r.routedTo == "marker | tier 0":
			out = append(out, check{
				Section: "convert", Name: r.ext, Status: statusOK,
				Detail: r.needName + " — marker (best quality)",
			})
		case r.routedTo == "marker only" && hasMarker:
			out = append(out, check{
				Section: "convert", Name: r.ext, Status: statusOK,
				Detail: r.needName + " — marker (best quality)",
			})
		default:
			out = append(out, check{
				Section: "convert", Name: r.ext, Status: statusFail,
				Detail: r.needName + " — no path on this system",
				Fix:    "pipx install marker-pdf",
			})
		}
	}
	return out
}

// markerDeviceCheck reports the resolved marker device pin and whether
// the auto-retry-on-MPS-crash safety net is active. Reads scribe.yaml
// via loadConfig — defaults to "auto" so the row stays informative
// even when the user hasn't customized scribe.yaml.
func markerDeviceCheck() check {
	device := "auto"
	if root, err := kbDir(); err == nil {
		if cfg := loadConfig(root); cfg != nil && cfg.Ingest.Marker.Device != "" {
			device = cfg.Ingest.Marker.Device
		}
	}
	switch device {
	case "auto":
		return check{
			Section: "convert", Name: "marker device", Status: statusOK,
			Detail: "auto (CPU retry on MPS crash — macOS only)",
		}
	case "cpu":
		return check{
			Section: "convert", Name: "marker device", Status: statusOK,
			Detail: "cpu (forced — slower, no GPU crashes)",
		}
	case "mps":
		return check{
			Section: "convert", Name: "marker device", Status: statusWarn,
			Detail: "mps (forced — surya may crash on some PDFs; no retry)",
			Fix:    "set ingest.marker.device: auto in scribe.yaml for safety net",
		}
	case "cuda":
		return check{
			Section: "convert", Name: "marker device", Status: statusOK,
			Detail: "cuda (forced)",
		}
	default:
		return check{
			Section: "convert", Name: "marker device", Status: statusWarn,
			Detail: "unknown device: " + device,
			Fix:    "valid: auto | cpu | mps | cuda",
		}
	}
}

// routePDF picks the doctor row description for PDF based on whether
// marker is installed. Mirrors the runtime choice in convert.go: marker
// preferred, tier 0 ledongthuc/pdf as fallback.
func routePDF(hasMarker bool) string {
	if hasMarker {
		return "marker | tier 0"
	}
	return "tier 0 (text-only; install marker for tables/OCR)"
}

// routeDocOrEpub picks the doctor row description for DOCX/EPUB.
// Tier 0 has Go-native parsers (Phase 1B) but is weaker than marker
// on heavy styling; marker is preferred when present.
func routeDocOrEpub(hasMarker bool) string {
	if hasMarker {
		return "marker | tier 0"
	}
	return "tier 0 (Go-native; install marker for richer styling)"
}

// ---- Cron ----

func checkCron(root string) []check {
	if runtimeGOOS != "darwin" {
		return checkLinuxCron(root)
	}

	var out []check
	binary := resolveScribeBinary()
	jobs := scribeJobs(binary)
	domain := guiDomain()
	own := make(map[string]bool, len(jobs))
	installed := 0
	for _, job := range jobs {
		label := plistLabel(job.Name)
		path := plistPath(job.Name)
		own[path] = true
		state := probeLaunchAgent(domain, label, path)
		switch state {
		case "loaded":
			installed++
			out = append(out, check{Section: "cron", Name: label, Status: statusOK, Detail: "loaded"})
		case "present":
			installed++
			out = append(out, check{
				Section: "cron", Name: label, Status: statusFail,
				Detail: "plist on disk but not loaded into " + domain,
				Fix:    "scribe cron install",
			})
		default: // "missing"
			out = append(out, check{
				Section: "cron", Name: label, Status: statusFail,
				Detail: "plist missing (" + path + ")",
				Fix:    "scribe cron install",
			})
		}
	}
	out = append(out, cronPlistDriftRow(jobs))
	if row, ok := cronSkipLargeRow(jobs); ok {
		out = append(out, row)
	}
	// KB-scope headline (issue #27 item 1): the agents above are a single
	// KB-agnostic set (issue #26) shared by every registered KB, so a bare
	// "loaded" is false confidence on a KB that isn't actually served.
	// Resolve whether cron serves THIS KB and lead the section with it —
	// only when agents exist, since "missing" rows already tell that story.
	if installed > 0 {
		out = append([]check{cronScopeCheck(root)}, out...)
	}
	agentsDir := filepath.Join(os.Getenv("HOME"), "Library", "LaunchAgents")
	if foreign := foreignScribeAgents(agentsDir, binary, root, own); len(foreign) > 0 {
		out = append(out, check{
			Section: "cron", Name: "foreign-agents", Status: statusWarn,
			Detail: fmt.Sprintf("%d LaunchAgent(s) outside scribe's job set also reference this binary or KB: %s — duplicated jobs run twice per slot", len(foreign), strings.Join(foreign, ", ")),
			Fix:    "review each; if it is a stale duplicate: launchctl bootout gui/$(id -u)/<label> and move the plist out of ~/Library/LaunchAgents",
		})
	}
	return out
}

func checkLinuxCron(root string) []check {
	var out []check
	if kbRegistered(loadUserConfig(), root) {
		out = append(out, check{
			Section: "cron", Name: "kb-scope", Status: statusOK,
			Detail: fmt.Sprintf("this KB is registered — `scribe each` serves it (%d KB(s) on this machine)", len(registeredKBs())),
		})
	} else {
		out = append(out, check{
			Section: "cron", Name: "kb-scope", Status: statusFail,
			Detail: "this KB is not in the machine registry — scheduled `scribe each` runs skip it",
			Fix:    "scribe kb add " + root,
		})
	}

	raw, err := readUserCrontab()
	switch {
	case err != nil:
		out = append(out, check{
			Section: "cron", Name: "linux-crontab", Status: statusFail,
			Detail: "no readable user crontab with the scribe block",
			Fix:    "run `scribe cron install`, review the output, then paste it into `crontab -e`",
		})
	case hasScribeCrontabBlock(raw):
		out = append(out, check{
			Section: "cron", Name: "linux-crontab", Status: statusOK,
			Detail: "scribe marker block with KB-agnostic `scribe each` jobs is installed",
		})
		if row, ok := crontabSkipLargeRow(raw, scribeJobs(resolveScribeBinary())); ok {
			out = append(out, row)
		}
	default:
		out = append(out, check{
			Section: "cron", Name: "linux-crontab", Status: statusFail,
			Detail: "user crontab does not contain the current scribe block",
			Fix:    "run `scribe cron install`, review the output, then paste it into `crontab -e`",
		})
	}
	return out
}

// cronPlistDriftRow classifies every expected scribe job's installed plist
// as ok / stale / hand-edited / missing (issue #54) by reusing the digest
// stamp helpers from cron.go — pure file reads, never a launchctl call, so
// this stays inside doctor's <1s deterministic budget. The per-job loaded/
// missing rows above already tell "is launchd running this"; this row adds
// the orthogonal question "does the plist content match what THIS binary
// would generate right now" — the exact drift a `brew upgrade` or
// `make install` with a changed job set leaves behind silently otherwise.
func cronPlistDriftRow(jobs []cronJob) check {
	var stale, handEdited, missing []string
	for _, job := range jobs {
		label := plistLabel(job.Name)
		path := plistPath(job.Name)
		data, err := os.ReadFile(path)
		if err != nil {
			missing = append(missing, label)
			continue
		}
		switch plistStampState(string(data), renderPlist(job)) {
		case staleState:
			stale = append(stale, label)
		case handEditedState:
			handEdited = append(handEdited, label)
		case okState:
			// current — no row contribution
		}
	}

	if len(stale) == 0 && len(handEdited) == 0 && len(missing) == 0 {
		return check{
			Section: "cron", Name: "cron-plists", Status: statusOK,
			Detail: fmt.Sprintf("all %d current", len(jobs)),
		}
	}

	var parts []string
	if len(missing) > 0 {
		parts = append(parts, fmt.Sprintf("%d missing (%s)", len(missing), strings.Join(missing, ", ")))
	}
	if len(stale) > 0 {
		parts = append(parts, fmt.Sprintf("%d stale (%s)", len(stale), strings.Join(stale, ", ")))
	}
	if len(handEdited) > 0 {
		parts = append(parts, fmt.Sprintf("%d unstamped/hand-edited (%s)", len(handEdited), strings.Join(handEdited, ", ")))
	}

	// Existing user plists all predate stamping, so on a real machine
	// running this for the first time every installed plist will report
	// hand-edited (unstamped) even though nothing was actually hand
	// edited — `install` treats "unstamped" and "hand-edited" alike on
	// purpose (it can't tell them apart) and needs one --force run to
	// adopt stamping. Say so explicitly instead of pointing at a fix that
	// silently no-ops (plain `cron install` skips unstamped files).
	fix := "scribe cron install"
	nonMissing := len(jobs) - len(missing)
	switch {
	case len(handEdited) == 0:
		// stale/missing only — plain install already self-heals both.
	case nonMissing > 0 && len(handEdited) == nonMissing:
		fix = "scribe cron install --force  (one-time adoption of stamped plists)"
	default:
		fix = "scribe cron install --force"
	}

	return check{
		Section: "cron", Name: "cron-plists", Status: statusWarn,
		Detail: strings.Join(parts, ", "),
		Fix:    fix,
	}
}

// cronSkipLargeRow warns when the installed sync-sessions plist still passes
// --skip-large while the current default no longer does (#182). A stamped
// plist is rewritten by the upgrade refresh, but an unstamped (pre-stamping)
// or hand-edited one is never touched, so on those installs sessions over 300
// messages are never mined and the pending count never drains. Pure file
// read, inside doctor's budget.
func cronSkipLargeRow(jobs []cronJob) (check, bool) {
	for _, job := range jobs {
		if job.Name != "sync-sessions" || strings.Contains(job.Command, "--skip-large") {
			continue
		}
		data, err := os.ReadFile(plistPath(job.Name))
		if err != nil || !strings.Contains(string(data), " --skip-large") {
			return check{}, false
		}
		if plistStampState(string(data), renderPlist(job)) != handEditedState {
			return check{}, false // stamped: the upgrade refresh rewrites it
		}
		return check{
			Section: "cron", Name: "large-sessions", Status: statusWarn,
			Detail: plistLabel(job.Name) + " still passes --skip-large, and upgrades leave it alone (unstamped or hand-edited): sessions over 300 messages are never mined",
			Fix:    "scribe cron install --force  (or keep --skip-large if you skip large sessions on purpose)",
		}, true
	}
	return check{}, false
}

// costCeilingPricingRow warns when a dollar ceiling is set but a hosted
// model in the routing has no llm.pricing entry. Calls on that model add
// $0 to the ledger, so the ceiling never trips on them.
func costCeilingPricingRow(cfg *ScribeConfig, userCeilingUSD float64) (check, bool) {
	if cfg == nil || (cfg.Sync.DailyCostCeilingUSD <= 0 && userCeilingUSD <= 0) {
		return check{}, false
	}
	seen := map[string]bool{}
	var unpriced []string
	for _, f := range llmRoutingTargets(cfg) {
		provider := strings.ToLower(strings.TrimSpace(*f.provider))
		if provider == "" {
			provider = strings.ToLower(strings.TrimSpace(cfg.LLM.Provider))
		}
		if !isHostedProvider(provider) {
			continue // anthropic has built-in rates; local providers cost nothing
		}
		model := *f.model
		if model == "" {
			model = cfg.LLM.Model
		}
		model = inheritHostedModel(provider, model, cfg.LLM)
		key := provider + "/" + model
		if model == "" || seen[key] {
			continue
		}
		seen[key] = true
		if lookupModelPrice(cfg.LLM.Pricing, provider, model) == nil {
			unpriced = append(unpriced, key)
		}
	}
	if len(unpriced) == 0 {
		return check{}, false
	}
	slices.Sort(unpriced)
	return check{
		Section: "config", Name: "cost-ceiling-pricing", Status: statusWarn,
		Detail: "daily_cost_ceiling_usd is set, but these models have no llm.pricing entry, so their calls count $0 toward it: " + strings.Join(unpriced, ", "),
		Fix:    "add llm.pricing entries (USD per 1M input/output tokens) for them, or rely on daily_output_token_ceiling",
	}, true
}

// crontabSkipLargeRow is cronSkipLargeRow for Linux: a crontab block
// pasted before the default dropped --skip-large keeps skipping large
// sessions, and nothing on Linux rewrites a pasted block.
func crontabSkipLargeRow(raw string, jobs []cronJob) (check, bool) {
	for _, job := range jobs {
		if job.Name == "sync-sessions" && strings.Contains(job.Command, "--skip-large") {
			return check{}, false // the default itself skips them
		}
	}
	inBlock := false
	for line := range strings.SplitSeq(raw, "\n") {
		t := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(t, "# ---- end scribe ----"):
			inBlock = false
		case strings.HasPrefix(t, "# ---- scribe ----"):
			inBlock = true
		case inBlock && !strings.HasPrefix(t, "#") &&
			slices.Contains(strings.Fields(t), "--sessions") && slices.Contains(strings.Fields(t), "--skip-large"):
			return check{
				Section: "cron", Name: "large-sessions", Status: statusWarn,
				Detail: "the crontab's session-mining line still passes --skip-large: sessions over 300 messages are never mined",
				Fix:    "run `scribe cron install` and replace the scribe block in `crontab -e` (or keep --skip-large if you skip large sessions on purpose)",
			}, true
		}
	}
	return check{}, false
}

// cronScopeCheck answers the question the per-agent rows can't post-#26
// (issue #27 item 1): the cron agents are a single KB-agnostic set that
// serves every REGISTERED KB via `scribe each`, so "loaded" alone is
// false confidence on a KB that isn't enrolled. This resolves whether
// cron actually serves THIS KB.
func cronScopeCheck(root string) check {
	// Legacy pre-#26 install: a plist still embeds `cd "<other>"` and
	// serves that KB alone, so from here the loaded agents are a mirage.
	if other := otherKBServedByAgents(root); other != "" {
		return check{
			Section: "cron", Name: "kb-scope", Status: statusWarn,
			Detail: "loaded agents are pre-registry and serve " + other + " only — they do NOT serve this KB",
			Fix:    "scribe cron install   # migrate to the KB-agnostic (scribe each) scheduler",
		}
	}
	if kbRegistered(loadUserConfig(), root) {
		return check{
			Section: "cron", Name: "kb-scope", Status: statusOK,
			Detail: fmt.Sprintf("this KB is registered — cron serves it (%d KB(s) on this machine)", len(registeredKBs())),
		}
	}
	return check{
		Section: "cron", Name: "kb-scope", Status: statusWarn,
		Detail: "agents are loaded but this KB is not in the registry — `scribe each` skips it, so cron does NOT serve this KB",
		Fix:    "scribe cron install   # enrolls this KB in the registry and (re)installs the shared agents",
	}
}

// foreignScribeAgents lists LaunchAgent plists that drive this scribe
// install — they reference the scribe binary or the KB root — under a
// label outside scribe's own job set. This is the double-run incident
// class of 2026-06: a pre-rename agent set stayed loaded next to the
// current labels and every cron job fired twice for weeks, visible only
// as doubled run records and an occasional commit HEAD-lock race. The
// process locks make duplicates mostly harmless, which is exactly why
// they go unnoticed without a doctor check.
func foreignScribeAgents(agentsDir, binary, root string, own map[string]bool) []string {
	entries, err := os.ReadDir(agentsDir)
	if err != nil {
		return nil // no LaunchAgents dir (non-macOS or fresh account)
	}
	var foreign []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".plist") {
			continue
		}
		path := filepath.Join(agentsDir, e.Name())
		if own[path] {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		text := string(data)
		if (binary != "" && strings.Contains(text, binary)) ||
			(root != "" && strings.Contains(text, root)) {
			foreign = append(foreign, strings.TrimSuffix(e.Name(), ".plist"))
		}
	}
	sort.Strings(foreign)
	return foreign
}

// ---- State files ----

// gitStateChecks are the tracked-attention-report, merge-driver, rebase
// and unmerged-path rows.
func gitStateChecks(root string, team bool) []check {
	var out []check
	if isGitRepoRoot(root) {
		out = append(out, attentionReportCheck(repoFileTracked(root, attentionReportFile), gitRemoteURL(root) != ""))
	}
	if ck, ok := mergeDriverCheck(root, team); ok {
		out = append(out, ck)
	}
	if ck, ok := rebaseInProgressCheck(root); ok {
		out = append(out, ck)
	}
	if ck, ok := unmergedPathsCheck(root); ok {
		out = append(out, ck)
	}
	return out
}

func checkState(root string, cfg *ScribeConfig) []check {
	var out []check

	// The slow probes (a read of every article; git subprocesses) start
	// now and run while the cheap rows are gathered; each row still
	// lands in its usual place below (#178).
	scanCfg := loadConfig(root)
	secretsOn := scanCfg != nil && scanCfg.Team && !scanCfg.SecretScan.Disable
	team := teamKB(root, cfg)
	var (
		corpus       corpusScan
		gitState     []check
		teamVersions []check
		slow         sync.WaitGroup
	)
	slow.Go(func() {
		corpus = doctorCorpusScan(root, secretsOn, secretsOn && scanCfg.SecretScan.Generic)
	})
	slow.Go(func() { gitState = gitStateChecks(root, cfg != nil && cfg.Team) })
	if team {
		slow.Go(func() { teamVersions = checkTeamVersions(root) })
	}
	defer slow.Wait() // every return path waits for its probes

	if m, err := loadManifest(root); err == nil {
		out = append(out, check{
			Section: "state", Name: "scripts/projects.json", Status: statusOK,
			Detail: fmt.Sprintf("%d projects", len(m.Projects)),
		})
		// Pending projects are invisible on cron runs (the sync hint only
		// lands in a log nobody tails) — doctor is where they must surface.
		if pending := m.pendingProjects(); len(pending) > 0 {
			names := make([]string, len(pending))
			for i, key := range pending {
				names[i] = m.Projects[key].Name
			}
			if len(names) > 5 {
				names = append(append([]string{}, names[:5]...), "…")
			}
			out = append(out, check{
				Section: "state", Name: "pending-projects", Status: statusWarn,
				Detail: fmt.Sprintf("%d project(s) discovered but awaiting approval: %s", len(pending), strings.Join(names, ", ")),
				Fix:    "run `scribe projects review` to approve/ignore (or set sync.auto_approve: true in scribe.yaml)",
			})
		}
		// A scribe KB listed as one of its own source projects is the
		// signature of the self-extraction bug: the KB re-ingests its own
		// wiki and accumulates duplicate pages. Extraction now skips these,
		// but the duplicates already on disk need a manual sweep — surface
		// the offending entries so the user knows where to look.
		var kbProjects []string
		for _, entry := range m.Projects {
			if entry != nil && withinScribeKB(entry.Path) {
				kbProjects = append(kbProjects, entry.Name)
			}
		}
		if len(kbProjects) > 0 {
			sort.Strings(kbProjects)
			out = append(out, check{
				Section: "state", Name: "kb-as-project", Status: statusWarn,
				Detail: "manifest lists scribe KB(s) as source projects: " + strings.Join(kbProjects, ", ") +
					" (now skipped, but may have created duplicate wiki pages)",
				Fix: "remove the entry from scripts/projects.json and review the wiki for duplicates (e.g. *.md.md)",
			})
		}
		// Manifest entries that are themselves linked worktrees predate
		// worktree folding: they duplicate the main repo's extraction
		// (one project per ticket branch). New discoveries fold
		// automatically; existing entries need a manual ignore.
		wts := manifestWorktreeEntries(m)
		worktreeProjects := make([]string, 0, len(wts))
		for _, wp := range wts {
			worktreeProjects = append(worktreeProjects, fmt.Sprintf("%s (worktree of %s)", wp.name, wp.main))
		}
		if len(worktreeProjects) > 0 {
			sort.Strings(worktreeProjects)
			out = append(out, check{
				Section: "state", Name: "worktree-projects", Status: statusWarn,
				Detail: "manifest entry is a linked git worktree, duplicating the main repo: " + strings.Join(worktreeProjects, ", "),
				Fix:    "run `scribe projects ignore <name>` — discovery folds worktrees into the main repo's entry and still collects their drop/research files",
			})
		}
	} else {
		out = append(out, check{
			Section: "state", Name: "scripts/projects.json", Status: statusFail,
			Detail: err.Error(),
			Fix:    "restore from git or rerun `scribe sync` to rebuild",
		})
	}

	// Unsubstituted template placeholders that leaked into KB paths
	// (e.g. projects/{{DOMAIN}}/…): a prompt var the extractor never filled,
	// echoed by the model into a title→path. The prompt seam now strips these,
	// but committed artifacts need a sweep. `lint --fix` removes them.
	if arts := findPlaceholderArtifacts(root); len(arts) > 0 {
		out = append(out, check{
			Section: "state", Name: "placeholder-artifacts", Status: statusWarn,
			Detail: "unsubstituted template placeholder(s) leaked into KB paths: " + strings.Join(arts, ", "),
			Fix:    "run `scribe lint --fix` to remove (git-recoverable)",
		})
	}

	// Team-mode secret scan over the KB on disk: catches both files the
	// commit gate is currently holding back AND leaks that landed in
	// the repo before the gate existed (or via another member's
	// disabled gate). Lines are rule label + file:line — never the
	// matched text.
	//
	// The secret scan and the conflict-marker scan below read the same
	// articles, so both run off one parallel read (doctorCorpusScan),
	// started at the top of this function.
	slow.Wait()
	if ck, ok := secretsRow(corpus, secretsOn); ok {
		out = append(out, ck)
	}

	// Stop-words hold scan: unlike the secret gate above, the stop-words
	// gate applies to solo KBs too (stopwords.go), so this check is
	// unconditional.
	if findings := findHeldStopWordsInKB(root, cfg); len(findings) > 0 {
		shown := findings
		if len(shown) > 5 {
			shown = append(append([]string{}, shown[:5]...), "…")
		}
		out = append(out, check{
			Section: "state", Name: "stopword-held-articles", Status: statusWarn,
			Detail: fmt.Sprintf("%d article(s) still held back by the stop-words gate: %s", len(findings), strings.Join(shown, ", ")),
			Fix:    "remove the held word, add 'scribe:allow' on the line, or delete the file if it shouldn't exist",
		})
	}

	// Unresolved merge-conflict markers in articles — the hazard of team
	// KBs with pull-before-sync: a botched merge lands "<<<<<<< HEAD"
	// blocks that poison search and LLM context until resolved.
	if ck, ok := conflictMarkersRow(corpus); ok {
		out = append(out, ck)
	}

	out = append(out, gitState...)

	// scribe.yaml scaffolded before an option existed never mentions it —
	// no migration needed (absent keys default safely), but the user
	// can't opt into what they can't see. OK-level: informational.
	if data, err := os.ReadFile(filepath.Join(root, "scribe.yaml")); err == nil {
		if missing := missingTemplateBlocks(string(data)); len(missing) > 0 {
			keys := make([]string, 0, len(missing))
			for _, seg := range missing {
				keys = append(keys, seg.key)
			}
			out = append(out, check{
				Section: "state", Name: "config-options", Status: statusOK,
				Detail: fmt.Sprintf("scribe.yaml predates %d option(s): %s", len(missing), strings.Join(keys, ", ")),
				Fix:    "run `scribe config update` to append commented docs (defaults unchanged)",
			})
		}
	}

	statePath := filepath.Join(root, "scripts", "imessage-state.json")
	if _, err := loadCaptureState(statePath); err == nil {
		out = append(out, check{Section: "state", Name: "scripts/imessage-state.json", Status: statusOK, Detail: "parsed"})
	} else {
		out = append(out, check{
			Section: "state", Name: "scripts/imessage-state.json", Status: statusFail,
			Detail: err.Error(),
			Fix:    "delete and rerun `scribe capture` to regenerate",
		})
	}

	// Generic JSON parse-check for the wiki-side state files.
	jsonFiles := []struct {
		rel string
		fix string
	}{
		{"wiki/_sessions_log.json", "run `scribe sync --sessions` to rebuild"},
		{"wiki/_backlinks.json", "run `scribe backlinks` to rebuild"},
	}
	for _, jf := range jsonFiles {
		out = append(out, checkJSONFile(root, jf.rel, jf.fix))
	}

	// Markdown files: exist + non-empty is enough.
	mdFiles := []struct {
		rel string
		fix string
	}{
		{"wiki/_index.md", "run `scribe index` to rebuild"},
		{"log.md", "append-only; restore from git"},
	}
	for _, mf := range mdFiles {
		abs := filepath.Join(root, mf.rel)
		info, err := os.Stat(abs)
		switch {
		case err != nil:
			out = append(out, check{Section: "state", Name: mf.rel, Status: statusFail, Detail: "missing", Fix: mf.fix})
		case info.Size() == 0:
			out = append(out, check{Section: "state", Name: mf.rel, Status: statusWarn, Detail: "empty file", Fix: mf.fix})
		default:
			out = append(out, check{Section: "state", Name: mf.rel, Status: statusOK, Detail: humanSize(info.Size())})
		}
	}

	if team {
		out = append(out, teamVersions...)
	}
	return out
}

// manifestWorktreeEntry is a manifest project whose path is a linked
// git worktree of main.
type manifestWorktreeEntry struct{ name, main string }

// manifestWorktreeEntries runs worktreeMainRoot over every manifest
// entry that exists on disk. Each probe is a git subprocess, so they run
// a few at a time: one after another they cost doctor half a second on
// a 57-project manifest (#178). Order is not meaningful; the caller
// sorts.
func manifestWorktreeEntries(m *Manifest) []manifestWorktreeEntry {
	var (
		mu  sync.Mutex
		out []manifestWorktreeEntry
		wg  sync.WaitGroup
	)
	sem := make(chan struct{}, 8)
	for _, entry := range m.Projects {
		if entry == nil || !dirExists(entry.Path) {
			continue
		}
		name, path := entry.Name, entry.Path
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			if main := worktreeMainRoot(path); main != "" {
				mu.Lock()
				out = append(out, manifestWorktreeEntry{name: name, main: main})
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	return out
}

// doctorCorpusScan is findSecretsInKB (when secrets is set) and
// findConflictMarkers in one pass: every file either scan covers is
// read once, and each scan sees exactly the files and order it would
// alone. Reading ~18k articles twice was a fifth of doctor's run time
// on a large KB (#178).
//
// Each scan also counts the files it could not read, so its doctor row
// can say the scan was incomplete instead of reporting clean.
func doctorCorpusScan(root string, secrets, includeGeneric bool) corpusScan {
	var cPaths, sPaths []string
	var listing sync.WaitGroup
	listing.Go(func() { cPaths = conflictScanPaths(root) })
	if secrets {
		listing.Go(func() { sPaths = secretScanPaths(root) })
	}
	listing.Wait()
	// all = sPaths, then any conflict path the secret scan does not
	// cover. Index maps tie each read back to each scan's own list.
	all := append([]string(nil), sPaths...)
	at := make(map[string]int, len(sPaths)+len(cPaths))
	for i, p := range sPaths {
		at[relPath(root, p)] = i
	}
	conflictAt := make([]int, len(cPaths))
	for j, p := range cPaths {
		rel := relPath(root, p)
		i, ok := at[rel]
		if !ok {
			i = len(all)
			all = append(all, p)
			at[rel] = i
		}
		conflictAt[j] = i
	}
	conflictOf := make([]int, len(all))
	for i := range conflictOf {
		conflictOf[i] = -1
	}
	for j, i := range conflictAt {
		conflictOf[i] = j
	}

	secretHits := make([][]secretHit, len(sPaths))
	lines := make([]int, len(cPaths))
	unreadable := readFilesParallel(all, func(i int, content []byte) {
		if i < len(sPaths) {
			secretHits[i] = scanContentForSecrets(content, includeGeneric)
		}
		if j := conflictOf[i]; j >= 0 {
			lines[j] = firstConflictMarkerLine(content)
		}
	})
	var res corpusScan
	if secrets {
		res.secrets = secretFindings(root, sPaths, secretHits)
		for i := range sPaths {
			if unreadable[i] {
				res.secretsUnreadable++
			}
		}
	}
	res.conflicts = conflictHits(root, cPaths, lines)
	for _, i := range conflictAt {
		if unreadable[i] {
			res.conflictsUnreadable++
		}
	}
	return res
}

// secretsRow is the secrets-in-articles row for a corpus scan; ok is
// false when the row is omitted (secret scan off, or nothing found and
// every file read). A scan that could not read some files warns even
// with no findings: an unread file is not a clean one.
func secretsRow(corpus corpusScan, secretsOn bool) (check, bool) {
	if !secretsOn {
		return check{}, false
	}
	findings, unreadable := corpus.secrets, corpus.secretsUnreadable
	switch {
	case len(findings) > 0:
		shown := findings
		if len(shown) > 5 {
			shown = append(append([]string{}, shown[:5]...), "…")
		}
		fix := "rewrite the line (rotate the credential if real), or add 'scribe:allow' on the line for placeholders"
		if unreadable > 0 {
			fix += "; make the unreadable files readable and rerun doctor"
		}
		return check{
			Section: "state", Name: "secrets-in-articles", Status: statusWarn,
			Detail: fmt.Sprintf("%d credential-shaped value(s) in KB articles: %s", len(findings), strings.Join(shown, ", ")) + unreadableNote(unreadable),
			Fix:    fix,
		}, true
	case unreadable > 0:
		return check{
			Section: "state", Name: "secrets-in-articles", Status: statusWarn,
			Detail: "no credential-shaped values found" + unreadableNote(unreadable),
			Fix:    unreadableFix,
		}, true
	}
	return check{}, false
}

// conflictMarkersRow is the conflict-markers row for a corpus scan, on
// the same terms as secretsRow.
func conflictMarkersRow(corpus corpusScan) (check, bool) {
	hits, unreadable := corpus.conflicts, corpus.conflictsUnreadable
	switch {
	case len(hits) > 0:
		names := make([]string, 0, len(hits))
		for _, h := range hits {
			names = append(names, fmt.Sprintf("%s:%d", h.Rel, h.Line))
		}
		if len(names) > 5 {
			names = append(names[:5], "…")
		}
		fix := "resolve the merge by hand (search the file for '<<<<<<<'), then commit"
		if unreadable > 0 {
			fix += "; make the unreadable files readable and rerun doctor"
		}
		return check{
			Section: "state", Name: "conflict-markers", Status: statusWarn,
			Detail: fmt.Sprintf("%d file(s) contain unresolved git conflict markers: %s", len(hits), strings.Join(names, ", ")) + unreadableNote(unreadable),
			Fix:    fix,
		}, true
	case unreadable > 0:
		return check{
			Section: "state", Name: "conflict-markers", Status: statusWarn,
			Detail: "no conflict markers found" + unreadableNote(unreadable),
			Fix:    unreadableFix,
		}, true
	}
	return check{}, false
}

// unreadableFix is the fix for a scan row whose only problem is files
// it could not read.
const unreadableFix = "make the unreadable files readable (permissions, open-file limit) and rerun doctor"

// corpusScan is doctorCorpusScan's result: each scan's findings and how
// many of its files could not be read.
type corpusScan struct {
	secrets             []string
	secretsUnreadable   int
	conflicts           []conflictHit
	conflictsUnreadable int
}

// unreadableNote is the suffix a scan row gets when some of its files
// could not be read; "" when all were.
func unreadableNote(n int) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("; %d file(s) unreadable, not scanned", n)
}

// checkJSONFile reads a file and attempts to json.Unmarshal it. Missing or
// corrupt files become FAILs with the caller-provided fix hint.
func checkJSONFile(root, rel, fix string) check {
	abs := filepath.Join(root, rel)
	data, err := os.ReadFile(abs)
	if err != nil {
		return check{Section: "state", Name: rel, Status: statusFail, Detail: "cannot read: " + err.Error(), Fix: fix}
	}
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		return check{Section: "state", Name: rel, Status: statusFail, Detail: "invalid JSON: " + err.Error(), Fix: fix}
	}
	return check{Section: "state", Name: rel, Status: statusOK, Detail: "parsed"}
}

// ---- Freshness ----

// freshnessSpec maps a monitored command to its max allowable gap since the
// last run that fired at all — a degraded run counts, because the question
// here is "did cron fire", not "did everything inside it succeed"; the errors
// section answers the latter. A nil/zero LastOk always yields a WARN — we prefer a
// loud "never ran" to silent drift.
type freshnessSpec struct {
	Command string // command path as written by writeRunRecord (e.g. "sync", "ingest drain")
	ArgFlag string // optional args-substring required (e.g. "--sessions") to distinguish modes of the same command
	// Exclusive marks an ArgFlag that selects a different job rather
	// than an extension of the default one: `dream --hot` is a daily
	// mini pass, not the weekly dream, so it must not refresh the bare
	// "dream" key — the daily run would hide a weekly one that stopped.
	// `sync --sessions` stays inclusive: it extracts projects too.
	Exclusive bool
	// TeamCommit lets a team KB count a full-dream commit on the shared
	// branch (any machine) as a run: the dream runs once per team.
	TeamCommit bool
	Label      string
	MaxGap     time.Duration
	Fix        string
}

// fullDreamMaxGap is doctor's budget for the weekly dream. teamDreamWindow
// plus one weekly slot must fit inside it (see dream_lease.go).
const fullDreamMaxGap = 10 * 24 * time.Hour

var freshnessSpecs = []freshnessSpec{
	{Command: "sync", Label: "sync (projects)", MaxGap: 6 * time.Hour, Fix: "scribe sync"},
	{Command: "sync", ArgFlag: "--sessions", Label: "sync (sessions)", MaxGap: 36 * time.Hour, Fix: "scribe sync --sessions"},
	{Command: "lint", Label: "lint", MaxGap: 48 * time.Hour, Fix: "scribe lint"},
	{Command: "dream", TeamCommit: true, Label: "dream", MaxGap: fullDreamMaxGap, Fix: "scribe dream"},
	{Command: "dream", ArgFlag: "--hot", Exclusive: true, Label: "dream (hot)", MaxGap: 36 * time.Hour, Fix: "scribe dream --hot"},
	{Command: "capture", Label: "capture", MaxGap: 12 * time.Hour, Fix: "scribe capture --fetch"},
	{Command: "commit", Label: "commit", MaxGap: 6 * time.Hour, Fix: "scribe commit"},
	{Command: "ingest drain", Label: "ingest drain", MaxGap: 3 * time.Hour, Fix: "scribe ingest drain"},
}

// runRecord mirrors the JSONL schema writeRunRecord emits in main.go.
type runRecord struct {
	Command   string   `json:"command"`
	Status    string   `json:"status"`
	Timestamp string   `json:"timestamp"`
	Args      []string `json:"args"`
}

// loadRunRecords scans output/runs/*.jsonl and returns, for each command key,
// the newest "ok"-or-"degraded" timestamp. Keys are either the bare command path ("sync")
// or "<command> <flag>" ("sync --sessions") so the freshness specs can
// distinguish the two modes that share the same command path. A
// "skipped" record (lock busy, lease elsewhere, rate-limited before any
// work) is not a run and never refreshes a key.
//
// A missing runs directory is not an error — doctor must work on fresh
// checkouts before any scribe commands have been logged.
func loadRunRecords(root string) (map[string]time.Time, error) {
	result := map[string]time.Time{}
	err := forEachRunRecord(root, func(r runRecord, ts time.Time) {
		if !hasExclusiveModeFlag(r.Command, r.Args) {
			if prev, ok := result[r.Command]; !ok || ts.After(prev) {
				result[r.Command] = ts
			}
		}
		// Flag-specific keys so modes like `sync --sessions` track separately.
		for _, arg := range r.Args {
			if strings.HasPrefix(arg, "--") {
				key := r.Command + " " + arg
				if prev, ok := result[key]; !ok || ts.After(prev) {
					result[key] = ts
				}
			}
		}
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// forEachRunRecord calls fn for every "ok" or "degraded" run record in
// output/runs/*.jsonl, with its parsed timestamp. A missing runs directory
// is no records, not an error.
func forEachRunRecord(root string, fn func(r runRecord, ts time.Time)) error {
	runsDir := filepath.Join(root, "output", "runs")
	entries, err := os.ReadDir(runsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		f, err := os.Open(filepath.Join(runsDir, e.Name()))
		if err != nil {
			continue
		}
		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 64*1024), 1024*1024)
		for scanner.Scan() {
			var r runRecord
			if err := json.Unmarshal(scanner.Bytes(), &r); err != nil {
				continue
			}
			// "degraded" means the command ran and exited 0 with a phase
			// failure logged over. For freshness the question is only
			// whether the job fired, so it counts exactly like "ok" —
			// the failure itself surfaces in the errors section.
			if (r.Status != "ok" && r.Status != "degraded") || r.Command == "" {
				continue
			}
			ts, err := time.Parse(time.RFC3339, r.Timestamp)
			if err != nil {
				continue
			}
			fn(r, ts)
		}
		if err := scanner.Err(); err != nil {
			// Partial data only skews this one file's freshness reading;
			// keep auditing the rest, but say so on stderr.
			logMsg("doctor", "read %s truncated: %v", e.Name(), err)
		}
		_ = f.Close()
	}
	return nil
}

// hasExclusiveModeFlag reports whether args select a job that must not
// count as the command's default mode — see freshnessSpec.Exclusive.
// Derived from freshnessSpecs so the two cannot drift.
func hasExclusiveModeFlag(command string, args []string) bool {
	for _, spec := range freshnessSpecs {
		if spec.Command != command || !spec.Exclusive || spec.ArgFlag == "" {
			continue
		}
		for _, a := range args {
			if a == spec.ArgFlag {
				return true
			}
		}
	}
	return false
}

// classifyFreshness compares a last-ok timestamp to a threshold and returns
// the status word plus a display detail. Extracted as a pure function so the
// thresholds are unit-testable without setting up a fake filesystem.
func classifyFreshness(lastOk time.Time, now time.Time, gap time.Duration) (checkStatus, string) {
	if lastOk.IsZero() {
		return statusWarn, "never run (no record in output/runs/)"
	}
	age := now.Sub(lastOk)
	if age > gap {
		return statusWarn, fmt.Sprintf("last run %s ago — expected ≤ %s", shortDuration(age), shortDuration(gap))
	}
	return statusOK, "last run " + shortDuration(age) + " ago"
}

// runError captures the latest error timestamp + message for one command key.
// loadRunErrors populates these so checkRecentErrors can surface the most
// recent failure per command within the configured window.
type runError struct {
	When  time.Time
	Msg   string
	Args  []string
	Count int
	First time.Time
	// BudgetStop: in every run of the current streak, every failed phase
	// was stopped by the daily budget ceiling, not by a fault.
	BudgetStop bool
}

// loadRunErrors reads daily files since the bounded cutoff supplied by the
// caller. It retains the latest failure and current error/degraded streak per
// command mode. Success resets the streak without hiding the recent error;
// skipped runs do neither. Timestamp order matters, not physical append order.
func loadRunErrors(root string, since time.Time) (map[string]runError, error) {
	runsDir := filepath.Join(root, "output", "runs")
	entries, err := os.ReadDir(runsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]runError{}, nil
		}
		return nil, err
	}
	result := map[string]runError{}
	type event struct {
		key    string
		status string
		error  runError
	}
	var events []event
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		// Daily filenames let us avoid opening historical logs. Include one
		// extra date for records whose timestamp uses a different timezone.
		if e.Name() < since.Add(-24*time.Hour).Format("2006-01-02")+".jsonl" {
			continue
		}
		f, err := os.Open(filepath.Join(runsDir, e.Name()))
		if err != nil {
			return nil, err
		}
		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 64*1024), 1024*1024)
		for scanner.Scan() {
			var r struct {
				Command   string            `json:"command"`
				Status    string            `json:"status"`
				Timestamp string            `json:"timestamp"`
				Error     string            `json:"error"`
				Args      []string          `json:"args"`
				Degraded  []string          `json:"degraded"`
				DegErrors map[string]string `json:"degraded_errors"`
			}
			if err := json.Unmarshal(scanner.Bytes(), &r); err != nil {
				continue
			}
			if r.Status != "error" && r.Status != "degraded" && r.Status != "ok" {
				continue
			}
			// A report's exit status mirrors other failures; counting it would
			// make an alert perpetuate itself after the original job recovered.
			if r.Command == "" || r.Command == "doctor" {
				continue
			}
			if r.Status == "degraded" {
				// The process exited 0; the failure is in named phases.
				// Surface it here or a partial failure is invisible on
				// every doctor surface.
				if len(r.Degraded) == 0 {
					// Only reachable from a hand-edited record; without
					// this the message renders as "partial failure in ".
					r.Error = "partial failure (phases not recorded)"
				} else {
					r.Error = "partial failure in " + strings.Join(r.Degraded, ", ")
					if msg, ok := r.DegErrors[r.Degraded[0]]; ok && msg != "" {
						r.Error += ": " + msg
					}
				}
			}
			ts, err := time.Parse(time.RFC3339, r.Timestamp)
			if err != nil || ts.Before(since) {
				continue
			}
			budgetStop := r.Status == "degraded" && allBudgetStops(r.Degraded, r.DegErrors)
			events = append(events, event{runErrorKey(r.Command, r.Args), r.Status, runError{When: ts, Msg: r.Error, Args: r.Args, BudgetStop: budgetStop}})
		}
		if err := scanner.Err(); err != nil {
			_ = f.Close()
			return nil, fmt.Errorf("read %s: %w", e.Name(), err)
		}
		_ = f.Close()
	}
	sort.SliceStable(events, func(i, j int) bool { return events[i].error.When.Before(events[j].error.When) })
	for _, ev := range events {
		prev := result[ev.key]
		if ev.status == "ok" {
			if !prev.When.IsZero() {
				prev.Count = 0
				prev.First = time.Time{}
				result[ev.key] = prev
			}
			continue
		}
		next := ev.error
		next.Count = prev.Count + 1
		next.First = prev.First
		// A streak is a budget streak only while every run in it was one:
		// real failures followed by a budget stop are still real failures.
		next.BudgetStop = ev.error.BudgetStop && (prev.Count == 0 || prev.BudgetStop)
		if prev.Count == 0 {
			next.First = next.When
		}
		result[ev.key] = next
	}
	return result, nil
}

// allBudgetStops reports whether every degraded phase was stopped by the
// daily budget ceiling. No phases means no evidence, so false.
func allBudgetStops(phases []string, msgs map[string]string) bool {
	if len(phases) == 0 {
		return false
	}
	for _, phase := range phases {
		if !strings.Contains(msgs[phase], budgetStopReason) {
			return false
		}
	}
	return true
}

// runErrorKey gives the modes freshness tracks on their own ("sync
// --sessions", "dream --hot") a streak separate from the command's default
// mode, so one mode succeeding cannot reset the other's failures.
func runErrorKey(command string, args []string) string {
	for _, spec := range freshnessSpecs {
		if spec.Command == command && spec.ArgFlag != "" && slices.Contains(args, spec.ArgFlag) {
			return command + " " + spec.ArgFlag
		}
	}
	return command
}

// checkRecentErrors reports the newest error-per-command inside the window.
// Errors are warnings by default because a single transient failure shouldn't
// fail the doctor exit code — but repeated failures (e.g. every scheduled
// triage run over a whole day) still get surfaced instead of being masked by
// the latest successful run, which was the original doctor blind spot.
func checkRecentErrors(root string, now time.Time, window time.Duration) []check {
	since := now.Add(-30 * 24 * time.Hour)
	errs, err := loadRunErrors(root, since)
	if err != nil {
		return []check{{
			Section: "errors", Name: "output/runs", Status: statusFail,
			Detail: err.Error(),
			Fix:    "check filesystem permissions on output/runs/",
		}}
	}
	if len(errs) == 0 {
		return []check{{
			Section: "errors", Name: "recent runs", Status: statusOK,
			Detail: "no errors in last " + shortDuration(window),
		}}
	}
	// Stable order: sort command keys.
	keys := make([]string, 0, len(errs))
	for k := range errs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []check
	for _, k := range keys {
		e := errs[k]
		if e.Count == 0 && e.When.Before(now.Add(-window)) {
			continue
		}
		age := shortDuration(now.Sub(e.When))
		detail := fmt.Sprintf("last error %s ago: %s", age, truncateError(e.Msg))
		status := statusWarn
		if e.Count > 0 {
			detail = fmt.Sprintf("failing for %s (%d consecutive runs observed in last 30d) — last: %s", shortDuration(now.Sub(e.First)), e.Count, truncateError(e.Msg))
		}
		// A run the daily budget ceiling stopped did what the user asked
		// for: it is a cap, not a fault, and it clears at 00:00 UTC.
		if e.Count >= 3 && !e.BudgetStop {
			status = statusFail
		}
		out = append(out, check{
			Section: "errors", Name: k, Status: status,
			Detail: detail,
			Fix:    fixHintForError(k, e.Msg, e.BudgetStop),
		})
	}
	if len(out) == 0 {
		out = append(out, check{Section: "errors", Name: "recent runs", Status: statusOK, Detail: "no recent or ongoing errors"})
	}
	return out
}

// attentionReportFile is the KB-root report `doctor --write-attention` writes.
const attentionReportFile = "NEEDS-ATTENTION.md"

const attentionMarker = "<!-- scribe:generated-attention -->\n"

// writeAttentionReport owns only its generated file, never a user's document.
// Stable content avoids hourly auto-commits when the diagnosis has not changed.
func writeAttentionReport(root string, checks []check) error {
	path := filepath.Join(root, attentionReportFile)
	old, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if err == nil && !strings.HasPrefix(string(old), attentionMarker) {
		return fmt.Errorf("refusing to overwrite or remove user-owned %s", path)
	}
	var body strings.Builder
	body.WriteString(attentionMarker + "# Scribe needs attention\n\nGenerated by `scribe doctor --write-attention`. Run `scribe doctor` for a fresh diagnosis.\n")
	fails := 0
	for _, ck := range checks {
		if ck.Status != statusFail {
			continue
		}
		fails++
		fmt.Fprintf(&body, "\n## %s: %s\n\n%s\n\nRemediation: %s\n", ck.Section, ck.Name, ck.Detail, ck.Fix)
	}
	if fails == 0 {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if body.String() == string(old) {
		return nil
	}
	return writeFileAtomic(path, []byte(body.String()), 0o600)
}

// fixHintForError turns a known error signature into a runnable command the
// user can paste. Falls back to "read the jsonl" when the pattern doesn't
// match — that's still useful, just less directed.
func fixHintForError(command, msg string, budgetStop bool) string {
	lower := strings.ToLower(msg)
	switch {
	case budgetStop:
		return "the daily budget ceiling stopped these runs; it resets at 00:00 UTC. See `scribe cost --days 1`, and raise sync.daily_output_token_ceiling or sync.daily_cost_ceiling_usd if this is normal load"
	case strings.Contains(lower, "operation not permitted") && command == "capture":
		return "run: scribe fda  (grants Full Disk Access interactively)"
	case strings.Contains(lower, "no such module: fts5"):
		return "rebuild with sqlite_fts5 tag: make install (or reinstall via brew)"
	case strings.Contains(lower, "self-chat handles") && strings.Contains(lower, "exist in chat.db"):
		return "fix capture.self_chat_handles in scribe.yaml"
	case strings.Contains(lower, "no self-chat handle configured"):
		return "set capture.self_chat_handles in scribe.yaml or SCRIBE_SELF_CHAT_ID"
	case strings.Contains(lower, "rate limit"):
		return "wait out Anthropic rate-limit; scribe sync resumes automatically next run"
	}
	return "inspect output/runs/"
}

// truncateError keeps the error section readable — full messages can run past
// 200 chars and break the aligned text layout in printChecksText.
func truncateError(msg string) string {
	msg = strings.ReplaceAll(msg, "\n", " ")
	if msg == "" {
		return "(no message)"
	}
	// Cut from the middle: the head names the failing step and the tail
	// usually says what to do ("… needs manual resolution").
	const head, tail = 60, 75
	r := []rune(msg)
	if len(r) > head+tail+1 {
		return string(r[:head]) + " … " + string(r[len(r)-tail:])
	}
	return msg
}

func checkFreshness(root string, now time.Time, team bool) []check {
	records, err := loadRunRecords(root)
	if err != nil {
		return []check{{
			Section: "freshness", Name: "output/runs", Status: statusFail,
			Detail: err.Error(),
			Fix:    "check filesystem permissions on output/runs/",
		}}
	}
	var out []check
	for _, spec := range freshnessSpecs {
		key := spec.Command
		if spec.ArgFlag != "" {
			key = spec.Command + " " + spec.ArgFlag
		}
		lastOk := records[key]
		teamAuthor := ""
		if team && spec.TeamCommit {
			if c, ok := lastFullDreamCommit(root, now.Add(-spec.MaxGap), now); ok && c.When.After(lastOk) {
				lastOk, teamAuthor = c.When, c.Author
			}
		}
		status, detail := classifyFreshness(lastOk, now, spec.MaxGap)
		if teamAuthor != "" {
			detail += " (team: " + teamAuthor + ")"
		}
		ck := check{Section: "freshness", Name: spec.Label, Status: status, Detail: detail}
		if status != statusOK {
			ck.Fix = spec.Fix
		}
		out = append(out, ck)
	}
	return out
}

// qmdIndexMaxLag is how far the qmd index may trail the newest committed
// markdown before doctor warns. Sync reindexes whenever it produces
// something and commit whenever it commits wiki content, so on a working
// install the lag is hours at most; two days means reindexes are failing
// or not running.
const qmdIndexMaxLag = 48 * time.Hour

// checkQMDIndex judges the qmd index by its outcome rather than its
// inputs. The deps check proves qmd can run; this one proves it has been
// running for THIS KB. A 17-day-stale index went unnoticed precisely
// because every input check looked fine. Three failure shapes:
//
//   - no collection covers the KB: search cannot see it, and every
//     reindex is a clean-exit no-op;
//   - the index trails the KB's newest markdown commit by more than
//     qmdIndexMaxLag;
//   - output/ is indexed: scribe's gitignored scratch (drop staging,
//     absorb chunks) is tens of thousands of near-duplicates of real
//     articles, crowding search results.
//
// Read-only qmd calls (collection list/show, ls); none touch the index
// for writing. Silent when qmd cannot be queried — deps already says why.
func checkQMDIndex(root string, now time.Time) []check {
	return checkQMDIndexWith(root, now, lookupQMDCollection(root))
}

// checkQMDIndexWith is checkQMDIndex over a lookup the caller already
// ran (doctor shares one with the status block).
func checkQMDIndexWith(root string, now time.Time, l qmdLookup) []check {
	if l.Err != nil {
		return nil
	}
	const name = "qmd index"
	col := l.Col
	if !l.Found {
		return []check{{
			Section: "freshness", Name: name, Status: statusWarn,
			Detail: "no qmd collection covers this KB — search cannot see it and every reindex indexes nothing",
			Fix:    "qmd collection add " + shellQuote(root) + " --name " + shellQuote(filepath.Base(root)) + `, then add ignore: ["output/**", "wiki/_index.md"] under it in ~/.config/qmd/index.yml`,
		}}
	}

	// The git log is only needed to judge the index's age, and runs
	// while qmd lists output/: both are subprocesses on doctor's
	// critical path (#178).
	age, ageOK := parseQMDAge(col.Updated)
	var (
		lastCommit   time.Time
		lastCommitOK bool
		gitDone      sync.WaitGroup
	)
	if ageOK {
		gitDone.Go(func() { lastCommit, lastCommitOK = lastMarkdownCommit(root) })
	}
	ls, lsErr := runQMD(root, "ls", col.Name+"/output")
	gitDone.Wait()

	var out []check
	detail := col.Name
	if col.Files != "" {
		detail += " — " + col.Files + " files"
	}
	status, fix := statusOK, ""
	if ageOK {
		detail += ", updated " + col.Updated
		if lastCommitOK {
			if lag := lastCommit.Sub(now.Add(-age)); lag > qmdIndexMaxLag {
				status = statusWarn
				detail += fmt.Sprintf(", %s behind the newest markdown commit", shortDuration(lag))
				fix = "scribe sync --reindex; if it recurs, scheduled reindexes are failing — see `scribe doctor --section deps` and output/runs"
			}
		}
	}
	out = append(out, check{Section: "freshness", Name: name, Status: status, Detail: detail, Fix: fix})

	if lsErr == nil {
		prefix := "qmd://" + col.Name + "/output/"
		if n := strings.Count(ls, prefix); n > 0 {
			out = append(out, check{
				Section: "freshness", Name: "qmd scope", Status: statusWarn,
				// "at least": qmd exits before a large stdout pipe drains, so
				// a big listing arrives truncated. It only ever undercounts.
				Detail: fmt.Sprintf("output/ is indexed (at least %d files) — scribe's scratch (drop staging, absorb chunks) duplicates real articles in search", n),
				Fix:    `add "output/**" to ignore: under ` + col.Name + " in ~/.config/qmd/index.yml, then qmd update",
			})
		}
	}
	return out
}

// lastMarkdownCommit is the commit time of the newest commit touching a
// markdown file in root.
func lastMarkdownCommit(root string) (time.Time, bool) {
	out, err := runCmdErr(root, "git", "log", "-1", "--format=%ct", "--", "*.md")
	if err != nil {
		return time.Time{}, false
	}
	secs, err := strconv.ParseInt(strings.TrimSpace(out), 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	return time.Unix(secs, 0), true
}

// Provider-staleness thresholds. A provider is only judged when it has
// enough history to represent a habit rather than an experiment, and
// only while ccrider is demonstrably still indexing *something* — the
// freshest provider is the reference clock, so "my laptop was off for a
// month" can't light the whole section up.
// providerAbandonedAfter closes the alert window. A provider quiet for
// two weeks while others flow is suspicious and worth one line; a
// provider quiet for three months is a tool you stopped using, and
// warning about it every run is noise nobody can act on. Between the two
// bounds the row nags; past the far one it drops to the inventory.
const (
	providerMinSessions    = 5
	providerStaleAfter     = 14 * 24 * time.Hour
	providerAbandonedAfter = 90 * 24 * time.Hour
	providerIndexActiveIn  = 48 * time.Hour
)

// ccriderProviderStat is one provider's slice of ccrider's index.
type ccriderProviderStat struct {
	Provider string
	Sessions int
	Newest   time.Time
}

// checkProviderMining flags a coding agent whose sessions stopped
// arriving in ccrider's index while other agents kept flowing.
//
// This is the silent-failure class that cost three weeks of Amp threads
// in 2026-07: ccrider's Amp importer is gated behind `amp_enabled` in
// ~/.config/ccrider/config.toml, and with the toggle off `ccrider sync`
// prints a per-provider line for everyone else and simply omits Amp —
// no warning, no error, no zero count. scribe then reported healthy runs
// while harvesting nothing, because scribe only ever reads the index and
// an absent provider looks exactly like an idle one.
//
// The check can't distinguish "the importer broke" from "you stopped
// using that agent" — nothing in the DB carries that intent — so the row
// states both readings instead of asserting one. What makes it worth
// printing is the comparison: a provider frozen for weeks *while another
// provider indexed an hour ago* means ccrider is running and this
// provider alone stopped, which is the shape of a real breakage.
func checkProviderMining(cfg *ScribeConfig, now time.Time) []check {
	if cfg == nil || !fileExists(cfg.CcriderDB) {
		return nil // checkConfig already FAILs on a missing ccrider DB.
	}
	stats, err := loadCcriderProviderStats(cfg.CcriderDB)
	if err != nil {
		return []check{{
			Section: "freshness", Name: "session providers", Status: statusWarn,
			Detail: "could not read ccrider index: " + err.Error(),
			Fix:    "check ~/.config/ccrider/sessions.db, or run `ccrider sync` once",
		}}
	}
	if len(stats) == 0 {
		return []check{{
			Section: "freshness", Name: "session providers", Status: statusWarn,
			Detail: "ccrider index has no sessions yet",
			Fix:    "run `ccrider sync`",
		}}
	}

	// Reference clock: the most recently indexed session across all
	// providers. Without a live reference we can't tell a broken
	// importer from a machine that simply wasn't used.
	var newest time.Time
	for _, s := range stats {
		if s.Newest.After(newest) {
			newest = s.Newest
		}
	}
	indexActive := !newest.IsZero() && now.Sub(newest) <= providerIndexActiveIn

	var stale []ccriderProviderStat
	inventory := make([]string, 0, len(stats))
	for _, s := range stats {
		age := now.Sub(s.Newest)
		label := fmt.Sprintf("%s %s", s.Provider, shortDuration(age))
		if age >= providerAbandonedAfter {
			label += " (inactive)"
		}
		inventory = append(inventory, label)
		if s.Sessions >= providerMinSessions && age >= providerStaleAfter && age < providerAbandonedAfter {
			stale = append(stale, s)
		}
	}

	// Only one provider has ever been indexed: there's no second clock to
	// compare against, so report the inventory and judge nothing.
	if !indexActive || len(stats) < 2 || len(stale) == 0 {
		return []check{{
			Section: "freshness", Name: "session providers", Status: statusOK,
			Detail: strings.Join(inventory, ", ") + " (newest session per provider)",
		}}
	}

	out := make([]check, 0, len(stale))
	for _, s := range stale {
		out = append(out, check{
			Section: "freshness", Name: "provider " + s.Provider, Status: statusWarn,
			Detail: fmt.Sprintf("%d sessions, newest %s ago — but ccrider indexed another provider %s ago, so either its importer stopped or you stopped using it",
				s.Sessions, shortDuration(now.Sub(s.Newest)), shortDuration(now.Sub(newest))),
			Fix: providerMiningFix(s.Provider),
		})
	}
	return out
}

// providerMiningFix names the importer knob for providers whose ingest
// path is known to be gated. Amp is the documented case; every other
// provider gets the generic re-sync advice.
func providerMiningFix(provider string) string {
	if strings.EqualFold(provider, "amp") {
		return "if still using Amp: set `amp_enabled = true` in ~/.config/ccrider/config.toml (its importer is opt-in and silent when off), then `ccrider sync`"
	}
	return "if still using " + provider + ": run `ccrider sync` and confirm it prints a line for that provider"
}

// loadCcriderProviderStats reads ccrider's per-provider index state.
// Read-only: scribe never writes to another tool's database.
func loadCcriderProviderStats(dbPath string) ([]ccriderProviderStat, error) {
	db, err := openSQLiteRO(dbPath)
	if err != nil {
		return nil, err
	}
	defer db.Close()

	// doctor is budgeted under a second; a GROUP BY over the sessions
	// table is milliseconds, but the timeout keeps a locked or corrupt
	// DB from hanging the whole health check.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	rows, err := db.QueryContext(ctx, `SELECT COALESCE(provider, 'claude'), COUNT(*), MAX(updated_at)
		FROM sessions GROUP BY 1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []ccriderProviderStat
	for rows.Next() {
		var s ccriderProviderStat
		var newest sql.NullString
		if err := rows.Scan(&s.Provider, &s.Sessions, &newest); err != nil {
			return nil, err
		}
		// A provider with no parseable timestamp can't be aged; keeping
		// it with a zero time would read as "infinitely stale", so drop
		// it rather than invent an alarm.
		if !newest.Valid {
			continue
		}
		ts, ok := parseCcriderTime(newest.String)
		if !ok {
			continue
		}
		s.Newest = ts
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Newest.After(out[j].Newest) })
	return out, nil
}

// parseCcriderTime decodes ccrider's updated_at. It stores Go's
// time.Time.String() output ("2026-08-10 08:23:54.349 +0000 UTC"), but
// older rows and a future schema change could carry RFC3339, so the
// layouts are tried in order rather than assuming one.
func parseCcriderTime(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{
		"2006-01-02 15:04:05.999999999 -0700 MST",
		"2006-01-02 15:04:05 -0700 MST",
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05",
	} {
		if ts, err := time.Parse(layout, s); err == nil {
			return ts, true
		}
	}
	return time.Time{}, false
}

// ---- Formatting helpers ----

func shortDuration(d time.Duration) string {
	if d < 0 {
		d = -d
	}
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		h := int(d.Hours())
		m := int(d.Minutes()) - h*60
		if m == 0 {
			return fmt.Sprintf("%dh", h)
		}
		return fmt.Sprintf("%dh%dm", h, m)
	default:
		days := int(d / (24 * time.Hour))
		h := int((d % (24 * time.Hour)).Hours())
		if h == 0 {
			return fmt.Sprintf("%dd", days)
		}
		return fmt.Sprintf("%dd%dh", days, h)
	}
}

func humanSize(bytes int64) string {
	const unit = 1024
	if bytes < unit {
		return fmt.Sprintf("%dB", bytes)
	}
	div, exp := int64(unit), 0
	for n := bytes / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f%cB", float64(bytes)/float64(div), "KMGT"[exp])
}

func printChecksText(all []check, root string) {
	fmt.Printf("KB root: %s\n\n", root)

	sectionOrder := []string{}
	bySection := map[string][]check{}
	for _, ck := range all {
		if _, ok := bySection[ck.Section]; !ok {
			sectionOrder = append(sectionOrder, ck.Section)
		}
		bySection[ck.Section] = append(bySection[ck.Section], ck)
	}

	titles := map[string]string{
		"deps":      "Dependencies:",
		"config":    "Config:",
		"convert":   "Convert (file ingestion):",
		"cron":      "Cron (LaunchAgents):",
		"state":     "State files:",
		"freshness": "Freshness (from output/runs/):",
		"errors":    "Recent run errors:",
	}

	ok, warn, fail := 0, 0, 0
	for _, sec := range sectionOrder {
		fmt.Println(titles[sec])
		maxName := 0
		for _, ck := range bySection[sec] {
			if len(ck.Name) > maxName {
				maxName = len(ck.Name)
			}
		}
		for _, ck := range bySection[sec] {
			marker := "[ok]  "
			switch ck.Status {
			case statusWarn:
				marker = "[warn]"
				warn++
			case statusFail:
				marker = "[FAIL]"
				fail++
			default:
				ok++
			}
			fmt.Printf("  %s  %-*s  %s\n", marker, maxName, ck.Name, ck.Detail)
			if ck.Fix != "" {
				fmt.Printf("          fix: %s\n", ck.Fix)
			}
		}
		fmt.Println()
	}

	fmt.Printf("Summary: %d ok, %d warn, %d FAIL\n", ok, warn, fail)
}

func printChecksJSON(all []check, root string) {
	ok, warn, fail := 0, 0, 0
	for _, ck := range all {
		switch ck.Status {
		case statusOK:
			ok++
		case statusWarn:
			warn++
		case statusFail:
			fail++
		}
	}
	if all == nil {
		all = []check{}
	}
	payload := map[string]any{
		"kb_root": root,
		"checks":  all,
		"summary": map[string]int{"ok": ok, "warn": warn, "fail": fail},
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(payload); err != nil {
		logMsg("doctor", "encode json output: %v", err)
	}
}

// checkVaultScaffolding flags directories from other vault tools that have
// snuck into the KB. Logseq, in particular, will autosave a backup .md per
// edit into logseq/bak/ — left alone, that tree grows to thousands of
// orphan files that bloat the Obsidian graph and pad commit diffs.
//
// Detection is intentionally narrow: we report on dirs we are confident
// the user does not need. The fix is "git rm + .gitignore", but the user
// pulls the trigger.
func checkVaultScaffolding(root string) []check {
	var out []check
	type probe struct {
		rel    string
		label  string
		reason string
	}
	probes := []probe{
		{rel: "logseq", label: "logseq/", reason: "Logseq autosave backups + config (logseq/bak/ grows ~1 file per edit)"},
		{rel: "pages", label: "pages/", reason: "Logseq scaffolding directory (Obsidian uses the type-named dirs instead)"},
	}
	found := false
	for _, p := range probes {
		full := filepath.Join(root, p.rel)
		info, err := os.Stat(full)
		if err != nil || !info.IsDir() {
			continue
		}
		found = true
		fileCount, dirSize := dirStats(full)
		detail := fmt.Sprintf("%s — %d files, %s — %s", p.label, fileCount, humanBytes(dirSize), p.reason)
		out = append(out, check{
			Section: "vault", Name: "stray-scaffolding", Status: statusWarn,
			Detail: detail,
			Fix:    fmt.Sprintf("rm -rf %s && echo '%s' >> .gitignore", p.label, p.label),
		})
	}
	if !found {
		out = append(out, check{
			Section: "vault", Name: "scaffolding", Status: statusOK,
			Detail: "no stray vault directories",
		})
	}
	return out
}

// dirStats walks a directory and returns (file count, total bytes). Best
// effort — silently skips entries it can't stat.
func dirStats(dir string) (int, int64) {
	var files int
	var size int64
	_ = filepath.Walk(dir, func(_ string, info os.FileInfo, err error) error {
		if err != nil || info == nil {
			return nil //nolint:nilerr // best-effort traversal; skip unreadable entries
		}
		if !info.IsDir() {
			files++
			size += info.Size()
		}
		return nil
	})
	return files, size
}

func humanBytes(n int64) string {
	const (
		_  = iota
		KB = 1 << (10 * iota)
		MB
		GB
	)
	switch {
	case n >= GB:
		return fmt.Sprintf("%.1f GB", float64(n)/float64(GB))
	case n >= MB:
		return fmt.Sprintf("%.1f MB", float64(n)/float64(MB))
	case n >= KB:
		return fmt.Sprintf("%.1f KB", float64(n)/float64(KB))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

// attentionReportCheck flags a tracked NEEDS-ATTENTION.md in a KB that
// pulls from a remote: each machine rewrites the report, so two machines
// conflict on it. Keyed on machines, not people: one person syncing from
// two machines hits the same conflict.
func attentionReportCheck(tracked, hasRemote bool) check {
	c := check{Section: "state", Name: "attention-report", Status: statusOK, Detail: attentionReportFile + " is not tracked"}
	switch {
	case tracked && hasRemote:
		c.Status = statusWarn
		c.Detail = attentionReportFile + " is tracked; it is a per-machine report, so machines that share this KB conflict on it"
		c.Fix = "git rm --cached " + attentionReportFile + ", add " + attentionReportFile + " to .gitignore, then commit and push"
	case tracked:
		c.Detail = attentionReportFile + " is tracked; no remote, so no pull conflicts"
	}
	return c
}
