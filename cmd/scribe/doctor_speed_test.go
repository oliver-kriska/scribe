package main

// Tests for the #178 doctor speed-up: the secret scanner's keyword
// prefilter, the shared-read corpus scan, and the parallel helpers.
// Every credential-shaped fixture is assembled at runtime (see
// secrets_test.go) so no token-shaped literal sits in the repo.

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode"
)

// Non-ASCII runes that Go's (?i) folding matches to ASCII letters:
// U+212A KELVIN SIGN folds with "k", U+017F LONG S with "s".
const (
	kelvinSign = "\xe2\x84\xaa"
	longSRune  = "\xc5\xbf"
)

// secretRuleSamples is one line per rule that the rule must flag.
func secretRuleSamples() map[string]string {
	r := strings.Repeat
	return map[string]string{
		"aws-access-key-id":             "id " + fakeAWSKey() + " end",
		"aws-secret-access-key":         "aws_secret" + "_access_key = " + r("Ab3/", 10) + " end",
		"aws-bedrock-api-key":           "k " + "AB" + "SK" + r("Ab3x", 28) + " end",
		"gcp-api-key":                   "k " + "AI" + "za" + r("Bc9_", 8) + "Bc9" + " end",
		"github-token":                  "t " + fakeGitHubToken() + " end",
		"github-fine-grained-pat":       "t " + "github" + "_pat_" + r("A1b2", 20) + "C3" + " end",
		"gitlab-token":                  "t " + "gl" + "pat-" + r("Ab3x", 6) + " end",
		"slack-bot-token":               "t " + "xo" + "xb-" + "1234567890-1234567890-abcDEF" + " end",
		"slack-user-token":              "t " + "xo" + "xp-" + r("1234567890-", 3) + r("Ab3x", 8) + " end",
		"slack-app-token":               "t " + "xa" + "pp-1-A0123BCDEF-1234567890-abcdef0123" + " end",
		"slack-webhook-url":             "u https://hooks.slack" + ".com/services/" + r("Ab3x", 11) + " end",
		"stripe-secret-key":             "k " + "sk" + "_live_" + "a1B2c3D4e5F6g7" + " end",
		"openai-api-key":                "k " + "sk-" + r("Ab3x", 5) + "T3Blb" + "kFJ" + r("Ab3x", 5) + " end",
		"anthropic-api-key":             "k " + fakeAnthropicKey() + " end",
		"huggingface-token":             "k " + "hf" + "_" + r("abCD", 8) + "ab" + " end",
		"groq-api-key":                  "k " + "gs" + "k_" + r("Ab3x", 13) + " end",
		"xai-api-key":                   "k " + "xa" + "i-" + r("Ab3x", 20) + " end",
		"perplexity-api-key":            "k " + "pp" + "lx-" + r("Ab3x", 12) + " end",
		"npm-access-token":              "k " + "np" + "m_" + r("ab3x", 9) + " end",
		"pypi-upload-token":             "k " + "pypi-AgEIcHlwaS5vcmc" + r("Ab3x", 13) + " end",
		"sendgrid-api-key":              "k " + "SG" + "." + r("Ab3x", 16) + "Ab" + " end",
		"twilio-api-key":                "k " + "SK" + r("0a1B", 8) + " end",
		"private-key-pem":               "-----BEGIN RSA " + "PRIVATE KEY-----",
		"jwt":                           "Bearer " + fakeJWT() + " end",
		"url-userinfo-password":         "conn: postgres://admin:" + "s3cretPa55@db.internal:5432/app",
		"azure-ad-client-secret":        "secret abc1" + "Q~" + "Zx9_Yw8.Vu7-Ts6~Rq5Po4Nm3Lk2Jh1G end",
		"generic-credential-assignment": fakeGenericKeyLine,
	}
}

func hitRuleIDs(hits []secretHit) []string {
	ids := make([]string, 0, len(hits))
	for _, h := range hits {
		ids = append(ids, h.RuleID)
	}
	return ids
}

// secretRuleBranchSamples is one line per alternation branch of every
// rule whose regex has branches, each paired with the rule it must
// fire. A branch whose keyword is missing from (or misspelled in) the
// rule's Keywords is filtered out before its regex runs, so its line
// stops firing and TestSecretPrefilterBranchSamples fails. Values are
// assembled at runtime so no complete token sits in the repo.
func secretRuleBranchSamples() []struct{ rule, line string } {
	r := strings.Repeat
	type sample = struct{ rule, line string }
	out := make([]sample, 0, 32)
	for _, p := range []string{"AK" + "IA", "AS" + "IA", "AB" + "IA", "AC" + "CA", "A3" + "TX"} {
		out = append(out, sample{"aws-access-key-id", "id " + p + r("QRST", 4) + " end"})
	}
	for _, p := range []string{"ghp", "gho", "ghu", "ghs", "ghr"} {
		out = append(out, sample{"github-token", "t " + p + "_" + r("a1B2", 9) + " end"})
	}
	for _, p := range []string{"pat", "dt"} {
		out = append(out, sample{"gitlab-token", "t " + "gl" + p + "-" + r("Ab3x", 6) + " end"})
	}
	for _, p := range []string{"p", "e"} {
		out = append(out, sample{"slack-user-token", "t " + "xox" + p + "-" + r("1234567890-", 3) + r("Ab3x", 8) + " end"})
	}
	for _, kind := range []string{"sk", "rk"} {
		for _, env := range []string{"test", "live", "prod"} {
			out = append(out, sample{"stripe-secret-key", "k " + kind + "_" + env + "_" + "a1B2c3D4e5F6g7" + " end"})
		}
	}
	marker := "T3Blb" + "kFJ"
	out = append(out, sample{"openai-api-key", "k " + "sk-" + r("Ab3x", 5) + marker + r("Ab3x", 5) + " end"})
	for _, scope := range []string{"proj", "svcacct", "admin"} {
		mid := r("Ab3x", 14) + "Ab" // 58 chars
		out = append(out, sample{"openai-api-key", "k " + "sk-" + scope + "-" + mid + marker + mid + " end"})
	}
	value := "x9K2mP8qL5nR" + "3vT7wY1zB6cD4"
	for _, kw := range []string{"apikey", "api_key", "api-key", "secret", "token", "passwd", "password", "credential"} {
		out = append(out, sample{"generic-credential-assignment", kw + " = " + value})
	}
	return out
}

// TestSecretPrefilterBranchSamples: every alternation branch of every
// branched rule fires with the prefilter on, and agrees with the
// unfiltered scan.
func TestSecretPrefilterBranchSamples(t *testing.T) {
	for _, s := range secretRuleBranchSamples() {
		content := []byte(s.line + "\n")
		fast := scanContentForSecretsWith(content, true, true)
		slow := scanContentForSecretsWith(content, true, false)
		if !slices.Contains(hitRuleIDs(slow), s.rule) {
			t.Errorf("fixture %q does not fire %s even unfiltered (got %v); fix the sample", s.line, s.rule, hitRuleIDs(slow))
			continue
		}
		if !reflect.DeepEqual(fast, slow) {
			t.Errorf("rule %s, line %q: prefilter dropped a branch: %v vs unfiltered %v", s.rule, s.line, hitRuleIDs(fast), hitRuleIDs(slow))
		}
	}
}

// TestSecretRuleKeywordsWellFormed holds the prefilter's contract on the
// rule table: every rule has keywords, a (?i) rule's keywords are lower
// case (they are compared against folded text), and (?i) appears only
// as the pattern's prefix, which is all init looks at.
func TestSecretRuleKeywordsWellFormed(t *testing.T) {
	for _, r := range secretRules {
		if len(r.Keywords) == 0 {
			t.Errorf("rule %s has no Keywords: its regex runs on every line of every article", r.ID)
		}
		pattern := r.Re.String()
		if i := strings.Index(pattern, "(?i)"); i > 0 {
			t.Errorf("rule %s has (?i) at offset %d; only a leading (?i) is supported by the prefilter", r.ID, i)
		}
		for _, k := range r.Keywords {
			if k == "" {
				t.Errorf("rule %s has an empty keyword", r.ID)
			}
			if r.foldKeywords && k != strings.ToLower(k) {
				t.Errorf("rule %s is case-insensitive but keyword %q is not lower case", r.ID, k)
			}
		}
	}
}

// TestSecretPrefilterSamples: each rule's sample fires that rule, with
// and without the prefilter, and both scans agree exactly.
func TestSecretPrefilterSamples(t *testing.T) {
	samples := secretRuleSamples()
	for _, r := range secretRules {
		line, ok := samples[r.ID]
		if !ok {
			t.Errorf("rule %s has no sample in secretRuleSamples", r.ID)
			continue
		}
		content := []byte(line + "\n")
		fast := scanContentForSecretsWith(content, true, true)
		slow := scanContentForSecretsWith(content, true, false)
		if !reflect.DeepEqual(fast, slow) {
			t.Errorf("rule %s: prefilter changed the result: %v vs %v", r.ID, hitRuleIDs(fast), hitRuleIDs(slow))
		}
		if !slices.Contains(hitRuleIDs(fast), r.ID) {
			t.Errorf("rule %s did not fire on its sample (got %v)", r.ID, hitRuleIDs(fast))
		}
	}
}

// secretPrefilterFoldCase is a line a case-insensitive rule matches
// only through folding, and the rule it must fire.
type secretPrefilterFoldCase struct{ name, line, rule string }

// secretPrefilterFoldCases: a (?i) rule matches a keyword written with
// non-ASCII fold partners (long s, Kelvin sign) or in another case; the
// prefilter must still let each line through.
func secretPrefilterFoldCases() []secretPrefilterFoldCase {
	r := strings.Repeat
	return []secretPrefilterFoldCase{
		{"long s in aws", "AW" + longSRune + "_ACCESS_KEY = " + r("Ab3/", 10) + " end", "aws-secret-access-key"},
		{"kelvin in aws key", "AWS_ACCESS_" + kelvinSign + "EY = " + r("Ab3/", 10) + " end", "aws-secret-access-key"},
		{"upper-case aws", "AWS_SECRET" + "_ACCESS_KEY = " + r("Ab3/", 10) + " end", "aws-secret-access-key"},
		{"kelvin in token", "to" + kelvinSign + "en = " + "x9K2mP8qL5nR" + "3vT7wY1zB6cD4", "generic-credential-assignment"},
		{"long s in secret", longSRune + "ecret = " + "x9K2mP8qL5nR" + "3vT7wY1zB6cD4", "generic-credential-assignment"},
		{"upper-case npm", "k " + "NP" + "M_" + r("AB3X", 9) + " end", "npm-access-token"},
		{"lower-case pem", "-----begin rsa " + "private key-----", "private-key-pem"},
		{"upper-case scheme", "HTTPS://admin:" + "s3cretPa55@db.internal", "url-userinfo-password"},
		{"invalid utf8 around", "\xff\xfe" + "aws_secret" + "_access_key = " + r("Ab3/", 10) + " \x80", "aws-secret-access-key"},
	}
}

// TestSecretPrefilterCaseFolding: a (?i) rule matches a keyword written
// with non-ASCII fold partners (long s, Kelvin sign) or in upper case;
// the folded keyword check must still let the line through.
func TestSecretPrefilterCaseFolding(t *testing.T) {
	for _, tc := range secretPrefilterFoldCases() {
		for _, generic := range []bool{false, true} {
			content := []byte(tc.line + "\n")
			fast := scanContentForSecretsWith(content, generic, true)
			slow := scanContentForSecretsWith(content, generic, false)
			if !reflect.DeepEqual(fast, slow) {
				t.Errorf("%s (generic=%v): prefilter changed the result: %v vs %v", tc.name, generic, hitRuleIDs(fast), hitRuleIDs(slow))
			}
			if (generic || tc.rule != "generic-credential-assignment") && !slices.Contains(hitRuleIDs(slow), tc.rule) {
				t.Errorf("%s (generic=%v): fixture does not fire %s (got %v), so it tests nothing", tc.name, generic, tc.rule, hitRuleIDs(slow))
			}
		}
	}
}

// TestSecretPrefilterExistingFixtures replays every fixture the scanner
// tests already use (secrets_test.go, the fuzz seeds, the masking
// inputs, the PEM header) through both scans, generic rule on and off.
func TestSecretPrefilterExistingFixtures(t *testing.T) {
	long := "prefix " + fakeAWSKey() + " " + strings.Repeat("x", defaultSecretMaxLine)
	urlLine := "see postgres://admin:" + "s3cretPa55@db.internal/app " + strings.Repeat("y", 4096)
	lines := []string{
		// TestScanDetectsKnownTokenShapes
		"the key was " + fakeAWSKey() + " in the env",
		"export GH_TOKEN=" + fakeGitHubToken(),
		"set it to " + fakeAnthropicKey() + " and run",
		"-----BEGIN RSA PRIVATE KEY-----",
		"Authorization: Bearer " + fakeJWT(),
		"conn: postgres://admin:" + "s3cretPa55@db.internal:5432/app",
		// TestScanIgnoresPlaceholdersAndAllows
		"use AKIAIOSFODNN7EXAMPLE in docs",
		"postgres://user:xxxx@localhost/db",
		"https://user:${DB_PASS}@host.example.com",
		"https://api:<your-token-here>@example.com",
		"real-looking " + fakeAWSKey() + " <!-- scribe:allow -->",
		"real-looking " + fakeAWSKey() + " # gitleaks:allow",
		"Set api_key in scribe.yaml before the first sync run.",
		"fixed in commit 3f2a9c81d4e7b6a05c9f1e8d2b7a4c6e9f0d3b5a",
		"Heading\n=======",
		// TestScanDedupesPerRule
		"first " + fakeAWSKey() + "\nsecond " + "AKIA" + "QRSTUVWXYZ234567",
		// TestGenericRuleIsOptIn
		fakeGenericKeyLine,
		"password = secretvaluewithoutanydigits",
		// TestMaskSecretsInText inputs not already above
		"Set up the KB in five minutes.",
		fakeAWSKey() + " and later " + "AKIA" + "QRSTUVWXYZ234567",
		// TestScanTruncatesLongLines
		long,
		urlLine,
	}
	corpus := secretScanFuzzSeeds()
	for _, l := range lines {
		corpus = append(corpus, []byte(l), []byte(l+"\n"))
	}
	corpus = append(corpus, []byte(strings.Join(lines, "\n")))
	for _, content := range corpus {
		for _, generic := range []bool{false, true} {
			fast := scanContentForSecretsWith(content, generic, true)
			slow := scanContentForSecretsWith(content, generic, false)
			if !reflect.DeepEqual(fast, slow) {
				t.Errorf("generic=%v, content %.60q: prefilter changed the result: %+v vs %+v", generic, content, fast, slow)
			}
		}
	}
}

// TestSecretPrefilterMixedContent runs both scans over multi-line
// content: every sample together, allow markers, a keyword only past a
// rule's MaxLine, and lines with keywords but no match.
func TestSecretPrefilterMixedContent(t *testing.T) {
	samples := secretRuleSamples()
	lines := make([]string, 0, 2*len(samples)+3)
	for _, line := range samples {
		lines = append(lines, line, "prose about aws, tokens, :// and SK without a value")
	}
	lines = append(lines,
		"real-looking "+fakeAWSKey()+" scribe:allow",
		strings.Repeat("y", 3000)+" postgres://admin:"+"s3cretPa55@db.internal",
		"")
	slices.Sort(lines)
	content := []byte(strings.Join(lines, "\n"))
	for _, generic := range []bool{false, true} {
		fast := scanContentForSecretsWith(content, generic, true)
		slow := scanContentForSecretsWith(content, generic, false)
		if !reflect.DeepEqual(fast, slow) {
			t.Errorf("generic=%v: prefilter changed the result:\n%+v\nvs\n%+v", generic, fast, slow)
		}
	}
}

func TestFoldForKeywords(t *testing.T) {
	cases := map[string]string{
		"Hello WORLD_1":             "hello world_1",
		"AW" + longSRune + "_KEY":   "aws_key",
		"TO" + kelvinSign + "EN":    "token",
		"\xff" + "ABC":              "\xef\xbf\xbd" + "abc",
		"caf\xc3\xa9 " + "PASSWORD": "caf\xc3\xa9 password",
	}
	for in, want := range cases {
		if got := string(foldForKeywords([]byte(in), nil)); got != want {
			t.Errorf("foldForKeywords(%q) = %q, want %q", in, got, want)
		}
	}
	// The ASCII path reuses the buffer it is given.
	buf := make([]byte, 0, 64)
	out := foldForKeywords([]byte("ABC"), buf)
	if &out[0] != &buf[:1][0] {
		t.Error("ASCII fold did not reuse the caller's buffer")
	}
}

// TestFoldForKeywordsCoversSimpleFold proves the fold is complete for
// keyword letters: every rune Go's (?i) treats as equal to an ASCII
// letter (its unicode.SimpleFold orbit) folds to that letter's lower
// case, so a keyword can never be missed where the regex would match.
func TestFoldForKeywordsCoversSimpleFold(t *testing.T) {
	for c := 'a'; c <= 'z'; c++ {
		for r := unicode.SimpleFold(c); r != c; r = unicode.SimpleFold(r) {
			if got := string(foldForKeywords([]byte(string(r)), nil)); got != string(c) {
				t.Errorf("rune %U folds with %q under (?i) but foldForKeywords gives %q", r, c, got)
			}
		}
	}
}

// TestDoctorCorpusScanMatchesSeparateScans: the shared read reports
// exactly what findSecretsInKB and findConflictMarkers report on their
// own, including the files only one of them covers.
func TestDoctorCorpusScanMatchesSeparateScans(t *testing.T) {
	repo := initTestGitRepo(t, "Doctor Tester")
	conflict := "intro\n<<<<<<< HEAD\nours\n=======\ntheirs\n>>>>>>> branch\n"
	writeKBFile(t, repo, "wiki/leaky.md", "key: "+fakeAWSKey()+"\n")
	writeKBFile(t, repo, "wiki/merged.md", conflict)
	writeKBFile(t, repo, "wiki/both.md", conflict+"token "+fakeGitHubToken()+"\n")
	writeKBFile(t, repo, "notes/scratch.md", "key: "+fakeAWSKey()+"\n")         // secrets only
	writeKBFile(t, repo, "raw/articles/pulled.md", conflict)                    // both
	writeKBFile(t, repo, "raw/articles/.hidden.md", conflict+fakeAWSKey()+"\n") // secrets only
	writeKBFile(t, repo, "raw/notes/deep.md", "key: "+fakeAWSKey()+"\n")        // secrets only
	writeKBFile(t, repo, "wiki/clean.md", "nothing here\n")
	if err := os.Symlink(filepath.Join(repo, "notes", "scratch.md"), filepath.Join(repo, "wiki", "link.md")); err != nil {
		t.Fatal(err)
	}

	// Tracked symlink outside the walked dirs: git lists it, but the
	// scan must not follow it out to the file it points at.
	outside := filepath.Join(t.TempDir(), "outside.md")
	if err := os.WriteFile(outside, []byte("key: "+fakeAWSKey()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(repo, "notes", "escape.md")); err != nil {
		t.Fatal(err)
	}

	wantSecrets := findSecretsInKB(repo, false)
	wantConflicts := findConflictMarkers(repo)
	for _, f := range wantSecrets {
		if strings.HasPrefix(f, "notes/escape.md") || strings.HasPrefix(f, "wiki/link.md") {
			t.Errorf("secret scan followed a symlink: %s", f)
		}
	}
	if len(wantSecrets) < 5 || len(wantConflicts) != 3 {
		t.Fatalf("fixture too weak: %d secret findings %v, %d conflict hits %v", len(wantSecrets), wantSecrets, len(wantConflicts), wantConflicts)
	}

	got := doctorCorpusScan(repo, true, false)
	if !reflect.DeepEqual(got.secrets, wantSecrets) {
		t.Errorf("secrets:\n got %v\nwant %v", got.secrets, wantSecrets)
	}
	if !reflect.DeepEqual(got.conflicts, wantConflicts) {
		t.Errorf("conflicts:\n got %v\nwant %v", got.conflicts, wantConflicts)
	}
	// Symlinks are skipped on purpose, not counted as unreadable.
	if got.secretsUnreadable != 0 || got.conflictsUnreadable != 0 {
		t.Errorf("unreadable = %d/%d, want 0/0 (only symlinks were skipped)", got.secretsUnreadable, got.conflictsUnreadable)
	}

	// Solo KB: no secret scan, conflicts unchanged.
	got = doctorCorpusScan(repo, false, false)
	if got.secrets != nil {
		t.Errorf("secrets scanned while off: %v", got.secrets)
	}
	if !reflect.DeepEqual(got.conflicts, wantConflicts) {
		t.Errorf("conflicts without secrets:\n got %v\nwant %v", got.conflicts, wantConflicts)
	}
}

// TestDoctorRowsReportUnreadableFiles: a file the scans cannot read
// must not leave secrets-in-articles and conflict-markers looking
// clean; a symlink skipped on purpose must not count.
func TestDoctorRowsReportUnreadableFiles(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads mode-000 files")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	root := t.TempDir()
	writeKBFile(t, root, "scribe.yaml", "team: true\n")
	writeKBFile(t, root, "wiki/ok.md", "fine\n")
	writeKBFile(t, root, "wiki/locked.md", "key: "+fakeAWSKey()+"\n")
	locked := filepath.Join(root, "wiki", "locked.md")
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o600) })
	if err := os.Symlink(filepath.Join(root, "wiki", "ok.md"), filepath.Join(root, "wiki", "link.md")); err != nil {
		t.Fatal(err)
	}
	writeKBFile(t, root, "raw/articles/real.md", "fine\n")
	if err := os.Symlink(filepath.Join(root, "wiki", "ok.md"), filepath.Join(root, "raw", "articles", "link.md")); err != nil {
		t.Fatal(err)
	}

	res := doctorCorpusScan(root, true, false)
	if res.secretsUnreadable != 1 || res.conflictsUnreadable != 1 {
		t.Fatalf("unreadable = %d/%d, want 1/1 (the mode-000 file; symlinks do not count)", res.secretsUnreadable, res.conflictsUnreadable)
	}

	rows := map[string]check{}
	for _, c := range checkState(root, loadConfig(root)) {
		rows[c.Name] = c
	}
	for _, name := range []string{"secrets-in-articles", "conflict-markers"} {
		c, ok := rows[name]
		if !ok {
			t.Errorf("%s row missing: an unreadable file must not read as clean", name)
			continue
		}
		if c.Status != statusWarn || !strings.Contains(c.Detail, "1 file(s) unreadable") {
			t.Errorf("%s = %+v, want a WARN naming 1 unreadable file", name, c)
		}
	}
}

// TestDoctorQMDCallsShareOneLookupAndNeverOverlap: doctor's freshness
// check and status block share one `collection list`, and no two qmd
// processes run at once (bun:sqlite has no busy_timeout).
func TestDoctorQMDCallsShareOneLookupAndNeverOverlap(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	root := qmdIndexKB(t)
	dir := t.TempDir()
	logFile, lockDir := filepath.Join(dir, "calls.log"), filepath.Join(dir, "running")
	script := "#!/bin/sh\n" +
		"if ! mkdir " + shellQuote(lockDir) + " 2>/dev/null; then echo OVERLAP >> " + shellQuote(logFile) + "; fi\n" +
		"echo \"$1 $2\" >> " + shellQuote(logFile) + "\n" +
		"sleep 0.1\n" +
		"case \"$1 $2\" in\n" + qmdIndexScript(root, "1h ago", "") + "\nesac\n" +
		"rmdir " + shellQuote(lockDir) + " 2>/dev/null\n"
	if err := os.WriteFile(filepath.Join(dir, "qmd"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	qmd := sync.OnceValue(func() qmdLookup { return lookupQMDCollection(root) })
	var status bytes.Buffer
	var rows []check
	var wg sync.WaitGroup
	wg.Go(func() { rows = checkQMDIndexWith(root, time.Now(), qmd()) })
	wg.Go(func() { _ = renderStatusWith(&status, root, qmd) })
	// Unrelated qmd calls from other goroutines queue behind them too.
	for range 3 {
		wg.Go(func() { _, _ = runQMD(root, "ls", "kb/output") })
	}
	wg.Wait()

	data, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	calls := strings.Split(strings.TrimSpace(string(data)), "\n")
	if slices.Contains(calls, "OVERLAP") {
		t.Errorf("two qmd processes ran at once: %v", calls)
	}
	if n := strings.Count(string(data), "collection list"); n != 1 {
		t.Errorf("collection list ran %d times, want 1 shared lookup: %v", n, calls)
	}
	if len(rows) != 1 || rows[0].Status != statusOK {
		t.Errorf("qmd index rows = %+v, want one OK row", rows)
	}
	if !strings.Contains(status.String(), "qmd collection:   kb") {
		t.Errorf("status lost the collection line:\n%s", status.String())
	}
}

// TestCheckQMDIndexSkipsGitWithoutAge: the git log behind the age check
// only runs when there is an index age to compare it with, not when qmd
// is missing, no collection matches, or the collection has no age.
func TestCheckQMDIndexSkipsGitWithoutAge(t *testing.T) {
	dir := t.TempDir()
	gitLog := filepath.Join(dir, "git.log")
	fakeGit := "#!/bin/sh\necho \"$*\" >> " + shellQuote(gitLog) + "\necho 0\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(fakeGit), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "qmd"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	root := t.TempDir()
	gitRan := func() bool {
		_, err := os.Stat(gitLog)
		return err == nil
	}
	for _, l := range []qmdLookup{
		{Err: errors.New("qmd missing")},
		{Found: false},
		{Found: true, Col: qmdCollection{Name: "kb", Files: "3"}}, // no Updated
	} {
		_ = checkQMDIndexWith(root, time.Now(), l)
		if gitRan() {
			t.Fatalf("lookup %+v ran git log without an index age to compare", l)
		}
	}
	_ = checkQMDIndexWith(root, time.Now(), qmdLookup{Found: true, Col: qmdCollection{Name: "kb", Updated: "1h ago"}})
	if !gitRan() {
		t.Error("git log did not run when the index age was known")
	}
}

// TestWalkMarkdownPathsMatchesWalk: the path-only walk lists exactly the
// files walkMarkdown reads, in the same order, for both underscore modes.
func TestWalkMarkdownPathsMatchesWalk(t *testing.T) {
	root := t.TempDir()
	for _, rel := range []string{
		"wiki/a.md", "wiki/_index.md", "wiki/.hidden.md", "wiki/notes.txt",
		"projects/p/b.md", "research/deep/c.md", "decisions/_d.md",
	} {
		writeKBFile(t, root, rel, "x\n")
	}
	if err := os.Symlink(filepath.Join(root, "wiki", "a.md"), filepath.Join(root, "wiki", "link.md")); err != nil {
		t.Fatal(err)
	}
	for _, skipUnderscored := range []bool{false, true} {
		var read, listed []string
		if err := walkMarkdown(root, skipUnderscored, func(path string, _ []byte) error {
			read = append(read, path)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := walkMarkdownPaths(root, skipUnderscored, func(path string) error {
			listed = append(listed, path)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(read, listed) {
			t.Errorf("skipUnderscored=%v: walkMarkdown read %v, walkMarkdownPaths listed %v", skipUnderscored, read, listed)
		}
		for _, p := range listed {
			if base := filepath.Base(p); base == "link.md" || base == ".hidden.md" || base == "notes.txt" {
				t.Errorf("walk listed %s", p)
			}
		}
	}
}

// TestReadFilesParallel: every readable file is handed over exactly once
// with its own content; unreadable ones are skipped.
func TestReadFilesParallel(t *testing.T) {
	dir := t.TempDir()
	paths := make([]string, 0, 202)
	for i := range 200 {
		p := filepath.Join(dir, "f"+strconv.Itoa(i))
		if err := os.WriteFile(p, []byte(strconv.Itoa(i)), 0o600); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, p)
	}
	paths = append(paths, filepath.Join(dir, "missing"))
	// A symlink is skipped, not followed: it could point out of the KB.
	link := filepath.Join(dir, "link")
	if err := os.Symlink(paths[0], link); err != nil {
		t.Fatal(err)
	}
	paths = append(paths, link)
	got := make([]string, len(paths))
	var calls atomic.Int64
	unreadable := readFilesParallel(paths, func(i int, content []byte) {
		calls.Add(1)
		got[i] = string(content)
	})
	if calls.Load() != 200 {
		t.Errorf("fn called %d times, want 200", calls.Load())
	}
	for i := range 200 {
		if got[i] != strconv.Itoa(i) {
			t.Errorf("index %d got %q", i, got[i])
		}
	}
	if got[200] != "" {
		t.Errorf("missing file produced content %q", got[200])
	}
	if got[201] != "" {
		t.Errorf("symlink was followed, produced content %q", got[201])
	}
	for i, u := range unreadable {
		if u { // a missing file and a skipped symlink are both not unreadable
			t.Errorf("unreadable[%d] = true, want false", i)
		}
	}
	readFilesParallel(nil, func(int, []byte) { t.Error("fn called for no paths") })
}

// TestConcatChecksKeepsArgumentOrder: probes run concurrently but their
// rows come back in argument order, as doctor printed them before.
func TestConcatChecksKeepsArgumentOrder(t *testing.T) {
	mk := func(names ...string) func() []check {
		return func() []check {
			out := make([]check, 0, len(names))
			for _, n := range names {
				out = append(out, check{Name: n})
			}
			return out
		}
	}
	got := concatChecks(mk("a", "b"), mk(), mk("c"), mk("d", "e"))
	names := make([]string, 0, len(got))
	for _, c := range got {
		names = append(names, c.Name)
	}
	if want := []string{"a", "b", "c", "d", "e"}; !reflect.DeepEqual(names, want) {
		t.Errorf("got %v, want %v", names, want)
	}
}

// A tracked file deleted in the working tree (still in git ls-files
// --cached until the deletion is committed) is not "unreadable": a
// healthy KB mid-edit must not warn.
func TestReadFilesParallel_MissingIsNotUnreadable(t *testing.T) {
	dir := t.TempDir()
	present := filepath.Join(dir, "a.md")
	if err := os.WriteFile(present, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := readFilesParallel([]string{present, filepath.Join(dir, "gone.md")}, func(int, []byte) {})
	if got[0] || got[1] {
		t.Errorf("unreadable = %v, want [false false]", got)
	}
}
