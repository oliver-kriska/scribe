package main

// Tests for the #178 doctor speed-up: the secret scanner's keyword
// prefilter, the shared-read corpus scan, and the parallel helpers.
// Every credential-shaped fixture is assembled at runtime (see
// secrets_test.go) so no token-shaped literal sits in the repo.

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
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

// TestSecretPrefilterCaseFolding: a (?i) rule matches a keyword written
// with non-ASCII fold partners (long s, Kelvin sign) or in upper case;
// the folded keyword check must still let the line through.
func TestSecretPrefilterCaseFolding(t *testing.T) {
	r := strings.Repeat
	cases := []struct{ name, line, rule string }{
		{"long s in aws", "AW" + longSRune + "_ACCESS_KEY = " + r("Ab3/", 10) + " end", "aws-secret-access-key"},
		{"upper-case aws", "AWS_SECRET" + "_ACCESS_KEY = " + r("Ab3/", 10) + " end", "aws-secret-access-key"},
		{"kelvin in token", "to" + kelvinSign + "en = " + "x9K2mP8qL5nR" + "3vT7wY1zB6cD4", "generic-credential-assignment"},
		{"long s in secret", longSRune + "ecret = " + "x9K2mP8qL5nR" + "3vT7wY1zB6cD4", "generic-credential-assignment"},
		{"upper-case npm", "k " + "NP" + "M_" + r("AB3X", 9) + " end", "npm-access-token"},
		{"lower-case pem", "-----begin rsa " + "private key-----", "private-key-pem"},
		{"upper-case scheme", "HTTPS://admin:" + "s3cretPa55@db.internal", "url-userinfo-password"},
		{"invalid utf8 around", "\xff\xfe" + "aws_secret" + "_access_key = " + r("Ab3/", 10) + " \x80", "aws-secret-access-key"},
	}
	for _, tc := range cases {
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

	wantSecrets := findSecretsInKB(repo, false)
	wantConflicts := findConflictMarkers(repo)
	if len(wantSecrets) < 5 || len(wantConflicts) != 3 {
		t.Fatalf("fixture too weak: %d secret findings %v, %d conflict hits %v", len(wantSecrets), wantSecrets, len(wantConflicts), wantConflicts)
	}

	gotSecrets, gotConflicts := doctorCorpusScan(repo, true, false)
	if !reflect.DeepEqual(gotSecrets, wantSecrets) {
		t.Errorf("secrets:\n got %v\nwant %v", gotSecrets, wantSecrets)
	}
	if !reflect.DeepEqual(gotConflicts, wantConflicts) {
		t.Errorf("conflicts:\n got %v\nwant %v", gotConflicts, wantConflicts)
	}

	// Solo KB: no secret scan, conflicts unchanged.
	gotSecrets, gotConflicts = doctorCorpusScan(repo, false, false)
	if gotSecrets != nil {
		t.Errorf("secrets scanned while off: %v", gotSecrets)
	}
	if !reflect.DeepEqual(gotConflicts, wantConflicts) {
		t.Errorf("conflicts without secrets:\n got %v\nwant %v", gotConflicts, wantConflicts)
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
	paths := make([]string, 0, 201)
	for i := range 200 {
		p := filepath.Join(dir, "f"+strconv.Itoa(i))
		if err := os.WriteFile(p, []byte(strconv.Itoa(i)), 0o600); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, p)
	}
	paths = append(paths, filepath.Join(dir, "missing"))
	got := make([]string, len(paths))
	var calls atomic.Int64
	readFilesParallel(paths, func(i int, content []byte) {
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
