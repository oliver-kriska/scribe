package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// fetchResult is what a successful URL fetch produces.
type fetchResult struct {
	Title string
	Body  string // markdown
	Via   string // fxtwitter|trafilatura|jina
	URL   string // final URL after redirects (best effort)
}

// fetchURL routes a URL through the appropriate fetcher and returns the result.
// Cascade order (Phase 7C):
//
//	arxiv-aware tier (arxiv.org only) → FxTwitter (x/twitter only) →
//	trafilatura (local Python, ~80% of sites) → defuddle (local Node,
//	better on JS-heavy SPAs) → Jina Reader (hosted-API last resort).
//
// Local-first, hosted-API-last shape preserved across the chain. Each
// tier is optional: a missing binary or a hard fail falls through to
// the next. forced lets callers pin a specific fetcher ("fxtwitter",
// "trafilatura", "defuddle", "jina", "arxiv").
// fetchAllowPrivateHosts switches refuseNonPublicURL off. Tests that
// stand up a loopback server set it; nothing else should.
var fetchAllowPrivateHosts = false

// refuseNonPublicURL rejects a queued URL before any fetcher sees it:
// only http/https, and the host must not resolve to loopback, private,
// link-local (cloud metadata lives at 169.254.169.254) or unspecified
// addresses. It is the up-front check; the connection-time check that
// also covers redirects and DNS rebinding is publicOnlyDialControl
// (netguard.go), used by every fetch of the URL itself.
func refuseNonPublicURL(ctx context.Context, u *url.URL) error {
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("unsupported URL scheme %q (only http/https are fetched)", u.Scheme)
	}
	if fetchAllowPrivateHosts {
		return nil
	}
	host := u.Hostname()
	if host == "" {
		return errors.New("URL has no host")
	}
	if strings.EqualFold(host, "localhost") || strings.HasSuffix(strings.ToLower(host), ".localhost") {
		return fmt.Errorf("refusing to fetch %s: local address", host)
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		// Unresolvable now; the fetcher will fail on its own. Not a
		// policy decision.
		return nil //nolint:nilerr // see comment
	}
	for _, addr := range ips {
		ip := addr.IP
		if isNonPublicIP(ip) {
			return fmt.Errorf("refusing to fetch %s: resolves to a non-public address (%s)", host, ip)
		}
	}
	return nil
}

// maxHTTPBodyBytes bounds every response body scribe reads into memory
// or onto disk (article fetchers, arXiv metadata and PDFs, hosted and
// local LLM replies). Matches the Pinboard adapter's cap.
const maxHTTPBodyBytes = 64 << 20

// readBodyBounded is io.ReadAll with the same cap and the same failure:
// a body over the limit is an error, never a silently shortened article
// or a half JSON document that fails later for the wrong reason.
func readBodyBounded(r io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxHTTPBodyBytes+1))
	if err != nil {
		return data, err
	}
	if int64(len(data)) > maxHTTPBodyBytes {
		return nil, fmt.Errorf("response exceeds the %d MiB limit", maxHTTPBodyBytes>>20)
	}
	return data, nil
}

// copyBounded copies at most maxHTTPBodyBytes from src and fails when
// the source has more, so a runaway download cannot fill the disk.
func copyBounded(dst io.Writer, src io.Reader) (int64, error) {
	n, err := io.Copy(dst, io.LimitReader(src, maxHTTPBodyBytes+1))
	if err != nil {
		return n, err
	}
	if n > maxHTTPBodyBytes {
		return n, fmt.Errorf("response exceeds the %d MiB limit", maxHTTPBodyBytes>>20)
	}
	return n, nil
}

func fetchURL(ctx context.Context, rawURL, forced string) (fetchResult, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme == "" {
		return fetchResult{}, fmt.Errorf("invalid URL: %s", rawURL)
	}
	if err := refuseNonPublicURL(ctx, u); err != nil {
		return fetchResult{}, err
	}

	host := strings.ToLower(u.Hostname())
	host = strings.TrimPrefix(host, "www.")

	isTwitter := host == "x.com" || host == "twitter.com" || host == "mobile.twitter.com"

	switch forced {
	case "arxiv":
		return fetchArxiv(ctx, rawURL)
	case "fxtwitter":
		return fetchFxTwitter(ctx, rawURL)
	case "trafilatura":
		return fetchTrafilatura(ctx, rawURL)
	case "defuddle":
		return fetchDefuddle(ctx, rawURL)
	case "jina":
		return fetchJina(ctx, rawURL)
	case "", "auto":
		// fall through to auto logic
	default:
		return fetchResult{}, fmt.Errorf("unknown fetcher: %s", forced)
	}

	// arxiv tier — handles /abs, /pdf, /html forms and rewrites to the richest
	// available source (HTML → PDF+marker), enriching with arxiv API metadata.
	if isArxivURL(u) {
		res, err := fetchArxiv(ctx, rawURL)
		if err == nil {
			return res, nil
		}
		logMsg("fetch", "arxiv tier failed for %s: %v (falling back to generic tiers)", rawURL, err)
	}

	if isTwitter {
		if res, err := fetchFxTwitter(ctx, rawURL); err == nil {
			return res, nil
		}
		// Fall through if FxTwitter fails.
	}

	// Try trafilatura first — local, fast, works for most articles.
	if res, err := fetchTrafilatura(ctx, rawURL); err == nil && strings.TrimSpace(res.Body) != "" {
		return res, nil
	}

	// Defuddle picks up JS-heavy modern sites where trafilatura returns
	// empty. Optional — when not installed we skip silently and fall
	// through to Jina.
	if res, err := fetchDefuddle(ctx, rawURL); err == nil && strings.TrimSpace(res.Body) != "" {
		return res, nil
	}

	// Jina Reader fallback handles JS-heavy pages.
	return fetchJina(ctx, rawURL)
}

// --- FxTwitter ---

type fxTweetResp struct {
	Code    int `json:"code"`
	Message string
	Tweet   struct {
		ID     string `json:"id"`
		URL    string `json:"url"`
		Text   string `json:"text"`
		Author struct {
			Name       string `json:"name"`
			ScreenName string `json:"screen_name"`
		} `json:"author"`
		CreatedAt string `json:"created_at"`
	} `json:"tweet"`
}

func fetchFxTwitter(ctx context.Context, rawURL string) (fetchResult, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return fetchResult{}, err
	}
	// api.fxtwitter.com expects /{user}/status/{id} — just reuse the path.
	apiURL := "https://api.fxtwitter.com" + u.Path

	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return fetchResult{}, err
	}
	req.Header.Set("User-Agent", "scribe-ingest/1.0")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fetchResult{}, fmt.Errorf("fxtwitter request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fetchResult{}, fmt.Errorf("fxtwitter status %d", resp.StatusCode)
	}

	var data fxTweetResp
	if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
		return fetchResult{}, fmt.Errorf("fxtwitter decode: %w", err)
	}
	return fxTweetToResult(data)
}

// fxTweetToResult maps a decoded FxTwitter response to a fetchResult.
// Split out from fetchFxTwitter so the success/failure decision is
// unit-testable without an HTTP round-trip.
//
// An empty (or whitespace-only) tweet text is a FAILED fetch, not a
// success: it means the tweet was deleted, protected, media-only, or
// FxTwitter couldn't extract the text. Returning success here was the
// root cause of content-free "> \n\n— @user ..." raw articles — a few
// words of attribution boilerplate that cleared no real content but
// still got `fetched_via: fxtwitter`, so absorb burned a two-pass on
// them and `capture --refetch` re-"succeeded" forever without ever
// parking the dead link. trafilatura and jina already reject empty
// output; this brings FxTwitter in line so the URL falls through to
// the next tier and ultimately the intentional stub/park/refetch path.
func fxTweetToResult(data fxTweetResp) (fetchResult, error) {
	if data.Code != 200 || data.Tweet.ID == "" {
		return fetchResult{}, fmt.Errorf("fxtwitter: no tweet (code=%d msg=%s)", data.Code, data.Message)
	}
	if strings.TrimSpace(data.Tweet.Text) == "" {
		return fetchResult{}, fmt.Errorf("fxtwitter: empty tweet text (deleted, protected, or media-only) id=%s", data.Tweet.ID)
	}

	title := fmt.Sprintf("Tweet by %s (@%s)", data.Tweet.Author.Name, data.Tweet.Author.ScreenName)
	body := fmt.Sprintf("> %s\n\n— [@%s](%s) on %s\n\n[Original tweet](%s)\n",
		strings.ReplaceAll(data.Tweet.Text, "\n", "\n> "),
		data.Tweet.Author.ScreenName,
		"https://x.com/"+data.Tweet.Author.ScreenName,
		data.Tweet.CreatedAt,
		data.Tweet.URL,
	)

	return fetchResult{
		Title: title,
		Body:  body,
		Via:   "fxtwitter",
		URL:   data.Tweet.URL,
	}, nil
}

// --- trafilatura (local binary) ---

func fetchTrafilatura(ctx context.Context, rawURL string) (fetchResult, error) {
	if _, err := exec.LookPath("trafilatura"); err != nil {
		return fetchResult{}, errors.New("trafilatura not installed")
	}

	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	// scribe fetches the page itself (public addresses only, checked
	// redirects) and trafilatura extracts from stdin. JSON output +
	// --with-metadata gives the real <title> and author, not a guess
	// pulled from the body text.
	html, finalURL, err := fetchPageHTML(ctx, rawURL)
	if err != nil {
		return fetchResult{}, fmt.Errorf("trafilatura: fetch: %w", err)
	}
	cmd := exec.CommandContext(ctx, "trafilatura",
		"--no-comments",
		"--with-metadata",
		"--json",
	)
	cmd.Stdin = bytes.NewReader(html)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return fetchResult{}, fmt.Errorf("trafilatura: %w (stderr: %s)", err, stderrExcerpt(stderr.String()))
	}
	raw := strings.TrimSpace(string(out))
	if raw == "" {
		return fetchResult{}, fmt.Errorf("trafilatura: empty output (stderr: %s)", stderrExcerpt(stderr.String()))
	}

	var meta struct {
		Title string `json:"title"`
		Raw   string `json:"raw_text"`
		Text  string `json:"text"`
	}
	if err := json.Unmarshal([]byte(raw), &meta); err != nil {
		return fetchResult{}, fmt.Errorf("trafilatura: decode json: %w", err)
	}

	body := strings.TrimSpace(meta.Text)
	if body == "" {
		body = strings.TrimSpace(meta.Raw)
	}
	if body == "" {
		return fetchResult{}, errors.New("trafilatura: empty body")
	}

	title := strings.TrimSpace(meta.Title)
	if title == "" {
		title = firstMarkdownHeading(body)
	}

	return fetchResult{
		Title: title,
		Body:  body,
		Via:   "trafilatura",
		URL:   finalURL,
	}, nil
}

// firstMarkdownHeading returns the first '# heading' line or the first non-empty
// line (truncated). Used as a last-resort title fallback.
var h1RE = regexp.MustCompile(`(?m)^#\s+(.+)$`)

func firstMarkdownHeading(body string) string {
	if m := h1RE.FindStringSubmatch(body); len(m) == 2 {
		return strings.TrimSpace(m[1])
	}
	for line := range strings.SplitSeq(body, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			if len(line) > 100 {
				line = line[:100]
			}
			return line
		}
	}
	return "Untitled"
}

// --- Jina Reader ---

func fetchJina(ctx context.Context, rawURL string) (fetchResult, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()

	jinaURL := "https://r.jina.ai/" + rawURL
	var raw []byte
	if err := WithRetry(ctx, defaultRetryConfig(), func() error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, jinaURL, nil)
		if err != nil {
			return err
		}
		req.Header.Set("User-Agent", "scribe-ingest/1.0")
		req.Header.Set("Accept", "text/markdown")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return fmt.Errorf("jina request: %w", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("jina status %d", resp.StatusCode)
		}
		raw, err = readBodyBounded(resp.Body)
		if err != nil {
			return fmt.Errorf("jina read: %w", err)
		}
		return nil
	}); err != nil {
		return fetchResult{}, err
	}
	body := strings.TrimSpace(string(raw))
	if body == "" {
		return fetchResult{}, errors.New("jina: empty body")
	}

	// Jina's markdown header includes "Title: ..." and "URL Source: ..." lines
	// before the body — extract title and strip the preamble.
	title, body := parseJinaEnvelope(body)
	return fetchResult{
		Title: title,
		Body:  body,
		Via:   "jina",
		URL:   rawURL,
	}, nil
}

// parseJinaEnvelope extracts "Title: ..." from Jina Reader output and returns
// the remaining body with the metadata header stripped.
func parseJinaEnvelope(body string) (string, string) {
	title := "Untitled"
	lines := strings.Split(body, "\n")
	bodyStart := 0
	for i, line := range lines {
		if after, ok := strings.CutPrefix(line, "Title:"); ok {
			title = strings.TrimSpace(after)
		}
		// Metadata headers end at the first blank line.
		if line == "" {
			bodyStart = i + 1
			break
		}
	}
	rest := strings.Join(lines[bodyStart:], "\n")
	return title, strings.TrimSpace(rest)
}
