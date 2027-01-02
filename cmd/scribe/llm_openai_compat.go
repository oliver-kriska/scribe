// llm_openai_compat.go — hosted OpenAI-compatible inference providers
// (Together AI, Groq, Fireworks, Hugging Face Inference, or any endpoint
// that speaks /v1/chat/completions). One implementation covers all of
// them: they differ only in base URL and which env var carries the API
// key. See issue #43 and research/2026-06-25-cloud-inference-cost-vs-local.
//
// Why this exists: the local Ollama path assumes a machine that can hold
// a quantized 12B–30B model in memory. A hosted provider removes that
// hardware floor while keeping scribe's "bring your own model" story —
// you still pin `qwen3-30b-a3b`, it just runs on someone else's GPU for
// a few dollars a month. The workload is ~89% input tokens (absorb
// re-reads large article context), which is the cheap side everywhere.
//
// Three things make this more than an HTTP client (all handled here +
// budget.go + cost_ledger.go):
//   - it's a METERED provider, so it honors the daily output-token
//     ceiling (budget.go) exactly like anthropic does — a looping pass
//     can otherwise emit millions of output tokens before anyone notices;
//   - it ships KB content to a third party, so it's strictly opt-in via
//     explicit scribe.yaml config (never the default);
//   - the cost ledger can report dollars when a per-model price is
//     configured (rates drift and vary by provider, so they live in
//     config, not a hardcoded table).
package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	neturl "net/url"
	"os"
	"strings"
	"sync"
	"time"
)

// hostedProviderDefaults is the built-in base URL + conventional API-key
// env var for a named hosted provider. openai-compat carries no defaults
// — the user supplies base_url and api_key_env (or SCRIBE_LLM_API_KEY).
type hostedProviderDefaults struct {
	baseURL string // OpenAI-compatible base, includes the /v1 segment
	keyEnv  string // env var the API key is read from by convention
}

// hostedProviderDefaultsByName registers the provider names accepted in
// scribe.yaml. Base URLs are the documented OpenAI-compatible endpoints
// as of June 2026; a user can always override with llm.base_url when a
// provider moves its endpoint. Membership in this map is also what makes
// newLLMProvider route to the hosted path instead of falling back to
// anthropic.
var hostedProviderDefaultsByName = map[string]hostedProviderDefaults{
	"together":      {baseURL: "https://api.together.xyz/v1", keyEnv: "TOGETHER_API_KEY"},
	"groq":          {baseURL: "https://api.groq.com/openai/v1", keyEnv: "GROQ_API_KEY"},
	"fireworks":     {baseURL: "https://api.fireworks.ai/inference/v1", keyEnv: "FIREWORKS_API_KEY"},
	"huggingface":   {baseURL: "https://router.huggingface.co/v1", keyEnv: "HF_TOKEN"},
	"subq":          {baseURL: "https://api.subq.ai/v1", keyEnv: "SUBQ_API_KEY"},
	"aiapi-network": {baseURL: "https://api.aiapi.network/v1", keyEnv: "AIAPI_NETWORK_API_KEY"},
	"openai-compat": {baseURL: "", keyEnv: ""},
}

// genericAPIKeyEnv is the catch-all env var read when a provider's
// specific key env var is unset. Lets a single key serve whichever
// hosted provider is configured without per-provider env juggling.
const genericAPIKeyEnv = "SCRIBE_LLM_API_KEY" // #nosec G101 -- env var name, not a credential

// isHostedProvider reports whether name is a registered OpenAI-compatible
// hosted provider. Case-insensitive; trims whitespace.
func isHostedProvider(name string) bool {
	_, ok := hostedProviderDefaultsByName[strings.ToLower(strings.TrimSpace(name))]
	return ok
}

// openaiCompatProvider implements llmProviderGenerator + jsonModeProvider
// against an OpenAI-compatible /v1/chat/completions endpoint. Safe for
// concurrent use (no mutable state after construction).
type openaiCompatProvider struct {
	providerName string // "together" | "groq" | "fireworks" | "huggingface" | "subq" | "aiapi-network" | "openai-compat"
	baseURL      string // resolved, no trailing slash, includes /v1
	apiKey       string // resolved from env at construction; "" → Generate errors clearly
	keyEnvName   string // env var the key should have come from (for the error message)
	model        string
	// root points at the KB so Generate can honor the budget ceiling and
	// append a cost-ledger row. Empty root means "don't track" — the
	// budget check and appendCostEntry both no-op on empty root.
	root string
	// pricing, when non-nil, is this model's USD-per-1M-token rate from
	// llm.pricing in scribe.yaml. Used to bake a real cost_usd into the
	// ledger so `scribe cost` reports dollars, not just tokens.
	pricing *ModelPrice
}

func (p *openaiCompatProvider) Name() string { return p.providerName + "/" + p.model }

// newOpenAICompatProvider resolves base URL, API key, and per-model
// pricing for a hosted provider from the registry + scribe.yaml + env.
// The API key is read from an env var — never from scribe.yaml — so a
// committed config can't leak a credential. A missing key or base URL is
// NOT a construction error: the provider is returned anyway and fails
// loudly on first Generate, so a misconfigured hosted route never
// silently falls back to a different (still-paid) vendor.
// requireSecureBaseURL refuses to send a bearer token in clear text: a
// hosted base_url must be https unless it points at this machine (a
// local OpenAI-compatible server such as LM Studio or vLLM).
func requireSecureBaseURL(base string) error {
	u, err := neturl.Parse(base)
	if err != nil || u.Host == "" {
		return fmt.Errorf("llm.base_url %q is not a valid URL", base)
	}
	if u.Scheme == "https" {
		return nil
	}
	host := strings.ToLower(u.Hostname())
	if host == "localhost" || host == "127.0.0.1" || host == "::1" || strings.HasSuffix(host, ".localhost") {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return nil
	}
	return fmt.Errorf("llm.base_url %q must use https (the API key travels in the Authorization header); plain http is allowed only for loopback hosts", base)
}

// hostedHTTPClient is the client for provider calls: a POST with a bearer
// token must never be replayed to another origin on a 307/308.
func hostedHTTPClient() *http.Client {
	return &http.Client{
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > 0 && (req.URL.Host != via[0].URL.Host || req.URL.Scheme != via[0].URL.Scheme) {
				return fmt.Errorf("refusing cross-origin redirect to %s://%s", req.URL.Scheme, req.URL.Host)
			}
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			return nil
		},
	}
}

// lookupModelPrice prefers the exact ledger key (provider/model, the
// `model` column in `scribe cost`) and falls back to the bare model name
// so a single entry can serve the same model across providers. nil means
// unpriced: calls on that model add no dollars to the ledger.
func lookupModelPrice(table map[string]ModelPrice, provider, model string) *ModelPrice {
	if mp, ok := table[provider+"/"+model]; ok {
		return &mp
	}
	if mp, ok := table[model]; ok {
		return &mp
	}
	return nil
}

func newOpenAICompatProvider(provider, model, kbRoot string) *openaiCompatProvider {
	name := strings.ToLower(strings.TrimSpace(provider))
	def := hostedProviderDefaultsByName[name]
	baseURL := def.baseURL
	keyEnv := def.keyEnv

	var pricing *ModelPrice
	if cfg := loadConfig(kbRoot); cfg != nil {
		if cfg.LLM.BaseURL != "" {
			baseURL = cfg.LLM.BaseURL
		}
		if cfg.LLM.APIKeyEnv != "" {
			keyEnv = cfg.LLM.APIKeyEnv
		}
		pricing = lookupModelPrice(cfg.LLM.Pricing, name, model)
	}

	return &openaiCompatProvider{
		providerName: name,
		baseURL:      strings.TrimRight(baseURL, "/"),
		apiKey:       resolveHostedAPIKey(name, keyEnv),
		keyEnvName:   keyEnv,
		model:        model,
		root:         kbRoot,
		pricing:      pricing,
	}
}

// resolveHostedAPIKey finds the API key for a hosted provider. Order:
//
//  1. the provider's specific env var (e.g. GROQ_API_KEY, or whatever
//     llm.api_key_env names) — a one-off export still wins;
//  2. the generic SCRIBE_LLM_API_KEY env var;
//  3. the per-machine user config (~/.config/scribe/config.yaml):
//     llm_api_keys[provider], then the single llm_api_key.
//
// The user-config fallback is what makes a paste-once key work for cron
// (no shell exports needed) and keeps the secret out of any KB scribe.yaml
// that could be committed to a shared repo. Returns "" when nothing is
// set; the provider's Generate then errors clearly.
func resolveHostedAPIKey(providerName, keyEnvName string) string {
	if keyEnvName != "" {
		if v := os.Getenv(keyEnvName); v != "" {
			return v
		}
	}
	if v := os.Getenv(genericAPIKeyEnv); v != "" {
		return v
	}
	uc := loadUserConfig()
	if uc.LLMAPIKeys != nil {
		if v := strings.TrimSpace(uc.LLMAPIKeys[providerName]); v != "" {
			return v
		}
	}
	return strings.TrimSpace(uc.LLMAPIKey)
}

// hostedGenOpts selects the response_format and token ceiling for one hosted
// request. The zero value is plain text at hostedMaxOutputTokens.
type hostedGenOpts struct {
	// jsonMode requests json_object (implied when schema is set).
	jsonMode bool
	// schema, when set, requests json_schema (strict) — the structural
	// guard against a valid-but-empty object. nil for json_object/plain.
	schema *oaiJSONSchema
	// maxTokens overrides hostedMaxOutputTokens when non-zero.
	maxTokens int
}

func (p *openaiCompatProvider) Generate(ctx context.Context, prompt string) (string, error) {
	return p.generate(ctx, prompt, hostedGenOpts{})
}

// GenerateJSON requests structured JSON output via response_format. The
// major hosted providers (Together/Groq/Fireworks) honor
// {"type":"json_object"}; the generate path retries once without it if
// the endpoint rejects the field, so a provider that lacks json mode
// still works (the envelope prompts enforce shape on their own).
func (p *openaiCompatProvider) GenerateJSON(ctx context.Context, prompt string) (string, error) {
	return p.generate(ctx, prompt, hostedGenOpts{jsonMode: true})
}

// GenerateJSONSchema requests JSON constrained to a strict schema — the
// structural guard against a provider emitting a valid-but-empty object (the
// empty-"{}" escape that bare json_object leaves open). doRequest degrades
// through json_object then plain text if the endpoint rejects the json_schema
// field, so a provider lacking schema support still completes the call. Uses
// the larger schema max_tokens so a full envelope article doesn't truncate.
func (p *openaiCompatProvider) GenerateJSONSchema(ctx context.Context, prompt string, schema jsonSchemaSpec) (string, error) {
	return p.generate(ctx, prompt, hostedGenOpts{
		jsonMode:  true,
		schema:    &oaiJSONSchema{Name: schema.Name, Strict: true, Schema: schema.Schema},
		maxTokens: hostedSchemaMaxOutputTokens,
	})
}

// hostedMaxOutputTokens is sent as max_tokens on every hosted request.
// The field must be explicit: when omitted, each provider applies its own
// default — Together's is 2048, which silently truncated dream's JSON
// envelope mid-document (ledger showed out=2048 exactly, dream failed with
// "no JSON envelope in provider output"; 2026-07-10). 8192 clears every
// envelope scribe emits while staying within hosted models' output limits.
const hostedMaxOutputTokens = 8192

// hostedSchemaMaxOutputTokens is the max_tokens for schema-constrained pass-2
// envelope writes (GenerateJSONSchema). A full wiki article — frontmatter,
// verbatim quotes, body — occasionally exceeds 8192 output tokens: the
// 2026-07-14 MiniMax M3 sync logged 10 finish_reason=length truncations at
// hostedMaxOutputTokens. 16384 clears them. Cost is unchanged (billed per
// actual token; only truncation-prone writes approach the ceiling). Scoped to
// the schema path so every other hosted call keeps the conservative 8192 that
// all providers accept.
const hostedSchemaMaxOutputTokens = 16384

// hostedReasoningMaxOutputTokens is the max_tokens for project extraction,
// absorb pass 1 and the dream passes. Reasoning models spend it on hidden
// reasoning before the envelope. Measured 2026-12-22: extract on
// Inkling-2-Small failed 5 of 18 calls at 16384 and none of 6 at 32768;
// whole-article pass 1 on DeepSeek-V4.1-Flash-1214-spot failed 4 of 20 at
// 8192 and none of 20 at 32768; dreams on Inkling hit 8192 in 5 of 15.
// Billing is per actual token.
const hostedReasoningMaxOutputTokens = 32768

// oaiChatRequest is the subset of the OpenAI /v1/chat/completions request
// body scribe sends. ResponseFormat is omitted unless JSON mode is on.
type oaiChatRequest struct {
	Model          string           `json:"model"`
	Messages       []oaiChatMessage `json:"messages"`
	Temperature    *float64         `json:"temperature,omitempty"`
	MaxTokens      int              `json:"max_tokens,omitempty"`
	ResponseFormat *oaiResponseFmt  `json:"response_format,omitempty"`
	// Reasoning and ReasoningEffort are sent only when a config asks for
	// them (absorb.facts_reasoning). Reasoning is Together's field; other
	// providers may reject it.
	Reasoning       *oaiReasoning `json:"reasoning,omitempty"`
	ReasoningEffort string        `json:"reasoning_effort,omitempty"`
}

type oaiReasoning struct {
	Enabled bool `json:"enabled"`
}

type oaiChatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// oaiResponseFmt is the response_format field. Type is "json_object" or
// "json_schema"; JSONSchema is set only for the latter. The json_schema path
// (strict) constrains the model to a populated schema via the endpoint's
// constrained-decoding grammar — it closes the empty-"{}" escape that bare
// json_object leaves open (2026-07-14: MiniMax M3 returned "{}" on ~20-40% of
// pass-2 calls, dropping ~1/6 of extracted entities as "envelope has no
// actions").
type oaiResponseFmt struct {
	Type       string         `json:"type"`
	JSONSchema *oaiJSONSchema `json:"json_schema,omitempty"`
}

// oaiJSONSchema is the json_schema response_format payload (OpenAI / Together
// shape). Strict enables the constrained-decoding grammar so a schema-invalid
// object (like "{}") cannot be emitted. Providers that don't support
// json_schema 400 on the field; doRequest degrades to json_object then to no
// format, so the request still completes.
type oaiJSONSchema struct {
	Name   string         `json:"name"`
	Strict bool           `json:"strict,omitempty"`
	Schema map[string]any `json:"schema"`
}

// oaiChatResponse covers the success and error shapes. Providers add
// fields over time; unknown keys are ignored. usage is the OpenAI-
// standard token accounting every one of these providers returns.
type oaiChatResponse struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage struct {
		PromptTokens     int64 `json:"prompt_tokens"`
		CompletionTokens int64 `json:"completion_tokens"`
		TotalTokens      int64 `json:"total_tokens"`
	} `json:"usage"`
	Error *struct {
		Message string `json:"message"`
		Type    string `json:"type"`
		Code    string `json:"code"`
		Param   string `json:"param"`
	} `json:"error"`
}

// generate is the shared implementation behind Generate / GenerateJSON.
// It honors the daily metered-output ceiling, writes one cost-ledger row
// (with dollars when a price is configured), and maps a 429 to
// ErrRateLimit so sync's outer loop drains cleanly — same contract as
// the anthropic provider.
func (p *openaiCompatProvider) generate(ctx context.Context, prompt string, opts hostedGenOpts) (string, error) {
	// Metered provider → honor the daily output-token ceiling. Reading
	// config per call mirrors anthropicProvider.Generate; the budget
	// check no-ops on empty root or a zero ceiling.
	if cfg := loadConfig(p.root); cfg != nil {
		if err := checkBudgets(p.root, cfg.Sync); err != nil {
			return "", err
		}
	}

	// Fail loudly before spending a network round-trip on a request that
	// can't succeed. Falling back to anthropic here would be a privacy
	// surprise (different vendor) and could spend on the wrong account.
	if p.apiKey == "" {
		envHint := p.keyEnvName
		if envHint == "" {
			envHint = genericAPIKeyEnv
		}
		return "", fmt.Errorf("%s: no API key — set %s (or %s) in the environment", p.providerName, envHint, genericAPIKeyEnv)
	}
	if p.baseURL == "" {
		return "", fmt.Errorf("%s: no base URL — set llm.base_url in scribe.yaml", p.providerName)
	}
	// A Claude alias (or empty model) routed to a hosted endpoint is
	// always a misconfiguration — the per-op default model leaked through
	// without the user pinning a real open model. A clear error here
	// beats an opaque upstream 400.
	if p.model == "" || isClaudeModelAlias(p.model) {
		return "", fmt.Errorf("%s: model %q is not a hosted model — pin an explicit open model (e.g. qwen3-30b-a3b, gemma3-12b) for this provider", p.providerName, p.model)
	}

	started := time.Now()
	op := opLabelFromContext(ctx)
	entry := CostEntry{
		Timestamp: started.UTC().Format(time.RFC3339),
		Provider:  p.providerName,
		// Prefix with the provider so `scribe cost` separates, say,
		// groq/qwen3-32b from together/qwen3-32b, and so the row key
		// matches the llm.pricing lookup.
		Model:       p.providerName + "/" + p.model,
		Op:          op,
		PromptChars: len(prompt),
	}
	defer func() {
		entry.DurationMS = time.Since(started).Milliseconds()
		appendCostEntry(p.root, entry)
	}()

	defer startHeartbeat(ctx, op)()
	out, resp, err := p.doRequest(ctx, prompt, opts)
	if err != nil {
		entry.OK = false
		switch {
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			entry.ErrKind = "timeout"
		case errors.Is(ctx.Err(), context.Canceled):
			entry.ErrKind = "canceled"
		case errors.Is(err, errOutOfCredit):
			entry.ErrKind = "no_credit"
		case errors.Is(err, ErrRateLimit):
			// A 429 maps to ErrRateLimit in doRequest but leaves ctx.Err()
			// nil — without this it was mislabeled "other", hiding the one
			// failure class a hosted-provider operator most needs to see in
			// `scribe cost --errors` (anthropic already labels it; #43).
			entry.ErrKind = "rate_limit"
		default:
			entry.ErrKind = "other"
		}
		return "", err
	}

	// Token accounting + dollars. Pointers so "absent" stays
	// distinguishable from zero in the ledger.
	if resp.Usage.PromptTokens > 0 {
		in := resp.Usage.PromptTokens
		entry.InputTokens = &in
	}
	if resp.Usage.CompletionTokens > 0 {
		o := resp.Usage.CompletionTokens
		entry.OutputTokens = &o
	}
	if p.pricing != nil {
		cost := (float64(resp.Usage.PromptTokens)*p.pricing.Input + float64(resp.Usage.CompletionTokens)*p.pricing.Output) / 1_000_000.0
		if cost > 0 {
			entry.CostUSD = &cost
		}
	}
	entry.OK = true
	return strings.TrimSpace(out), nil
}

// doRequest performs the HTTP call and returns the assistant message
// content plus the parsed response (for usage accounting). A 429 maps to
// ErrRateLimit, and a 402 to errOutOfCredit, which wraps it. The
// response_format is tried as a degrade cascade (json_schema → json_object →
// none): a tier is abandoned only on a 400 that complains about the format
// field, so a provider lacking json_schema (or json_object) still completes
// the call on a looser tier — the envelope prompts constrain shape on their
// own, making plain text an acceptable floor.
func (p *openaiCompatProvider) doRequest(ctx context.Context, prompt string, opts hostedGenOpts) (string, oaiChatResponse, error) {
	maxTok := cmp.Or(hostedMaxTokensFromContext(ctx), opts.maxTokens, hostedMaxOutputTokens)
	reqBody := oaiChatRequest{
		Model:       p.model,
		Messages:    []oaiChatMessage{{Role: "user", Content: prompt}},
		Temperature: &hostedTemperature,
		MaxTokens:   maxTok,
	}
	if _, fixed := fixedSamplerModels.Load(p.baseURL + "|" + p.model); fixed {
		reqBody.Temperature = nil
	}
	switch mode := hostedReasoningFromContext(ctx); mode {
	case "":
	case "off":
		reqBody.Reasoning = &oaiReasoning{Enabled: false}
	default:
		reqBody.ReasoningEffort = mode
	}

	// Ordered response_format tiers, tightest first. schema implies the
	// json_object fallback; plain (nil) is always the floor.
	var formats []*oaiResponseFmt
	switch {
	case opts.schema != nil:
		formats = []*oaiResponseFmt{
			{Type: "json_schema", JSONSchema: opts.schema},
			{Type: "json_object"},
			nil,
		}
	case opts.jsonMode:
		formats = []*oaiResponseFmt{{Type: "json_object"}, nil}
	default:
		formats = []*oaiResponseFmt{nil}
	}

	var (
		content string
		resp    oaiChatResponse
		status  int
		body    string
		err     error
	)
	for i, rf := range formats {
		reqBody.ResponseFormat = rf
		content, resp, status, body, err = p.postChat(ctx, reqBody)
		if err == nil && status == http.StatusBadRequest && reqBody.MaxTokens > hostedSchemaMaxOutputTokens && rejectsMaxTokens(resp) {
			// The model's output limit or context window is smaller than the
			// raised cap: use the one every schema call has always sent.
			logMsg("llm", "%s: endpoint rejected max_tokens=%d — retrying with %d", p.providerName, reqBody.MaxTokens, hostedSchemaMaxOutputTokens)
			reqBody.MaxTokens = hostedSchemaMaxOutputTokens
			content, resp, status, body, err = p.postChat(ctx, reqBody)
		}
		if err == nil && status == http.StatusBadRequest && reqBody.Temperature != nil && rejectsTemperature(resp, body) {
			// Reasoning models with a fixed sampler (SubQ Savant, OpenAI
			// o-series) 400 on any temperature but their own. Drop the field
			// for this and every later tier, and resend.
			logMsg("llm", "%s: endpoint rejected temperature=%g — retrying with the model's default", p.providerName, *reqBody.Temperature)
			reqBody.Temperature = nil
			content, resp, status, body, err = p.postChat(ctx, reqBody)
			if err == nil && status < 400 {
				// Remember it only once the resend proved the field was the
				// problem, so a misread error costs one call, not the run.
				fixedSamplerModels.Store(p.baseURL+"|"+p.model, struct{}{})
			}
		}
		if err != nil {
			return "", oaiChatResponse{}, err
		}
		// Fall through to the next (looser) tier only when the endpoint
		// rejected this format field. Any other outcome — success, a
		// non-format 400, 429, 5xx — is resolved by the checks below.
		if status == http.StatusBadRequest && rf != nil && i < len(formats)-1 && mentionsResponseFormat(resp, body) {
			logMsg("llm", "%s: endpoint rejected response_format=%s — falling back to %s", p.providerName, rf.Type, responseFmtLabel(formats[i+1]))
			continue
		}
		break
	}

	if status == http.StatusTooManyRequests {
		return "", oaiChatResponse{}, ErrRateLimit
	}
	if status == http.StatusPaymentRequired {
		// Degraded, so `scribe doctor` shows it: unlike a rate limit, this
		// does not clear until someone tops up the account.
		logPhaseDegraded("llm", "hosted credit", "%s http 402: the account is out of credit — stopping until it is topped up", p.providerName)
		return "", oaiChatResponse{}, fmt.Errorf("%s http 402: %w", p.providerName, errOutOfCredit)
	}
	if status >= 400 {
		msg := strings.TrimSpace(body)
		if resp.Error != nil && resp.Error.Message != "" {
			msg = resp.Error.Message
		}
		code := ""
		if resp.Error != nil {
			code = resp.Error.Code
		}
		if isModelUnavailable(status, code, msg) {
			return "", oaiChatResponse{}, fmt.Errorf("%s http %d: %s: %w", p.providerName, status, tailLines(msg, 5), ErrModelUnavailable)
		}
		return "", oaiChatResponse{}, fmt.Errorf("%s http %d: %s", p.providerName, status, tailLines(msg, 5))
	}
	if resp.Error != nil && resp.Error.Message != "" {
		return "", oaiChatResponse{}, fmt.Errorf("%s: %s", p.providerName, resp.Error.Message)
	}
	if len(resp.Choices) == 0 {
		return "", oaiChatResponse{}, fmt.Errorf("%s: response had no choices (body=%s)", p.providerName, tailLines(body, 3))
	}
	// finish_reason "length" means the completion hit max_tokens and the
	// tail is gone. The call still "succeeds", so without this line the
	// only symptom is a confusing downstream parse error ("no JSON
	// envelope in provider output") with no cause attached.
	if resp.Choices[0].FinishReason == "length" {
		logMsg("llm", "%s: output truncated at max_tokens=%d (finish_reason=length) — downstream envelope/JSON parses may fail", p.providerName, reqBody.MaxTokens)
	}
	return content, resp, nil
}

// errOutOfCredit is a 402 from a prepaid provider. It wraps ErrRateLimit so
// every loop stops and leaves its items pending. As an ordinary error it
// failed page by page, and an article that lost only some pages was still
// marked absorbed.
var errOutOfCredit = fmt.Errorf("provider account is out of credit: %w", ErrRateLimit)

// ErrModelUnavailable means the provider does not serve the configured
// model at all: retired, or never serverless. Every call fails the same
// way until the config changes, so loops stop on it instead of failing
// once per item (enaia-kb's absorb logged ~10k such failures a day for
// three weeks after Together retired its Qwen3-235B slug).
var ErrModelUnavailable = errors.New("model not served by provider")

func isModelUnavailable(status int, code, msg string) bool {
	if status != http.StatusBadRequest && status != http.StatusNotFound {
		return false
	}
	switch code {
	case "endpoint_not_configured", "model_not_available", "model_not_found":
		return true
	}
	m := strings.ToLower(msg)
	return strings.Contains(m, "non-serverless model") ||
		strings.Contains(m, "endpoint_not_configured") ||
		strings.Contains(m, "model_not_available")
}

// postChat marshals and sends one request, returning the decoded content,
// the parsed response, the HTTP status, the raw body (for error tails),
// and any transport/decoding error. No client-level timeout: every
// caller bounds the request via context (absorb-pass2 25m, dream 20m,
// …), matching the ollama provider's contract.
func (p *openaiCompatProvider) postChat(ctx context.Context, reqBody oaiChatRequest) (string, oaiChatResponse, int, string, error) {
	body, err := json.Marshal(reqBody)
	if err != nil {
		return "", oaiChatResponse{}, 0, "", fmt.Errorf("marshal request: %w", err)
	}
	if err := requireSecureBaseURL(p.baseURL); err != nil {
		return "", oaiChatResponse{}, 0, "", err
	}
	url := p.baseURL + "/chat/completions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return "", oaiChatResponse{}, 0, "", fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+p.apiKey)

	httpResp, err := hostedHTTPClient().Do(req)
	if err != nil {
		return "", oaiChatResponse{}, 0, "", fmt.Errorf("%s http: %w", p.providerName, err)
	}
	defer httpResp.Body.Close()

	data, err := readBodyBounded(httpResp.Body)
	if err != nil {
		return "", oaiChatResponse{}, httpResp.StatusCode, "", fmt.Errorf("read response: %w", err)
	}

	var cr oaiChatResponse
	// A non-JSON body is possible on gateway errors (HTML 502, etc.); the
	// caller surfaces the raw body tail in that case, so a decode failure
	// is not fatal here.
	_ = json.Unmarshal(data, &cr)
	content := ""
	if len(cr.Choices) > 0 {
		content = cr.Choices[0].Message.Content
	}
	return content, cr, httpResp.StatusCode, string(data), nil
}

// hostedTemperature is the sampling temperature scribe asks hosted models
// for. A model that only accepts its own fixed value gets the field omitted
// instead (see rejectsTemperature).
var hostedTemperature = 0.3

// fixedSamplerModels remembers "baseURL|model" pairs that rejected the
// temperature field, so later calls in this process omit it up front instead
// of paying a 400 per call.
var fixedSamplerModels sync.Map

// rejectsTemperature reports whether a 400 is the endpoint refusing the
// temperature field, e.g. SubQ Savant's {"code":"unsupported_value",
// "param":"temperature","message":"'temperature' must be 1."}. It reads only
// the parsed error object: the raw body can echo the request (which always
// carries "temperature"), and an error about response_format is left to the
// format cascade. An error that is not OpenAI-shaped ({"error":"..."},
// {"detail":"..."}) is not detected; such an endpoint needs
// openai-compat with a model that accepts temperature.
func rejectsTemperature(resp oaiChatResponse, _ string) bool {
	if resp.Error == nil {
		return false
	}
	if strings.EqualFold(resp.Error.Param, "temperature") {
		return true
	}
	msg := strings.ToLower(resp.Error.Message)
	return strings.Contains(msg, "temperature") && !strings.Contains(msg, "response_format") && !strings.Contains(msg, "schema")
}

// rejectsMaxTokens reports whether a 400 is about the output cap: over the
// model's output limit, or prompt plus cap over its context window.
func rejectsMaxTokens(resp oaiChatResponse) bool {
	if resp.Error == nil {
		return false
	}
	hay := strings.ToLower(resp.Error.Param + " " + resp.Error.Message)
	for _, s := range []string{"max_tokens", "max_new_tokens", "max_completion_tokens", "context length"} {
		if strings.Contains(hay, s) {
			return true
		}
	}
	return false
}

// responseFmtLabel names a response_format tier for the fallback log line.
func responseFmtLabel(rf *oaiResponseFmt) string {
	if rf == nil {
		return "none"
	}
	return rf.Type
}

// mentionsResponseFormat reports whether an error body is complaining about
// the response_format field (json_object OR json_schema), so doRequest can
// fall back to a looser tier. "schema" / "json_schema" cover a provider that
// accepts json_object but rejects strict json_schema, which then degrades to
// json_object rather than erroring the whole call.
func mentionsResponseFormat(resp oaiChatResponse, body string) bool {
	hay := strings.ToLower(body)
	if resp.Error != nil {
		hay += " " + strings.ToLower(resp.Error.Message) + " " + strings.ToLower(resp.Error.Code)
	}
	return strings.Contains(hay, "response_format") || strings.Contains(hay, "json_object") || strings.Contains(hay, "json mode") || strings.Contains(hay, "json_schema") || strings.Contains(hay, "schema")
}
