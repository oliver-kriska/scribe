package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// allowPrivateFetches lets a test talk to its own loopback httptest
// server through the public-only client, and restores the guard after.
func allowPrivateFetches(t *testing.T) {
	t.Helper()
	prev := fetchAllowPrivateHosts
	fetchAllowPrivateHosts = true
	t.Cleanup(func() { fetchAllowPrivateHosts = prev })
}

func TestIsNonPublicIP(t *testing.T) {
	for _, s := range []string{
		"127.0.0.1", "::1", "10.1.2.3", "172.16.0.1", "192.168.1.1", "169.254.169.254",
		"0.0.0.0", "0.1.2.3", "100.64.0.1", "198.18.0.1", "224.0.0.1", "255.255.255.255",
		"fe80::1", "fc00::1", "::ffff:127.0.0.1", "::ffff:10.0.0.1", "64:ff9b::7f00:1", "64:ff9b::a9fe:a9fe",
	} {
		if !isNonPublicIP(net.ParseIP(s)) {
			t.Errorf("%s: want non-public", s)
		}
	}
	for _, s := range []string{"1.1.1.1", "140.82.112.3", "2606:4700:4700::1111", "64:ff9b::101:101"} {
		if isNonPublicIP(net.ParseIP(s)) {
			t.Errorf("%s: want public", s)
		}
	}
}

// The connection-time check is what stops a redirect to (or a DNS
// rebind onto) a local service; a loopback server stands in for one.
func TestPublicHTTPClientRefusesLoopback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("secret"))
	}))
	defer srv.Close()

	if _, _, err := fetchPageHTML(context.Background(), srv.URL); err == nil || !strings.Contains(err.Error(), "non-public") {
		t.Fatalf("want a non-public refusal, got %v", err)
	}

	allowPrivateFetches(t)
	body, _, err := fetchPageHTML(context.Background(), srv.URL)
	if err != nil || string(body) != "secret" {
		t.Fatalf("with the test override: body=%q err=%v", body, err)
	}
}

func TestPublicHTTPClientRedirectLimits(t *testing.T) {
	allowPrivateFetches(t)
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/file":
			http.Redirect(w, r, "file:///etc/passwd", http.StatusFound)
		default:
			http.Redirect(w, r, srv.URL+"/loop", http.StatusFound)
		}
	}))
	defer srv.Close()

	if _, _, err := fetchPageHTML(context.Background(), srv.URL+"/file"); err == nil || !strings.Contains(err.Error(), "refusing redirect") {
		t.Errorf("file:// redirect: got %v", err)
	}
	if _, _, err := fetchPageHTML(context.Background(), srv.URL+"/loop"); err == nil || !strings.Contains(err.Error(), "too many redirects") {
		t.Errorf("redirect loop: got %v", err)
	}
}
