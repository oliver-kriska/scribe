package main

import (
	"strings"
	"testing"
)

func TestUVDownloadURLsArePinned(t *testing.T) {
	if len(uvDownloadURL) != len(uvSHA256) {
		t.Fatalf("uvDownloadURL has %d targets, uvSHA256 %d", len(uvDownloadURL), len(uvSHA256))
	}
	for target, url := range uvDownloadURL {
		if _, ok := uvSHA256[target]; !ok {
			t.Errorf("%s: URL without SHA-256", target)
		}
		if !strings.HasPrefix(url, "https://github.com/astral-sh/uv/releases/download/"+uvVersion+"/uv-") {
			t.Errorf("%s: unexpected URL %q", target, url)
		}
	}
}
