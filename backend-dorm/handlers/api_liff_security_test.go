package handlers

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestRequestClientIPTrustsCloudflareOnlyBehindConfiguredProxy(t *testing.T) {
	t.Setenv("TRUST_CLOUDFLARE_PROXY", "true")
	proxiedLoopback := httptest.NewRequest(http.MethodPost, "/api/liff/verify-tenant", nil)
	proxiedLoopback.RemoteAddr = "127.0.0.1:1234"
	proxiedLoopback.Header.Set("CF-Connecting-IP", "203.0.113.8")
	if got := requestClientIP(proxiedLoopback); got != "203.0.113.8" {
		t.Fatalf("proxied loopback IP with TRUST_CLOUDFLARE_PROXY=true = %q, want 203.0.113.8", got)
	}

	proxiedPrivate := httptest.NewRequest(http.MethodPost, "/api/liff/verify-tenant", nil)
	proxiedPrivate.RemoteAddr = "10.0.0.5:1234"
	proxiedPrivate.Header.Set("CF-Connecting-IP", "203.0.113.10")
	if got := requestClientIP(proxiedPrivate); got != "203.0.113.10" {
		t.Fatalf("proxied private IP with TRUST_CLOUDFLARE_PROXY=true = %q, want 203.0.113.10", got)
	}

	direct := httptest.NewRequest(http.MethodPost, "/api/liff/verify-tenant", nil)
	direct.RemoteAddr = "198.51.100.4:1234"
	direct.Header.Set("CF-Connecting-IP", "203.0.113.9")
	if got := requestClientIP(direct); got != "198.51.100.4" {
		t.Fatalf("direct IP trusted spoofed header: %q", got)
	}

	t.Setenv("TRUST_CLOUDFLARE_PROXY", "")
	untrustedLoopback := httptest.NewRequest(http.MethodPost, "/api/liff/verify-tenant", nil)
	untrustedLoopback.RemoteAddr = "127.0.0.1:1234"
	untrustedLoopback.Header.Set("CF-Connecting-IP", "203.0.113.8")
	if got := requestClientIP(untrustedLoopback); got != "127.0.0.1" {
		t.Fatalf("loopback IP trusted CF-Connecting-IP without TRUST_CLOUDFLARE_PROXY=true: %q", got)
	}

	untrustedPrivate := httptest.NewRequest(http.MethodPost, "/api/liff/verify-tenant", nil)
	untrustedPrivate.RemoteAddr = "10.0.0.5:1234"
	untrustedPrivate.Header.Set("CF-Connecting-IP", "203.0.113.10")
	if got := requestClientIP(untrustedPrivate); got != "10.0.0.5" {
		t.Fatalf("private IP trusted CF-Connecting-IP without TRUST_CLOUDFLARE_PROXY=true: %q", got)
	}
}

func TestRequestRateLimitBlocksAfterConfiguredAttempts(t *testing.T) {
	requestRateMu.Lock()
	previous := requestRateWindows
	requestRateWindows = make(map[string]requestRateWindow)
	requestRateMu.Unlock()
	t.Cleanup(func() {
		requestRateMu.Lock()
		requestRateWindows = previous
		requestRateMu.Unlock()
	})

	req := httptest.NewRequest(http.MethodPost, "/api/liff/verify-tenant", nil)
	req.RemoteAddr = "192.0.2.10:4321"
	for attempt := 1; attempt <= 2; attempt++ {
		if !allowRequestAttempt(req, "verify-test", 2, time.Minute) {
			t.Fatalf("attempt %d rejected early", attempt)
		}
	}
	if allowRequestAttempt(req, "verify-test", 2, time.Minute) {
		t.Fatal("rate limit did not reject excess attempt")
	}
}
