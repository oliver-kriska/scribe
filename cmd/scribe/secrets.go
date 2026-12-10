package main

import (
	"bytes"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Secret-scan gate for team KBs. Articles are LLM-written from session
// transcripts that routinely contain credentials, and in team mode a
// commit leaves the machine — so staged wiki articles are scanned with
// a curated ruleset before they can be committed, and offending files
// are held back (per-file, never a whole-run abort: sync runs on cron
// with nobody at the terminal).
//
// Design follows the precedents researched in
// .claude/research/2026-06-10-secret-scan-approaches.md:
//   - rules are distinctive-prefix regexes taken from gitleaks/TruffleHog
//     (the same curation Claude Code's team-memory scanner ships);
//     precision over recall, zero standalone entropy detection
//   - entropy is only a per-rule confirmation gate on the two
//     contextual rules, exactly how gitleaks uses it
//   - the matched text is NEVER stored, logged, or returned — hits
//     carry rule label + file:line only
//   - `scribe:allow` (or `gitleaks:allow`) anywhere on the line
//     suppresses it; placeholder-shaped values never fire

// SecretScanConfig tunes the team-mode credential gate. The gate is ON
// by default whenever team: true — defaults chosen so the safe path
// needs zero config.
type SecretScanConfig struct {
	// Disable turns the gate off entirely. Trust-locked in team mode.
	Disable bool `yaml:"disable"`
	// Enable switches the gate on for a solo KB, where it is off by
	// default (a private repo has nobody to push a secret to). Team KBs
	// ignore it — they are on unless Disable. Trust-locked like the rest
	// of the struct.
	Enable bool `yaml:"enable"`
	// Generic enables the noisy generic key=value assignment rule
	// (entropy-gated). Default off — articles legitimately say things
	// like "set api_key: in scribe.yaml" all the time.
	Generic bool `yaml:"generic"`
	// AllowPaths exempts KB-relative path globs from the gate
	// (e.g. wiki/examples). Same pattern semantics as sources filters.
	AllowPaths []string `yaml:"allow_paths"`
}

// secretRule is one detection pattern. Group selects the submatch
// holding the secret for allowlist/entropy checks (0 = whole match).
type secretRule struct {
	ID         string
	Label      string
	Re         *regexp.Regexp
	Allow      []*regexp.Regexp
	MinEntropy float64
	Group      int
	MaxLine    int  // scan only the first MaxLine bytes of longer lines; 0 = 64KB default
	Generic    bool // only active with secret_scan.generic: true
	// Keywords is the literal prefilter (gitleaks' "keywords"): every
	// match of Re contains at least one of these, so a line holding none
	// of them cannot match and Re never runs on it. Without it every
	// \b-anchored rule backtracks over every line of every article
	// (#178: ~30 s per doctor run on a 17k-file KB). For a (?i) rule the
	// keywords are compared against case-folded text and must be lower
	// case; otherwise they are compared byte for byte. A rule with no
	// keywords always runs. TestSecretRuleKeywords* hold the contract.
	Keywords []string

	foldKeywords bool // set in init from a leading (?i) in Re
}

// secretHit is one rule firing in one file. No secret bytes — ever.
type secretHit struct {
	RuleID string
	Label  string
	Line   int
}

// reBoundary is gitleaks' end-of-token guard; works per-line.
const reBoundary = `(?:[\x60'"\s;]|\\[nr]|$)`

// secretRules is the curated ruleset. Every rule must list Keywords:
// literals such that each of its regex's alternation branches requires
// at least one, lower case for a (?i) rule (see secretRule.Keywords).
// TestSecretRuleKeywordsWellFormed fails a rule without them, so a
// pattern with no fixed literal (a pure charset or entropy rule) does
// not fit this table as it stands. Add a sample per alternation branch
// to secretRuleBranchSamples, which fails when a branch's keyword is
// missing or misspelled.
var secretRules = []secretRule{
	{
		ID: "aws-access-key-id", Label: "AWS Access Key ID",
		Keywords: []string{"A3T", "AKIA", "ASIA", "ABIA", "ACCA"},
		Re:       regexp.MustCompile(`\b((?:A3T[A-Z0-9]|AKIA|ASIA|ABIA|ACCA)[A-Z2-7]{16})\b`),
		Allow:    []*regexp.Regexp{regexp.MustCompile(`.+EXAMPLE$`)},
	},
	{
		ID: "aws-secret-access-key", Label: "AWS Secret Access Key",
		Keywords: []string{"aws"},
		Re:       regexp.MustCompile(`(?i)\baws_?(?:secret)?_?(?:access)?_?key(?:[ \t\w.-]{0,20})['"\x60]?\s*(?:=|:|=>)\s*['"\x60]?([A-Za-z0-9/+=]{40})` + reBoundary),
	},
	{
		ID: "aws-bedrock-api-key", Label: "AWS Bedrock API Key",
		Keywords: []string{"ABSK"},
		Re:       regexp.MustCompile(`\b(ABSK[A-Za-z0-9+/]{109,269}={0,2})` + reBoundary),
	},
	{
		ID: "gcp-api-key", Label: "Google API Key",
		Keywords: []string{"AIza"},
		Re:       regexp.MustCompile(`\b(AIza[\w-]{35})` + reBoundary),
	},
	{
		ID: "github-token", Label: "GitHub Token",
		Keywords: []string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_"},
		Re:       regexp.MustCompile(`\b((?:ghp|gho|ghu|ghs|ghr)_[0-9a-zA-Z]{36})\b`),
	},
	{
		ID: "github-fine-grained-pat", Label: "GitHub Fine-Grained PAT",
		Keywords: []string{"github_pat_"},
		Re:       regexp.MustCompile(`\b(github_pat_\w{82})\b`),
	},
	{
		ID: "gitlab-token", Label: "GitLab Token",
		Keywords: []string{"glpat-", "gldt-"},
		Re:       regexp.MustCompile(`\b(gl(?:pat|dt)-[0-9a-zA-Z_\-]{20,380})`),
	},
	{
		ID: "slack-bot-token", Label: "Slack Bot Token",
		Keywords: []string{"xoxb-"},
		Re:       regexp.MustCompile(`xoxb-[0-9]{10,13}-[0-9]{10,13}[a-zA-Z0-9-]*`),
	},
	{
		ID: "slack-user-token", Label: "Slack User Token",
		Keywords: []string{"xoxp-", "xoxe-"},
		Re:       regexp.MustCompile(`xox[pe](?:-[0-9]{10,13}){3}-[a-zA-Z0-9-]{28,34}`),
	},
	{
		ID: "slack-app-token", Label: "Slack App Token",
		Keywords: []string{"xapp-"},
		Re:       regexp.MustCompile(`(?i)xapp-\d-[A-Z0-9]+-\d+-[a-z0-9]+`),
	},
	{
		ID: "slack-webhook-url", Label: "Slack Webhook URL",
		Keywords: []string{"hooks.slack.com/"},
		Re:       regexp.MustCompile(`hooks\.slack\.com/(?:services|workflows|triggers)/[A-Za-z0-9+/]{43,56}`),
	},
	{
		ID: "stripe-secret-key", Label: "Stripe Secret Key",
		Keywords: []string{"_test_", "_live_", "_prod_"},
		Re:       regexp.MustCompile(`\b((?:sk|rk)_(?:test|live|prod)_[a-zA-Z0-9]{10,99})` + reBoundary),
	},
	{
		ID: "openai-api-key", Label: "OpenAI API Key",
		Keywords: []string{"T3BlbkFJ"},
		Re:       regexp.MustCompile(`\b(sk-(?:proj|svcacct|admin)-(?:[A-Za-z0-9_-]{74}|[A-Za-z0-9_-]{58})T3BlbkFJ(?:[A-Za-z0-9_-]{74}|[A-Za-z0-9_-]{58})\b|sk-[a-zA-Z0-9]{20}T3BlbkFJ[a-zA-Z0-9]{20})` + reBoundary),
	},
	{
		ID: "anthropic-api-key", Label: "Anthropic API Key",
		Keywords: []string{"sk-ant-"},
		Re:       regexp.MustCompile(`\b(sk-ant-(?:api03|admin01)-[a-zA-Z0-9_\-]{93}AA)` + reBoundary),
	},
	{
		ID: "huggingface-token", Label: "Hugging Face Token",
		Keywords: []string{"hf_"},
		Re:       regexp.MustCompile(`\b(hf_[a-zA-Z]{34})` + reBoundary),
	},
	{
		ID: "groq-api-key", Label: "Groq API Key",
		Keywords: []string{"gsk_"},
		Re:       regexp.MustCompile(`\b(gsk_[a-zA-Z0-9]{52})\b`),
	},
	{
		ID: "xai-api-key", Label: "xAI API Key",
		Keywords: []string{"xai-"},
		Re:       regexp.MustCompile(`\b(xai-[0-9a-zA-Z_]{80})\b`),
	},
	{
		ID: "perplexity-api-key", Label: "Perplexity API Key",
		Keywords: []string{"pplx-"},
		Re:       regexp.MustCompile(`\b(pplx-[a-zA-Z0-9]{48})(?:[\x60'"\s;]|\\[nr]|$|\b)`),
	},
	{
		ID: "npm-access-token", Label: "npm Access Token",
		Keywords: []string{"npm_"},
		Re:       regexp.MustCompile(`(?i)\b(npm_[a-z0-9]{36})` + reBoundary),
	},
	{
		ID: "pypi-upload-token", Label: "PyPI Upload Token",
		Keywords: []string{"pypi-AgEIcHlwaS5vcmc"},
		Re:       regexp.MustCompile(`pypi-AgEIcHlwaS5vcmc[\w-]{50,1000}`),
	},
	{
		ID: "sendgrid-api-key", Label: "SendGrid API Key",
		Keywords: []string{"SG."},
		Re:       regexp.MustCompile(`\b(SG\.[a-zA-Z0-9=_\-.]{66})` + reBoundary),
	},
	{
		ID: "twilio-api-key", Label: "Twilio API Key",
		Keywords: []string{"SK"},
		Re:       regexp.MustCompile(`\bSK[0-9a-fA-F]{32}\b`),
	},
	{
		ID: "private-key-pem", Label: "Private Key (PEM)",
		Keywords: []string{"-----begin"},
		Re:       regexp.MustCompile(`(?i)-----BEGIN[ A-Z0-9_-]{0,100}PRIVATE KEY(?: BLOCK)?-----`),
	},
	{
		ID: "jwt", Label: "JSON Web Token",
		Keywords: []string{".ey"},
		Re:       regexp.MustCompile(`\b(ey[a-zA-Z0-9]{17,}\.ey[a-zA-Z0-9/\\_-]{17,}\.(?:[a-zA-Z0-9/\\_-]{10,}={0,2})?)` + reBoundary),
	},

	// Tier 2 — contextual rules, guarded by placeholder filters and
	// (for azure) an entropy floor, mirroring gitleaks' own guards.
	{
		ID: "url-userinfo-password", Label: "Password in URL",
		Keywords: []string{"://"},
		Re:       regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]{1,15})://([^\s:/@'"\x60]{1,64}):([^\s@'"\x60]{3,})@[a-zA-Z0-9.%-]+`),
		Group:    3, MaxLine: 2048,
	},
	{
		ID: "azure-ad-client-secret", Label: "Azure AD Client Secret",
		Keywords:   []string{"Q~"},
		Re:         regexp.MustCompile(`(?:^|[\\'"\x60\s>=:(,)])([a-zA-Z0-9_~.]{3}\dQ~[a-zA-Z0-9_~.-]{31,34})(?:$|[\\'"\x60\s<),])`),
		MinEntropy: 3.0, MaxLine: 2048,
	},

	// Optional generic assignment rule (secret_scan.generic: true).
	// gitleaks needs ~400 stopwords to keep this rule sane, and a KB
	// whose articles constantly say "set api_key: in scribe.yaml" makes
	// it worse — default off.
	{
		ID: "generic-credential-assignment", Label: "Generic Credential Assignment",
		Keywords:   []string{"apikey", "api_key", "api-key", "secret", "token", "passwd", "password", "credential"},
		Re:         regexp.MustCompile(`(?i)(?:api[_-]?key|secret|token|passw(?:or)?d|credential)[\w .-]{0,20}[\s'"]{0,3}(?:=|:{1,2}=?|=>)[\s'"\x60=]{0,5}([\w.=+/-]{16,128})` + reBoundary),
		Allow:      []*regexp.Regexp{regexp.MustCompile(`^[a-zA-Z_.-]+$`)}, // no digits → never a machine secret
		MinEntropy: 3.5, MaxLine: 2048, Generic: true,
	},
}

// secretPlaceholderRes filter the CAPTURED GROUP (gitleaks
// regexTarget="secret" semantics): obvious placeholders never fire.
var secretPlaceholderRes = []*regexp.Regexp{
	regexp.MustCompile(`(?i)^(?:x{3,}|\*{3,}|\.{3,}|0{8,}|(?:your|my|sample|test|dummy|fake|example|placeholder|changeme|redacted|todo)[\w-]*)$`),
	regexp.MustCompile(`^<[^>]{1,64}>$`),                               // <your-api-key>
	regexp.MustCompile(`(?i)^(?:pass|passwd|password|pwd|pw|secret)$`), // user:pass@host in docs
	regexp.MustCompile(`^\$\{?[A-Za-z_][A-Za-z0-9_]*\}?$`),             // $API_KEY / ${API_KEY}
	regexp.MustCompile(`^\{\{[ \t]*[\w ().|]+[ \t]*\}\}$`),             // {{ template }}
}

// secretStopwords are exact known-fake values (the canonical AWS doc
// credentials git-secrets ships as built-in alloweds).
var secretStopwords = map[string]bool{
	"AKIAIOSFODNN7EXAMPLE":                     true,
	"wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY": true,
}

const defaultSecretMaxLine = 64 * 1024

// scanContentForSecrets runs the ruleset over content line-by-line.
// One hit per rule per content (dedupe like Claude Code's scanner) at
// the first offending line. The matched bytes never leave this
// function.
func scanContentForSecrets(content []byte, includeGeneric bool) []secretHit {
	return scanContentForSecretsWith(content, includeGeneric, true)
}

// scanContentForSecretsWith is scanContentForSecrets with the keyword
// prefilter switchable. Production always passes true; tests pass false
// to prove the prefilter never changes a result.
func scanContentForSecretsWith(content []byte, includeGeneric, prefilter bool) []secretHit {
	active := activeSecretRules(content, includeGeneric, prefilter)
	if active == nil {
		return nil
	}

	var hits []secretHit
	fired := map[string]bool{}
	allowMarkers := [][]byte{[]byte("scribe:allow"), []byte("gitleaks:allow")}
	var foldBuf []byte

	lineNo := 0
	for start := 0; start < len(content); {
		end := bytes.IndexByte(content[start:], '\n')
		var line []byte
		if end < 0 {
			line = content[start:]
			start = len(content)
		} else {
			line = content[start : start+end]
			start += end + 1
		}
		lineNo++
		if len(line) == 0 {
			continue
		}
		skip := false
		for _, m := range allowMarkers {
			if bytes.Contains(line, m) {
				skip = true
				break
			}
		}
		if skip {
			continue
		}
		var foldedLine []byte
		for i := range secretRules {
			r := &secretRules[i]
			if !active[i] || fired[r.ID] {
				continue
			}
			// Keywords are checked against the whole line, a superset of
			// the truncated scanLine below, so the filter can only let
			// through more than the regex would see, never less.
			if prefilter && len(r.Keywords) > 0 {
				if r.foldKeywords && foldedLine == nil {
					foldBuf = foldForKeywords(line, foldBuf)
					foldedLine = foldBuf
				}
				if !ruleKeywordsIn(r, line, foldedLine) {
					continue
				}
			}
			maxLine := r.MaxLine
			if maxLine == 0 {
				maxLine = defaultSecretMaxLine
			}
			// Truncate rather than skip: minified HTML→markdown output
			// (raw/ absorbs) routinely packs whole pages into one line,
			// and skipping it would blind every rule to that content.
			scanLine := line
			if len(scanLine) > maxLine {
				scanLine = scanLine[:maxLine]
			}
			// Every match on the line, not just the first: a minified
			// absorb packs a whole page onto one line, and an allowlisted
			// example key sitting before a real one must not shadow it.
			for _, m := range r.Re.FindAllSubmatch(scanLine, -1) {
				if secretValueAllowed(secretFromMatch(m, r.Group), r) {
					continue
				}
				fired[r.ID] = true
				hits = append(hits, secretHit{RuleID: r.ID, Label: r.Label, Line: lineNo})
				break
			}
		}
	}
	return hits
}

// activeSecretRules preselects rules per content: a rule whose
// keywords appear nowhere in the content cannot match any of its lines.
// Most articles leave no rule standing, and then no line is split or
// matched at all. nil means no rule can fire.
func activeSecretRules(content []byte, includeGeneric, prefilter bool) []bool {
	active := make([]bool, len(secretRules))
	anyActive := false
	var folded []byte
	for i := range secretRules {
		r := &secretRules[i]
		if r.Generic && !includeGeneric {
			continue
		}
		if prefilter && len(r.Keywords) > 0 {
			if r.foldKeywords && folded == nil {
				folded = foldForKeywords(content, nil)
			}
			if !ruleKeywordsIn(r, content, folded) {
				continue
			}
		}
		active[i] = true
		anyActive = true
	}
	if !anyActive {
		return nil
	}
	return active
}

// ruleKeywordsIn reports whether text holds one of r's keywords: the
// folded copy for a (?i) rule, the raw bytes otherwise.
func ruleKeywordsIn(r *secretRule, raw, folded []byte) bool {
	if r.foldKeywords {
		return containsAnyKeyword(folded, r.Keywords)
	}
	return containsAnyKeyword(raw, r.Keywords)
}

// longS is U+017F LATIN SMALL LETTER LONG S. Go's (?i) matching uses
// Unicode simple folding, under which "s" also matches "ſ" (and "k"
// matches U+212A KELVIN SIGN). bytes.ToLower maps the Kelvin sign to
// "k" but leaves "ſ" alone, so foldForKeywords maps it by hand.
var longS = []byte("\xc5\xbf")

// foldForKeywords lower-cases b for the keyword prefilter of (?i)
// rules, so a keyword is found wherever the case-insensitive regex
// could match it. ASCII input (nearly every article) is folded into
// buf without allocating; anything else goes through bytes.ToLower.
func foldForKeywords(b, buf []byte) []byte {
	buf = buf[:0]
	for _, c := range b {
		if c >= utf8.RuneSelf {
			l := bytes.ToLower(b)
			if bytes.Contains(l, longS) {
				l = bytes.ReplaceAll(l, longS, []byte("s"))
			}
			return l
		}
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		buf = append(buf, c)
	}
	return buf
}

func containsAnyKeyword(hay []byte, keywords []string) bool {
	for _, k := range keywords {
		if bytes.Contains(hay, []byte(k)) {
			return true
		}
	}
	return false
}

// init derives each rule's keyword mode from its pattern: a rule whose
// pattern starts with (?i) compares lower-cased keywords against folded
// text. TestSecretRuleKeywordsWellFormed rejects a (?i) flag anywhere
// else, so this prefix test cannot miss one.
func init() {
	for i := range secretRules {
		r := &secretRules[i]
		r.foldKeywords = strings.HasPrefix(r.Re.String(), "(?i)")
	}
}

// secretFromMatch extracts the secret submatch for filtering.
func secretFromMatch(m [][]byte, group int) []byte {
	idx := group
	if idx == 0 && len(m) > 1 && m[1] != nil {
		idx = 1
	}
	if idx < len(m) && m[idx] != nil {
		return m[idx]
	}
	return m[0]
}

// secretValueAllowed reports whether the captured value is a known
// placeholder/stopword, matches a per-rule allowlist, or fails the
// rule's entropy floor.
func secretValueAllowed(secret []byte, r *secretRule) bool {
	s := string(secret)
	if secretStopwords[s] {
		return true
	}
	for _, re := range secretPlaceholderRes {
		if re.MatchString(s) {
			return true
		}
	}
	for _, re := range r.Allow {
		if re.MatchString(s) {
			return true
		}
	}
	if r.MinEntropy > 0 && shannonEntropy(s) < r.MinEntropy {
		return true
	}
	return false
}

// maskSecretsInText redacts every credential-shaped substring in s using
// the exact same secretRules, placeholder/stopword allowlist, and entropy
// floor as scanContentForSecrets — so a value that would hold a staged
// article back from committing never resurfaces unmasked in a derived
// file that regenerates from scratch on every run and has no line of its
// own to carry a scribe:allow marker (wiki/_index.md's synopsis lines,
// built by IndexCmd.Run in index.go, are the motivating case — issue #5).
// Unlike the commit gate, this never holds anything back: every match is
// replaced in place with defaultRedaction and the call always succeeds,
// because regeneration must stay unconditional and idempotent.
//
// A scribe:allow/gitleaks:allow marker on the source line has no bearing
// here, even if its literal text ends up inside s: the marker suppresses
// the commit gate for one line in one file, not every future derivation
// of that line's text. Honoring it here would resurrect the exact
// half-state issue #5 rules out.
func maskSecretsInText(s string, includeGeneric bool) string {
	if s == "" {
		return s
	}
	b := []byte(s)
	for i := range secretRules {
		r := &secretRules[i]
		if r.Generic && !includeGeneric {
			continue
		}
		b = r.Re.ReplaceAllFunc(b, func(match []byte) []byte {
			if secretValueAllowed(secretFromMatch(r.Re.FindSubmatch(match), r.Group), r) {
				return match
			}
			return []byte(defaultRedaction)
		})
	}
	return string(b)
}

// shannonEntropy is bits-per-character entropy, gitleaks-style.
func shannonEntropy(s string) float64 {
	if s == "" {
		return 0
	}
	counts := map[rune]int{}
	total := 0
	for _, r := range s {
		counts[r]++
		total++
	}
	var e float64
	for _, c := range counts {
		p := float64(c) / float64(total)
		e -= p * math.Log2(p)
	}
	return e
}

// secretGateActive is the one predicate for whether the commit gate
// scans: team KBs are on unless secret_scan.disable, solo KBs are off
// unless secret_scan.enable. A nil config means no KB resolved — off.
func secretGateActive(cfg *ScribeConfig) bool {
	if cfg == nil || cfg.SecretScan.Disable {
		return false
	}
	return cfg.Team || cfg.SecretScan.Enable
}

// holdSecretFiles is the commit gate: scan every STAGED markdown file
// and unstage any file with a hit, with a loud (secret-free) log line
// per finding. Per-file hold, never a whole-run abort — sync runs on
// cron and one quoted token must not wedge the pipeline. Held files
// stay dirty in the working tree, so doctor keeps flagging them until
// a human resolves (rewrite the line or add `scribe:allow`). Active
// only for team KBs; secret_scan.disable: false is trust-locked, so a
// pushed config change can't switch the gate off.
//
// Returns false when a file that needed holding could not be unstaged
// (or its staged content could not be read for scanning): a detected
// or unscannable secret may still be staged, so callers must skip the
// commit — the staged changes simply roll over to the next run, same
// as the debounce path.
func holdSecretFiles(root string, cfg *ScribeConfig) bool {
	if cfg != nil && cfg.LoadErr != nil {
		// An unparseable scribe.yaml falls back to defaults — including
		// team=false, which would walk straight past the gate. Whether
		// this KB is a team KB is unknowable right now, so fail closed:
		// nothing commits until the config parses again. (E2E-proven: a
		// duplicate YAML key pushed a live credential through here.)
		logMsg("git", "SECRET GATE: scribe.yaml unparseable — cannot determine team mode, refusing to commit until it is fixed: %v", cfg.LoadErr)
		return false
	}
	if !secretGateActive(cfg) {
		return true
	}
	safe := true
	for _, rel := range stagedTextFiles(root) {
		if secretScanPathExempt(cfg, rel) {
			continue
		}
		// Scan the INDEX blob, not the worktree file: they differ after
		// a post-add edit, and a staged-then-deleted file has no
		// worktree copy at all — reading the worktree would fail open.
		data, err := gitShowBytes(root, ":"+rel)
		if err != nil {
			// Fail closed: a blob that can't be read can't be proven
			// clean. Hold it; the next run rescans.
			logMsg("git", "SECRET GATE: %s — staged content unreadable (%v), holding unscanned", rel, err)
			safe = unstageHeld(root, rel) && safe
			continue
		}
		hits := scanContentForSecrets(data, cfg.SecretScan.Generic)
		if len(hits) == 0 {
			continue
		}
		if !unstageHeld(root, rel) {
			safe = false
			continue
		}
		for _, h := range hits {
			logMsg("git", "SECRET HELD: %s:%d [%s] — file held back from commit; rewrite the line or add 'scribe:allow' if it's a placeholder", rel, h.Line, h.Label)
		}
	}
	return safe
}

// unstageHeld removes rel from the index, reporting whether the hold
// took. `git reset -q --` rather than `restore --staged`: identical on
// a normal repo, but it also works on an unborn branch (fresh KB
// before its first commit), where restore can't resolve HEAD.
func unstageHeld(root, rel string) bool {
	if _, err := runCmdErr(root, "git", "reset", "-q", "--", rel); err != nil {
		logMsg("git", "SECRET HELD: %s — unstage failed (%v), a secret may still be staged; skipping this commit", rel, err)
		return false
	}
	return true
}

// stagedMarkdown lists every staged .md file (added/copied/modified),
// repo-wide. No pathspec restriction: `scribe commit` stages with a
// DENYLIST (everything except output/), so an allowlist here would let
// staged markdown outside the known dirs commit unscanned. -z keeps
// non-ASCII paths intact (default core.quotepath C-escapes them, which
// dodges the .md suffix check), and --no-renames turns a rename+edit
// back into an A entry — rename detection reports status R, which
// --diff-filter=ACM silently drops.
func stagedTextFiles(root string) []string {
	out := runCmd(root, "git", "diff", "--cached", "--name-only", "-z", "--no-renames", "--diff-filter=ACM")
	if out == "" {
		return nil
	}
	var files []string
	for p := range strings.SplitSeq(out, "\x00") {
		if p != "" && isGateTextFile(p) {
			files = append(files, p)
		}
	}
	return files
}

// gateTextExts are the file types the commit gate scans. Markdown was
// the only one for a long time, but a queued .url entry carries the
// captured URL (tokens in query strings), a .json/.yaml sidecar carries
// config, and a .sh/.py script in scripts/ is where a key gets pasted.
var gateTextExts = map[string]bool{
	".md": true, ".txt": true, ".json": true, ".yaml": true, ".yml": true,
	".url": true, ".sh": true, ".py": true, ".toml": true, ".env": true,
}

// isGateTextFile reports whether the commit gate scans rel. Besides the
// extension set, any dotenv-style file (.env, .env.local, .env.production)
// is scanned: filepath.Ext(".env.local") is ".local", and a pasted
// credential is exactly what those files hold.
func isGateTextFile(rel string) bool {
	base := strings.ToLower(filepath.Base(rel))
	if base == ".env" || strings.HasPrefix(base, ".env.") {
		return true
	}
	return gateTextExts[filepath.Ext(base)]
}

// secretScanPathExempt applies secret_scan.allow_paths (KB-relative
// globs; same pattern semantics as sources filters).
func secretScanPathExempt(cfg *ScribeConfig, rel string) bool {
	for _, pattern := range cfg.SecretScan.AllowPaths {
		if sourcePatternMatches(pattern, rel) {
			return true
		}
	}
	return false
}

// findSecretsInKB scans markdown for doctor — committed leaks AND
// held-back files both live on disk. The primary scope is `git
// ls-files` over every tracked or untracked-unignored .md, matching
// the gate's repo-wide reach: a file the gate held OUTSIDE the content
// dirs (notes/, scripts/, log.md) must show up here, not nag from the
// gate while doctor stays green. Non-git KBs fall back to walking the
// wiki dirs + raw/.
//
// Findings come in a fixed order: git's listing, then the walks. Files
// are read in parallel (scanFilesForSecrets) but never through a
// symlink: a link can point out of the KB, and the commit gate, which
// scans the staged blob, sees a symlink's target path, never the file
// it points to.
func findSecretsInKB(root string, includeGeneric bool) []string {
	paths := secretScanPaths(root)
	return secretFindings(root, paths, scanFilesForSecrets(paths, includeGeneric))
}

// secretScanPaths lists the files findSecretsInKB scans, deduped by
// KB-relative path and in scan order. Collect first, read once: the
// three sources overlap almost entirely (every tracked article is also
// under a wiki dir), and the old record-after-read dedupe read most
// files two or three times (#178).
func secretScanPaths(root string) []string {
	var paths []string
	seen := map[string]bool{}
	add := func(path string) {
		rel := relPath(root, path)
		if seen[rel] {
			return
		}
		seen[rel] = true
		paths = append(paths, path)
	}
	if isGitRepoRoot(root) {
		// No pathspecs: list everything and filter in Go so the
		// extension/dotenv rule lives in exactly one place
		// (isGateTextFile), same as stagedTextFiles.
		lsArgs := []string{"ls-files", "-z", "--cached", "--others", "--exclude-standard"}
		if out, err := runCmdRaw(root, "git", lsArgs...); err == nil {
			for rel := range strings.SplitSeq(string(out), "\x00") {
				if rel == "" || !isGateTextFile(rel) {
					continue
				}
				add(filepath.Join(root, rel))
			}
		}
	}
	_, _ = walkMarkdownPaths(root, false, func(path string) error {
		add(path)
		return nil
	})
	rawDir := filepath.Join(root, "raw")
	_ = filepath.Walk(rawDir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || !strings.HasSuffix(path, ".md") {
			return nil //nolint:nilerr // skip unreadable, continue walk
		}
		add(path)
		return nil
	})
	return paths
}

// secretFindings renders per-file hits (indexed like paths) as doctor's
// "rel:line [label]" findings, in path order.
func secretFindings(root string, paths []string, hits [][]secretHit) []string {
	var findings []string
	for i, path := range paths {
		rel := relPath(root, path)
		for _, h := range hits[i] {
			findings = append(findings, rel+":"+strconv.Itoa(h.Line)+" ["+h.Label+"]")
		}
	}
	return findings
}

// scanFilesForSecrets reads and scans paths in parallel, returning each
// file's hits at its own index so callers keep a stable order. A file
// that cannot be read has no hits, as before.
func scanFilesForSecrets(paths []string, includeGeneric bool) [][]secretHit {
	hits := make([][]secretHit, len(paths))
	readFilesParallel(paths, func(i int, content []byte) {
		hits[i] = scanContentForSecrets(content, includeGeneric)
	})
	return hits
}
