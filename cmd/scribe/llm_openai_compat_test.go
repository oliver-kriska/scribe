package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// readTodaysCostEntries reads <root>/output/costs/<today>.jsonl and
// returns the parsed rows. Used to assert ledger side effects.
func readTodaysCostEntries(t *testing.T, root string) []CostEntry {
	t.Helper()
	day := time.Now().UTC().Format("2006-01-02")
	path := filepath.Join(root, "output", "costs", day+".jsonl")
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []CostEntry
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var ce CostEntry
		if err := json.Unmarshal([]byte(line), &ce); err != nil {
			t.Fatalf("bad ledger line %q: %v", line, err)
		}
		out = append(out, ce)
	}
	return out
}

func TestOpenAICompatGenerate(t *testing.T) {
	var gotReq oaiChatRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.Error(w, "wrong path: "+r.URL.Path, http.StatusNotFound)
			return
		}
		if auth := r.Header.Get("Authorization"); auth != "Bearer sk-test" {
			http.Error(w, "bad auth: "+auth, http.StatusUnauthorized)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&gotReq)
		writeJSONT(t, w, map[string]any{
			"choices": []map[string]any{
				{"message": map[string]string{"content": "  hello world  "}, "finish_reason": "stop"},
			},
			"usage": map[string]int{"prompt_tokens": 120, "completion_tokens": 40},
		})
	}))
	defer srv.Close()

	root := t.TempDir()
	p := &openaiCompatProvider{
		providerName: "together",
		baseURL:      srv.URL + "/v1",
		apiKey:       "sk-test",
		keyEnvName:   "TOGETHER_API_KEY",
		model:        "qwen3-30b-a3b",
		root:         root,
	}
	out, err := p.Generate(context.Background(), "say hi")
	if err != nil {
		t.Fatal(err)
	}
	if out != "hello world" {
		t.Errorf("output not trimmed: %q", out)
	}
	if gotReq.Model != "qwen3-30b-a3b" {
		t.Errorf("model = %q", gotReq.Model)
	}
	if len(gotReq.Messages) != 1 || gotReq.Messages[0].Role != "user" || gotReq.Messages[0].Content != "say hi" {
		t.Errorf("messages = %+v", gotReq.Messages)
	}
	if gotReq.ResponseFormat != nil {
		t.Errorf("plain Generate must not set response_format, got %+v", gotReq.ResponseFormat)
	}
	// max_tokens must be explicit: omitting it lets the provider pick its
	// own default (Together: 2048), which truncates envelope outputs.
	if gotReq.MaxTokens != hostedMaxOutputTokens {
		t.Errorf("max_tokens = %d, want %d", gotReq.MaxTokens, hostedMaxOutputTokens)
	}

	// Ledger row: provider/model prefixed, real token counts, no USD
	// (no pricing configured).
	rows := readTodaysCostEntries(t, root)
	if len(rows) != 1 {
		t.Fatalf("want 1 ledger row, got %d", len(rows))
	}
	ce := rows[0]
	if ce.Provider != "together" || ce.Model != "together/qwen3-30b-a3b" {
		t.Errorf("ledger provider/model = %q/%q", ce.Provider, ce.Model)
	}
	if ce.InputTokens == nil || *ce.InputTokens != 120 || ce.OutputTokens == nil || *ce.OutputTokens != 40 {
		t.Errorf("token counts wrong: in=%v out=%v", ce.InputTokens, ce.OutputTokens)
	}
	if !ce.OK {
		t.Error("expected OK row")
	}
	if ce.CostUSD != nil {
		t.Errorf("no pricing → no CostUSD, got %v", *ce.CostUSD)
	}
}

func TestOpenAICompatGenerateJSONSetsResponseFormat(t *testing.T) {
	var gotReq oaiChatRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotReq)
		writeJSONT(t, w, map[string]any{
			"choices": []map[string]any{{"message": map[string]string{"content": `{"ok":true}`}}},
			"usage":   map[string]int{"prompt_tokens": 10, "completion_tokens": 5},
		})
	}))
	defer srv.Close()

	p := &openaiCompatProvider{providerName: "groq", baseURL: srv.URL + "/v1", apiKey: "k", model: "qwen3-32b"}
	out, err := p.GenerateJSON(context.Background(), "give json")
	if err != nil {
		t.Fatal(err)
	}
	if out != `{"ok":true}` {
		t.Errorf("out = %q", out)
	}
	if gotReq.ResponseFormat == nil || gotReq.ResponseFormat.Type != "json_object" {
		t.Errorf("GenerateJSON must request json_object, got %+v", gotReq.ResponseFormat)
	}
}

func TestOpenAICompatResponseFormatRetry(t *testing.T) {
	var calls int
	var sawResponseFormat []bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var req oaiChatRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		sawResponseFormat = append(sawResponseFormat, req.ResponseFormat != nil)
		if req.ResponseFormat != nil {
			w.WriteHeader(http.StatusBadRequest)
			writeJSONT(t, w, map[string]any{
				"error": map[string]string{"message": "response_format is not supported by this model"},
			})
			return
		}
		writeJSONT(t, w, map[string]any{
			"choices": []map[string]any{{"message": map[string]string{"content": "plain ok"}}},
			"usage":   map[string]int{"prompt_tokens": 8, "completion_tokens": 3},
		})
	}))
	defer srv.Close()

	p := &openaiCompatProvider{providerName: "huggingface", baseURL: srv.URL + "/v1", apiKey: "k", model: "some-model"}
	out, err := p.GenerateJSON(context.Background(), "json please")
	if err != nil {
		t.Fatalf("retry path should succeed, got %v", err)
	}
	if out != "plain ok" {
		t.Errorf("out = %q", out)
	}
	if calls != 2 {
		t.Errorf("expected 2 calls (json then retry), got %d", calls)
	}
	if len(sawResponseFormat) != 2 || !sawResponseFormat[0] || sawResponseFormat[1] {
		t.Errorf("expected [true,false] response_format, got %v", sawResponseFormat)
	}
}

// TestOpenAICompatGenerateJSONSchemaAccepted: the schema path sends
// response_format=json_schema (strict, carrying the schema + name) at the
// larger schema max_tokens. This is the structural guard against the
// empty-"{}" envelope (2026-07-14 MiniMax M3 regression).
func TestOpenAICompatGenerateJSONSchemaAccepted(t *testing.T) {
	var gotReq oaiChatRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotReq)
		writeJSONT(t, w, map[string]any{
			"choices": []map[string]any{{"message": map[string]string{"content": `{"actions":[{"op":"create","path":"wiki/x.md"}]}`}}},
			"usage":   map[string]int{"prompt_tokens": 10, "completion_tokens": 5},
		})
	}))
	defer srv.Close()

	p := &openaiCompatProvider{providerName: "together", baseURL: srv.URL + "/v1", apiKey: "k", model: "MiniMaxAI/MiniMax-M3"}
	_, err := p.GenerateJSONSchema(context.Background(), "go", jsonSchemaSpec{Name: "WikiActionEnvelope", Schema: map[string]any{"type": "object"}})
	if err != nil {
		t.Fatal(err)
	}
	if gotReq.ResponseFormat == nil || gotReq.ResponseFormat.Type != "json_schema" {
		t.Fatalf("want response_format=json_schema, got %+v", gotReq.ResponseFormat)
	}
	js := gotReq.ResponseFormat.JSONSchema
	if js == nil || !js.Strict || js.Name != "WikiActionEnvelope" || js.Schema == nil {
		t.Errorf("json_schema payload wrong: %+v", js)
	}
	if gotReq.MaxTokens != hostedSchemaMaxOutputTokens {
		t.Errorf("schema path max_tokens = %d, want %d", gotReq.MaxTokens, hostedSchemaMaxOutputTokens)
	}
}

// TestOpenAICompatGenerateJSONSchemaDegrades: an endpoint that rejects the
// json_schema field (400) must degrade json_schema → json_object → none
// rather than erroring, so a provider lacking schema support still completes.
func TestOpenAICompatGenerateJSONSchemaDegrades(t *testing.T) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req oaiChatRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		seen = append(seen, responseFmtLabel(req.ResponseFormat))
		if req.ResponseFormat != nil {
			w.WriteHeader(http.StatusBadRequest)
			writeJSONT(t, w, map[string]any{
				"error": map[string]string{"message": "response_format json_schema is not supported by this model"},
			})
			return
		}
		writeJSONT(t, w, map[string]any{
			"choices": []map[string]any{{"message": map[string]string{"content": "plain ok"}}},
			"usage":   map[string]int{"prompt_tokens": 8, "completion_tokens": 3},
		})
	}))
	defer srv.Close()

	p := &openaiCompatProvider{providerName: "huggingface", baseURL: srv.URL + "/v1", apiKey: "k", model: "m"}
	out, err := p.GenerateJSONSchema(context.Background(), "go", jsonSchemaSpec{Name: "E", Schema: map[string]any{"type": "object"}})
	if err != nil {
		t.Fatalf("degrade path should succeed, got %v", err)
	}
	if out != "plain ok" {
		t.Errorf("out = %q", out)
	}
	if got := strings.Join(seen, ","); got != "json_schema,json_object,none" {
		t.Errorf("format cascade = %q, want json_schema,json_object,none", got)
	}
}

func TestOpenAICompatRateLimit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"rate limited"}}`))
	}))
	defer srv.Close()

	root := t.TempDir()
	p := &openaiCompatProvider{providerName: "groq", baseURL: srv.URL + "/v1", apiKey: "k", model: "qwen3-32b", root: root}
	_, err := p.Generate(context.Background(), "hi")
	if !errors.Is(err, ErrRateLimit) {
		t.Fatalf("429 should map to ErrRateLimit, got %v", err)
	}
	// Failed call still records a ledger row marked not-OK.
	rows := readTodaysCostEntries(t, root)
	if len(rows) != 1 || rows[0].OK {
		t.Errorf("expected one not-OK ledger row, got %+v", rows)
	}
}

func TestOpenAICompatMissingKeyErrorsBeforeHTTP(t *testing.T) {
	var hit bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hit = true
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	p := &openaiCompatProvider{providerName: "together", baseURL: srv.URL + "/v1", apiKey: "", keyEnvName: "TOGETHER_API_KEY", model: "qwen3-30b-a3b"}
	_, err := p.Generate(context.Background(), "hi")
	if err == nil || !strings.Contains(err.Error(), "TOGETHER_API_KEY") {
		t.Fatalf("expected clear missing-key error naming the env var, got %v", err)
	}
	if hit {
		t.Error("must not make an HTTP call without a key")
	}
}

func TestOpenAICompatClaudeAliasModelRejected(t *testing.T) {
	p := &openaiCompatProvider{providerName: "groq", baseURL: "http://example.invalid/v1", apiKey: "k", model: "haiku"}
	_, err := p.Generate(context.Background(), "hi")
	if err == nil || !strings.Contains(err.Error(), "hosted model") {
		t.Fatalf("Claude alias model should be rejected with a clear error, got %v", err)
	}
}

func TestOpenAICompatBakesCostFromPricing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSONT(t, w, map[string]any{
			"choices": []map[string]any{{"message": map[string]string{"content": "x"}}},
			"usage":   map[string]int{"prompt_tokens": 1_000_000, "completion_tokens": 500_000},
		})
	}))
	defer srv.Close()

	root := t.TempDir()
	p := &openaiCompatProvider{
		providerName: "fireworks", baseURL: srv.URL + "/v1", apiKey: "k",
		model: "qwen3-30b-a3b", root: root,
		pricing: &ModelPrice{Input: 0.90, Output: 0.90},
	}
	if _, err := p.Generate(context.Background(), "hi"); err != nil {
		t.Fatal(err)
	}
	rows := readTodaysCostEntries(t, root)
	if len(rows) != 1 || rows[0].CostUSD == nil {
		t.Fatalf("expected a baked CostUSD, got %+v", rows)
	}
	// 1M in * 0.90/1M + 0.5M out * 0.90/1M = 0.90 + 0.45 = 1.35
	if got := *rows[0].CostUSD; got < 1.349 || got > 1.351 {
		t.Errorf("CostUSD = %v, want ~1.35", got)
	}
}

func TestNewOpenAICompatProviderResolvesEnvKey(t *testing.T) {
	t.Setenv("TOGETHER_API_KEY", "tok-123")
	p := newOpenAICompatProvider("together", "qwen3-30b-a3b", "")
	if p.apiKey != "tok-123" {
		t.Errorf("apiKey = %q, want tok-123", p.apiKey)
	}
	if p.baseURL != "https://api.together.xyz/v1" {
		t.Errorf("baseURL = %q", p.baseURL)
	}
	if p.Name() != "together/qwen3-30b-a3b" {
		t.Errorf("Name = %q", p.Name())
	}
}

func TestNewOpenAICompatProviderGenericKeyFallback(t *testing.T) {
	// Specific env var unset; generic SCRIBE_LLM_API_KEY supplies the key.
	t.Setenv("GROQ_API_KEY", "")
	t.Setenv(genericAPIKeyEnv, "generic-key")
	p := newOpenAICompatProvider("groq", "qwen3-32b", "")
	if p.apiKey != "generic-key" {
		t.Errorf("apiKey = %q, want generic-key", p.apiKey)
	}
}

func TestNewOpenAICompatProviderConfigOverrides(t *testing.T) {
	root := t.TempDir()
	cfgYAML := `kb_name: test
llm:
  provider: openai-compat
  base_url: https://my-endpoint.example/v1
  api_key_env: MY_CUSTOM_KEY
  pricing:
    "openai-compat/local-model":
      input: 0.10
      output: 0.30
`
	if err := os.WriteFile(filepath.Join(root, "scribe.yaml"), []byte(cfgYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MY_CUSTOM_KEY", "custom-123")
	p := newOpenAICompatProvider("openai-compat", "local-model", root)
	if p.baseURL != "https://my-endpoint.example/v1" {
		t.Errorf("baseURL = %q", p.baseURL)
	}
	if p.apiKey != "custom-123" {
		t.Errorf("apiKey = %q", p.apiKey)
	}
	if p.pricing == nil || p.pricing.Input != 0.10 || p.pricing.Output != 0.30 {
		t.Errorf("pricing = %+v", p.pricing)
	}
}

func TestResolveHostedAPIKeyFromUserConfig(t *testing.T) {
	// Point the user-config dir at a temp dir so we don't read the real
	// ~/.config/scribe/config.yaml, and clear env so the file is consulted.
	cfgHome := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfgHome)
	t.Setenv("TOGETHER_API_KEY", "")
	t.Setenv("GROQ_API_KEY", "")
	t.Setenv(genericAPIKeyEnv, "")
	dir := filepath.Join(cfgHome, "scribe")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	ucYAML := `kb_dir: /tmp/whatever
llm_api_key: file-default-key
llm_api_keys:
  groq: groq-specific-key
`
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(ucYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	// Per-provider map wins for groq.
	if got := resolveHostedAPIKey("groq", "GROQ_API_KEY"); got != "groq-specific-key" {
		t.Errorf("groq key = %q, want groq-specific-key", got)
	}
	// A provider with no map entry falls back to the single llm_api_key.
	if got := resolveHostedAPIKey("together", "TOGETHER_API_KEY"); got != "file-default-key" {
		t.Errorf("together key = %q, want file-default-key", got)
	}
	// An env var still overrides the file.
	t.Setenv("TOGETHER_API_KEY", "env-wins")
	if got := resolveHostedAPIKey("together", "TOGETHER_API_KEY"); got != "env-wins" {
		t.Errorf("env should override file, got %q", got)
	}
	// Generic env var beats the file too.
	t.Setenv("TOGETHER_API_KEY", "")
	t.Setenv(genericAPIKeyEnv, "generic-wins")
	if got := resolveHostedAPIKey("together", "TOGETHER_API_KEY"); got != "generic-wins" {
		t.Errorf("generic env should beat file, got %q", got)
	}
}

func TestIsHostedProvider(t *testing.T) {
	for _, name := range []string{"together", "groq", "fireworks", "huggingface", "subq", "aiapi-network", "openai-compat", "TOGETHER", " groq "} {
		if !isHostedProvider(name) {
			t.Errorf("isHostedProvider(%q) = false, want true", name)
		}
	}
	for _, name := range []string{"anthropic", "ollama", "", "openai", "bogus"} {
		if isHostedProvider(name) {
			t.Errorf("isHostedProvider(%q) = true, want false", name)
		}
	}
}

func TestNewLLMProviderRoutesHosted(t *testing.T) {
	cases := map[string]string{
		"together":      "together/qwen3-30b-a3b",
		"groq":          "groq/qwen3-30b-a3b",
		"fireworks":     "fireworks/qwen3-30b-a3b",
		"huggingface":   "huggingface/qwen3-30b-a3b",
		"aiapi-network": "aiapi-network/qwen3-30b-a3b",
		"openai-compat": "openai-compat/qwen3-30b-a3b",
	}
	for provider, want := range cases {
		got := newLLMProvider(provider, "qwen3-30b-a3b", "", "").Name()
		if got != want {
			t.Errorf("newLLMProvider(%q).Name() = %q, want %q", provider, got, want)
		}
	}
}

func TestAIAPINetworkDefaults(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	t.Setenv(genericAPIKeyEnv, "")
	t.Setenv("TOGETHER_API_KEY", "together-key")
	t.Setenv("AIAPI_NETWORK_API_KEY", "")
	p := newOpenAICompatProvider("aiapi-network", "glm-5.3-flash", "")
	if p.baseURL != "https://api.aiapi.network/v1" {
		t.Errorf("baseURL = %q", p.baseURL)
	}
	if p.apiKey != "" {
		t.Errorf("another provider's key was used: %q", p.apiKey)
	}
	t.Setenv("AIAPI_NETWORK_API_KEY", "own-key")
	if got := newOpenAICompatProvider("aiapi-network", "glm-5.3-flash", "").apiKey; got != "own-key" {
		t.Errorf("apiKey = %q, want own-key", got)
	}
}

// A retired or non-serverless model is a config problem, not a per-item
// failure: the error wraps ErrModelUnavailable so loops can stop on it.
func TestOpenAICompatModelUnavailable(t *testing.T) {
	cases := []struct {
		name string
		body map[string]any
		want bool
	}{
		{"together non-serverless", map[string]any{"error": map[string]string{"message": "Unable to access non-serverless model Qwen/X. Please visit ...", "code": "model_not_available"}}, true},
		{"endpoint not configured", map[string]any{"error": map[string]string{"message": "endpoint_not_configured", "code": ""}}, true},
		{"other 400", map[string]any{"error": map[string]string{"message": "max_tokens too large"}}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusBadRequest)
				writeJSONT(t, w, tc.body)
			}))
			defer srv.Close()
			p := &openaiCompatProvider{providerName: "together", baseURL: srv.URL + "/v1", apiKey: "k", model: "m"}
			_, err := p.Generate(context.Background(), "hi")
			if err == nil || errors.Is(err, ErrModelUnavailable) != tc.want {
				t.Fatalf("err=%v, want ErrModelUnavailable=%v", err, tc.want)
			}
		})
	}
}

// A model with a fixed sampler (SubQ Savant) 400s on temperature != 1. The
// request is resent once without the field and keeps its response_format.
func TestOpenAICompatDropsRejectedTemperature(t *testing.T) {
	type seenReq struct {
		temp bool
		rf   string
	}
	var seen []seenReq
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var raw map[string]any
		_ = json.NewDecoder(r.Body).Decode(&raw)
		_, hasTemp := raw["temperature"]
		rf := "none"
		if f, ok := raw["response_format"].(map[string]any); ok {
			rf, _ = f["type"].(string)
		}
		seen = append(seen, seenReq{hasTemp, rf})
		if hasTemp {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Unsupported value: 'temperature' must be 1.","type":"invalid_request_error","code":"unsupported_value","param":"temperature"}}`))
			return
		}
		writeJSONT(t, w, map[string]any{
			"choices": []map[string]any{{"message": map[string]string{"content": "{\"ok\":true}"}}},
			"usage":   map[string]int{"prompt_tokens": 8, "completion_tokens": 3},
		})
	}))
	defer srv.Close()

	p := &openaiCompatProvider{providerName: "subq", baseURL: srv.URL + "/v1", apiKey: "k", model: "subq-savant-1.4"}
	out, err := p.GenerateJSONSchema(context.Background(), "go", jsonSchemaSpec{Name: "E", Schema: map[string]any{"type": "object"}})
	if err != nil {
		t.Fatalf("want success after dropping temperature, got %v", err)
	}
	if out != `{"ok":true}` {
		t.Errorf("out = %q", out)
	}
	want := []seenReq{{true, "json_schema"}, {false, "json_schema"}}
	if len(seen) != len(want) || seen[0] != want[0] || seen[1] != want[1] {
		t.Errorf("requests = %+v, want %+v", seen, want)
	}

	// The rejection is remembered: the next call omits temperature up front.
	seen = nil
	if _, err := p.GenerateJSONSchema(context.Background(), "again", jsonSchemaSpec{Name: "E", Schema: map[string]any{"type": "object"}}); err != nil {
		t.Fatalf("second call: %v", err)
	}
	if len(seen) != 1 || seen[0].temp {
		t.Errorf("second call requests = %+v, want one without temperature", seen)
	}
}

// A format rejection that happens to mention temperature, or a gateway that
// echoes the request body, must not drop the field.
func TestRejectsTemperatureIsNarrow(t *testing.T) {
	mk := func(msg, param string) oaiChatResponse {
		var r oaiChatResponse
		r.Error = &struct {
			Message string `json:"message"`
			Type    string `json:"type"`
			Code    string `json:"code"`
			Param   string `json:"param"`
		}{Message: msg, Param: param}
		return r
	}
	cases := []struct {
		name string
		resp oaiChatResponse
		body string
		want bool
	}{
		{"param", mk("Unsupported value", "temperature"), "", true},
		{"message", mk("temperature must be 1", ""), "", true},
		{"format error naming temperature", mk("response_format json_schema cannot be combined with temperature", ""), "", false},
		{"echoed request", mk("prompt too long", ""), `{"temperature":0.3}`, false},
		{"unparsed body", oaiChatResponse{}, `<html>temperature</html>`, false},
	}
	for _, c := range cases {
		if got := rejectsTemperature(c.resp, c.body); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

// A 400 that is not about temperature must not trigger the resend.
func TestOpenAICompatKeepsTemperatureOnOtherErrors(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"prompt too long","code":"context_length_exceeded"}}`))
	}))
	defer srv.Close()

	p := &openaiCompatProvider{providerName: "together", baseURL: srv.URL + "/v1", apiKey: "k", model: "m"}
	if _, err := p.Generate(context.Background(), "go"); err == nil {
		t.Fatal("want error")
	}
	if calls != 1 {
		t.Errorf("calls = %d, want 1", calls)
	}
}

func TestOpenAICompatOutOfCredit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusPaymentRequired)
		_, _ = w.Write([]byte(`{"error":{"message":"Credit limit exceeded"}}`))
	}))
	defer srv.Close()

	root := t.TempDir()
	p := &openaiCompatProvider{providerName: "together", baseURL: srv.URL + "/v1", apiKey: "k", model: "m", root: root}
	_, err := p.Generate(context.Background(), "hi")
	if !errors.Is(err, errOutOfCredit) || !errors.Is(err, ErrRateLimit) {
		t.Fatalf("402 must be errOutOfCredit wrapping ErrRateLimit, got %v", err)
	}
	if rows := readTodaysCostEntries(t, root); len(rows) != 1 || rows[0].ErrKind != "no_credit" {
		t.Errorf("want one no_credit ledger row, got %+v", rows)
	}
}

// The reasoning fields go out only when asked for: some providers reject them.
func TestOpenAICompatReasoningFields(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = nil
		_ = json.NewDecoder(r.Body).Decode(&got)
		writeJSONT(t, w, map[string]any{"choices": []map[string]any{{"message": map[string]string{"content": "ok"}}}})
	}))
	defer srv.Close()
	p := &openaiCompatProvider{providerName: "together", baseURL: srv.URL + "/v1", apiKey: "k", model: "m"}

	for _, tc := range []struct{ mode, reasoning, effort string }{
		{"", "<nil>", "<nil>"},
		{"off", "map[enabled:false]", "<nil>"},
		{"low", "<nil>", "low"},
	} {
		if _, err := p.Generate(withHostedReasoning(context.Background(), tc.mode), "hi"); err != nil {
			t.Fatal(err)
		}
		if r, e := fmt.Sprint(got["reasoning"]), fmt.Sprint(got["reasoning_effort"]); r != tc.reasoning || e != tc.effort {
			t.Errorf("mode %q sent reasoning=%s reasoning_effort=%s", tc.mode, r, e)
		}
	}
}

// A raised cap goes out as asked. An endpoint that rejects it gets the
// ordinary schema cap once, with the response_format kept.
func TestOpenAICompatRaisedMaxTokensFallsBack(t *testing.T) {
	for _, tc := range []struct {
		name, reject string
		want         []int
	}{
		{"accepted", "", []int{32768}},
		{"over the output limit", "max_tokens must be less than or equal to 16384", []int{32768, 16384}},
		{"over the context window", "This model's maximum context length is 32768 tokens", []int{32768, 16384}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var seen []int
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req oaiChatRequest
				_ = json.NewDecoder(r.Body).Decode(&req)
				seen = append(seen, req.MaxTokens)
				if responseFmtLabel(req.ResponseFormat) != "json_schema" {
					t.Errorf("response_format = %s, want json_schema", responseFmtLabel(req.ResponseFormat))
				}
				if tc.reject != "" && req.MaxTokens > 16384 {
					w.WriteHeader(http.StatusBadRequest)
					writeJSONT(t, w, map[string]any{"error": map[string]string{"message": tc.reject}})
					return
				}
				writeJSONT(t, w, map[string]any{"choices": []map[string]any{{"message": map[string]string{"content": "{}"}}}})
			}))
			defer srv.Close()
			p := &openaiCompatProvider{providerName: "groq", baseURL: srv.URL + "/v1", apiKey: "k", model: "m"}
			ctx := withHostedMaxTokens(context.Background(), hostedReasoningMaxOutputTokens)
			if _, err := p.GenerateJSONSchema(ctx, "go", jsonSchemaSpec{Name: "E", Schema: map[string]any{"type": "object"}}); err != nil {
				t.Fatal(err)
			}
			if fmt.Sprint(seen) != fmt.Sprint(tc.want) {
				t.Errorf("max_tokens sent = %v, want %v", seen, tc.want)
			}
		})
	}
}
