package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func writeTestUserConfig(t *testing.T, body string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	if err := os.MkdirAll(filepath.Join(dir, "scribe"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "scribe", "config.yaml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestClaudeCommandEnv(t *testing.T) {
	const tokenVar = "CLAUDE_CODE_OAUTH_TOKEN"

	t.Run("no token anywhere inherits the environment", func(t *testing.T) {
		writeTestUserConfig(t, "kb_dir: /tmp/kb\n")
		t.Setenv(tokenVar, "")
		t.Setenv("SCRIBE_CLAUDE_TOKEN", "")
		if env := claudeCommandEnv(); env != nil {
			t.Errorf("want nil (inherit), got %d vars", len(env))
		}
	})

	t.Run("user config token is passed to claude", func(t *testing.T) {
		writeTestUserConfig(t, "integration_tokens:\n  claude: from-config\n")
		t.Setenv(tokenVar, "")
		t.Setenv("SCRIBE_CLAUDE_TOKEN", "")
		if env := claudeCommandEnv(); !slices.Contains(env, tokenVar+"=from-config") {
			t.Errorf("token from user config missing from env")
		}
	})

	t.Run("SCRIBE_CLAUDE_TOKEN overrides the config", func(t *testing.T) {
		writeTestUserConfig(t, "integration_tokens:\n  claude: from-config\n")
		t.Setenv(tokenVar, "")
		t.Setenv("SCRIBE_CLAUDE_TOKEN", "from-env")
		if env := claudeCommandEnv(); !slices.Contains(env, tokenVar+"=from-env") {
			t.Errorf("SCRIBE_CLAUDE_TOKEN did not win")
		}
	})

	t.Run("a whitespace-only export does not block the config token", func(t *testing.T) {
		writeTestUserConfig(t, "integration_tokens:\n  claude: from-config\n")
		t.Setenv(tokenVar, "  \n")
		t.Setenv("SCRIBE_CLAUDE_TOKEN", "")
		env := claudeCommandEnv()
		if !slices.Contains(env, tokenVar+"=from-config") {
			t.Fatalf("config token not passed when the export is blank")
		}
		n := 0
		for _, kv := range env {
			if strings.HasPrefix(kv, tokenVar+"=") {
				n++
			}
		}
		if n != 1 {
			t.Errorf("%d %s entries in the child env, want 1", n, tokenVar)
		}
	})

	t.Run("an exported CLAUDE_CODE_OAUTH_TOKEN wins", func(t *testing.T) {
		writeTestUserConfig(t, "integration_tokens:\n  claude: from-config\n")
		t.Setenv(tokenVar, "already-set")
		if env := claudeCommandEnv(); env != nil {
			t.Errorf("want nil (inherit the exported token), got %d vars", len(env))
		}
	})
}

func TestClaudeFailureNamesTheResult(t *testing.T) {
	authEnvelope := `{"type":"result","subtype":"success","is_error":true,"result":"Failed to authenticate: OAuth session expired and could not be refreshed"}`
	env, ok := parseClaudeResult(authEnvelope)
	if !ok {
		t.Fatal("fixture envelope did not parse")
	}
	err := claudeFailure(errors.New("exit status 1"), env, ok, authEnvelope)
	first := strings.SplitN(err.Error(), "\n", 2)[0]
	if !strings.Contains(first, "OAuth session expired") {
		t.Errorf("first line %q does not name the failure", first)
	}

	multiLine, _ := parseClaudeResult(`{"type":"result","is_error":true,"result":"API Error: 400\n{\"type\":\"error\"}"}`)
	if got := claudeFailure(errors.New("exit status 1"), multiLine, true, "t").Error(); !strings.HasPrefix(got, `claude -p: exit status 1: API Error: 400 {"type":"error"}`+"\n") {
		t.Errorf("multi-line result not flattened onto the first line: %q", got)
	}

	success, _ := parseClaudeResult(`{"type":"result","is_error":false,"result":"Here is the article"}`)
	if got := claudeFailure(errors.New("exit status 1"), success, true, "t").Error(); strings.Contains(strings.SplitN(got, "\n", 2)[0], "Here is the article") {
		t.Errorf("a non-error result was reported as the failure reason: %q", got)
	}

	plain := claudeFailure(errors.New("exit status 1"), claudeResultEnvelope{}, false, "tail")
	if !strings.HasPrefix(plain.Error(), "claude -p: exit status 1\ntail") {
		t.Errorf("no-envelope error changed shape: %q", plain.Error())
	}
}

// Fake credentials, split so no scanner reads the source as a leak. The
// configured token deliberately has no known shape: only the exact-value
// scrub can catch it.
var (
	ghTokenInResult  = fakeGitHubToken()
	fakeClaudeToken  = "cfgtok-" + "Plain9Value7Without4Shape"
	fakeOAuthToken   = "sk-ant-oat01-" + "Zq7pW3nR5tY1uI9oP2aS4dF6gH8jK0lX"
	secretResultText = "Failed to authenticate: token " + fakeClaudeToken + " rejected; git push with " + ghTokenInResult + " and " + fakeOAuthToken
)

func assertNoClaudeSecrets(t *testing.T, where, s string) {
	t.Helper()
	for _, secret := range []string{ghTokenInResult, fakeClaudeToken, fakeOAuthToken} {
		if strings.Contains(s, secret) {
			t.Errorf("%s leaked %q:\n%s", where, secret, s)
		}
	}
}

func TestClaudeFailure_RedactsReasonAndTail(t *testing.T) {
	writeTestUserConfig(t, "integration_tokens:\n  claude: "+fakeClaudeToken+"\n")
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	t.Setenv("SCRIBE_CLAUDE_TOKEN", "")
	env := claudeResultEnvelope{IsError: true, Subtype: "success", Result: secretResultText}
	tail := "stderr: Authorization: Bearer " + fakeOAuthToken + "\nusing " + fakeClaudeToken

	err := claudeFailure(errors.New("exit status 1"), env, true, tail)
	assertNoClaudeSecrets(t, "claudeFailure", err.Error())
	if !strings.Contains(strings.SplitN(err.Error(), "\n", 2)[0], "Failed to authenticate") {
		t.Errorf("reason lost from the first line: %q", err.Error())
	}

	eerr := claudeEnvelopeError(env)
	assertNoClaudeSecrets(t, "claudeEnvelopeError", eerr.Error())
	if !strings.HasPrefix(eerr.Error(), "claude -p: success: Failed to authenticate") {
		t.Errorf("exit-0 error does not name the reason: %q", eerr.Error())
	}
}

// installFailingClaude puts a `claude` shim on PATH that prints an error
// envelope whose result text carries secrets, echoes one on stderr, and
// exits with the given code.
func installFailingClaude(t *testing.T, exitCode string) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\n" +
		"cat >/dev/null\n" +
		"printf '%s\\n' \"$FAKE_CLAUDE_OUT\"\n" +
		"printf 'stderr: %s\\n' \"$FAKE_CLAUDE_ERR\" >&2\n" +
		"exit \"$FAKE_CLAUDE_EXIT\"\n"
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_CLAUDE_OUT", `{"type":"result","subtype":"success","is_error":true,"result":"`+secretResultText+`"}`)
	t.Setenv("FAKE_CLAUDE_ERR", "token="+fakeClaudeToken+" "+ghTokenInResult)
	t.Setenv("FAKE_CLAUDE_EXIT", exitCode)
}

func readErrorRecords(t *testing.T, root string) string {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(root, "output", "errors", "*.jsonl"))
	var b strings.Builder
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(data)
	}
	if b.Len() == 0 {
		t.Fatal("no error record written")
	}
	return b.String()
}

// A failed claude -p, exit 1 or exit 0 with is_error, must not carry the
// configured token or any other credential in its error, its error record
// or the output string returned next to the error.
func TestClaudeCalls_FailureRedactsSecrets(t *testing.T) {
	for _, exitCode := range []string{"1", "0"} {
		run := map[string]func(root string) (string, error){
			"realRunClaude": func(root string) (string, error) {
				return realRunClaude(context.Background(), root, "prompt", "haiku", nil, 30*time.Second)
			},
			"Generate": func(root string) (string, error) {
				return (&anthropicProvider{model: "haiku", root: root}).Generate(context.Background(), "prompt")
			},
		}
		for name, call := range run {
			t.Run(name+"/exit"+exitCode, func(t *testing.T) {
				root := testKB(t, "")
				writeTestUserConfig(t, "integration_tokens:\n  claude: "+fakeClaudeToken+"\n")
				t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
				t.Setenv("SCRIBE_CLAUDE_TOKEN", "")
				installFailingClaude(t, exitCode)

				out, err := call(root)
				if err == nil {
					t.Fatal("want an error from the failing claude shim")
				}
				assertNoClaudeSecrets(t, "error", err.Error())
				assertNoClaudeSecrets(t, "output", out)
				if !strings.Contains(err.Error(), "Failed to authenticate") {
					t.Errorf("error does not name the reason: %q", err.Error())
				}
				assertNoClaudeSecrets(t, "error record", readErrorRecords(t, root))
			})
		}
	}
}
