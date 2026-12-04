package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"syscall"
	"time"
)

// nonPublicNets lists the ranges net.IP's predicates miss: "this network",
// carrier-grade NAT, IETF protocol assignments, benchmarking and the
// reserved class-E block. None of them is a public web server.
var nonPublicNets = func() []*net.IPNet {
	cidrs := []string{"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "198.18.0.0/15", "240.0.0.0/4"}
	out := make([]*net.IPNet, 0, len(cidrs))
	for _, c := range cidrs {
		_, n, err := net.ParseCIDR(c)
		if err != nil {
			panic(err)
		}
		out = append(out, n)
	}
	return out
}()

// nat64Prefix is the well-known NAT64 prefix. DNS64 networks map every
// IPv4 site into it, so the prefix itself is public; the embedded IPv4
// address is what decides.
var _, nat64Prefix, _ = net.ParseCIDR("64:ff9b::/96")

// isNonPublicIP reports whether ip is an address a fetched URL must never
// reach: loopback, private, link-local (cloud metadata lives at
// 169.254.169.254), multicast, unspecified, or one of nonPublicNets.
func isNonPublicIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	} else if nat64Prefix.Contains(ip) {
		return isNonPublicIP(ip[12:16])
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	for _, n := range nonPublicNets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// publicOnlyDialControl runs after DNS resolution, on the address the
// socket is about to connect to. refuseNonPublicURL checks a URL's host
// once, up front; this check also covers every redirect hop and a DNS
// answer that changes between the two lookups (rebinding).
func publicOnlyDialControl(_, address string, _ syscall.RawConn) error {
	if fetchAllowPrivateHosts {
		return nil
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("refusing to connect to %q: %w", address, err)
	}
	if ip := net.ParseIP(host); ip == nil || isNonPublicIP(ip) {
		return fmt.Errorf("refusing to connect to %s: non-public address", host)
	}
	return nil
}

// errTooManyRedirects stops a redirect chain at maxFetchRedirects hops.
var errTooManyRedirects = errors.New("stopped after too many redirects")

const maxFetchRedirects = 5

// newPublicHTTPClient returns a client for URLs that came from outside
// scribe (captured links, inbox queues, source_url frontmatter in a team
// KB). It connects only to public addresses, follows at most
// maxFetchRedirects redirects, and only to http/https.
//
// It ignores HTTP(S)_PROXY on purpose. Through a proxy the dial check
// would see the proxy's address instead of the target's, and a local
// proxy would be refused outright.
func newPublicHTTPClient(timeout time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second, Control: publicOnlyDialControl}
	// http.DefaultTransport's settings, minus the proxy, plus the dialer.
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return dialer.DialContext(ctx, network, addr)
		},
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxFetchRedirects {
				return errTooManyRedirects
			}
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return fmt.Errorf("refusing redirect to %s URL", req.URL.Scheme)
			}
			return nil
		},
	}
}

// stderrExcerpt trims a child process's stderr for an error message: the
// tail (where the actual error is) capped at 2 KiB, with anything that
// looks like a credential masked. Errors end up in cron logs.
func stderrExcerpt(s string) string {
	return redactSubprocessOutput(tailBytes(strings.TrimSpace(s), 2048))
}

// publicHTTPClient is the shared client for untrusted URLs.
var publicHTTPClient = newPublicHTTPClient(60 * time.Second)

// fetchUserAgent identifies scribe's in-process page fetches.
const fetchUserAgent = "Mozilla/5.0 (compatible; scribe; +https://getscribe.dev)"

// fetchPageHTML downloads rawURL through publicHTTPClient for the local
// extractors (trafilatura, defuddle), which then read the HTML on stdin.
// Before this they fetched the URL themselves and followed redirects
// unchecked, so a public link that redirected to a local service got its
// response stored in the KB. Returns the body and the final URL.
func fetchPageHTML(ctx context.Context, rawURL string) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", fetchUserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml;q=0.9,*/*;q=0.8")
	resp, err := publicHTTPClient.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := readBodyBounded(resp.Body)
	if err != nil {
		return nil, "", err
	}
	return body, resp.Request.URL.String(), nil
}
