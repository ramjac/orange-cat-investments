package valkey

import (
	"net/http"
	"testing"
)

func TestClientIP_IgnoresSpoofedHeadersFromUntrustedPeer(t *testing.T) {
	t.Setenv("TRUSTED_PROXY_CIDRS", "")
	req, _ := http.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "203.0.113.10:54321"
	req.Header.Set("X-Forwarded-For", "9.9.9.9, 8.8.8.8")
	req.Header.Set("X-Real-IP", "7.7.7.7")
	if got := ClientIP(req); got != "203.0.113.10" {
		t.Fatalf("ClientIP = %q, want direct peer 203.0.113.10", got)
	}
}

func TestClientIP_RightmostUntrustedHopFromTrustedProxy(t *testing.T) {
	t.Setenv("TRUSTED_PROXY_CIDRS", "10.0.0.0/8")
	req, _ := http.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "10.1.2.3:443"
	// Leftmost entries are client-supplied; the gateway appended the
	// rightmost entries, so the rightmost untrusted hop is the client.
	req.Header.Set("X-Forwarded-For", "1.1.1.1, 203.0.113.55, 10.9.9.9")
	if got := ClientIP(req); got != "203.0.113.55" {
		t.Fatalf("ClientIP = %q, want rightmost untrusted hop 203.0.113.55", got)
	}
}

func TestClientIP_AllTrustedChainFallsBackToLeftmost(t *testing.T) {
	t.Setenv("TRUSTED_PROXY_CIDRS", "10.0.0.0/8,192.168.0.0/16")
	req, _ := http.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "192.168.1.10:443"
	req.Header.Set("X-Forwarded-For", "10.0.0.5, 10.0.0.6")
	if got := ClientIP(req); got != "10.0.0.5" {
		t.Fatalf("ClientIP = %q, want leftmost 10.0.0.5", got)
	}
}

func TestClientIP_PrivatePeerUntrustedWithoutExplicitConfig(t *testing.T) {
	t.Setenv("TRUSTED_PROXY_CIDRS", "")
	req, _ := http.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "192.168.1.50:443"
	req.Header.Set("X-Forwarded-For", "198.51.100.7, 192.168.1.50")
	if got := ClientIP(req); got != "192.168.1.50" {
		t.Fatalf("ClientIP = %q, want direct peer 192.168.1.50", got)
	}
}

func TestClientIP_ExplicitConfigReplacesDefaults(t *testing.T) {
	t.Setenv("TRUSTED_PROXY_CIDRS", "10.0.0.0/8")
	req, _ := http.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "192.168.1.10:443"
	req.Header.Set("X-Forwarded-For", "198.51.100.7, 192.168.1.50")
	if got := ClientIP(req); got != "192.168.1.10" {
		t.Fatalf("ClientIP = %q, want direct peer 192.168.1.10 (192.168 not configured)", got)
	}
}

func TestClientIP_NoForwardingHeaders(t *testing.T) {
	t.Setenv("TRUSTED_PROXY_CIDRS", "")
	req, _ := http.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "198.51.100.7:1234"
	if got := ClientIP(req); got != "198.51.100.7" {
		t.Fatalf("ClientIP = %q, want 198.51.100.7", got)
	}
}
