package valkey

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func FuzzClientIP(f *testing.F) {
	f.Add("10.1.2.3:443", "203.0.113.9, 10.0.0.1")
	f.Add("203.0.113.9:443", "198.51.100.7")
	f.Add("10.0.0.1:443", "")
	f.Add("not-an-ip", "also-not-an-ip")
	f.Add("", "")
	f.Add("10.1.2.3:443", ",,,")
	f.Add("10.1.2.3:443", "203.0.113.9, garbage, 10.0.0.1")
	f.Add("::1:443", "2001:db8::1")

	// ClientIP consults TRUSTED_PROXY_CIDRS for XFF handling; keep the
	// fuzz corpus in the trusted-proxy code path.
	prev, had := os.LookupEnv("TRUSTED_PROXY_CIDRS")
	_ = os.Setenv("TRUSTED_PROXY_CIDRS", "10.0.0.0/8,::1/128")
	f.Cleanup(func() {
		if had {
			_ = os.Setenv("TRUSTED_PROXY_CIDRS", prev)
		} else {
			_ = os.Unsetenv("TRUSTED_PROXY_CIDRS")
		}
	})

	f.Fuzz(func(t *testing.T, remoteAddr, xff string) {
		req := httptest.NewRequest(http.MethodGet, "http://example.local/", nil)
		req.RemoteAddr = remoteAddr
		if xff != "" {
			req.Header.Set("X-Forwarded-For", xff)
		}
		got := ClientIP(req)
		peer := remoteAddr
		if host, _, err := net.SplitHostPort(remoteAddr); err == nil {
			peer = host
		}
		// The result must be the peer itself or one trimmed XFF entry:
		// never a fabricated or concatenated value.
		if got == peer {
			return
		}
		for _, part := range strings.Split(xff, ",") {
			if strings.TrimSpace(part) == got {
				return
			}
		}
		t.Fatalf("ClientIP(%q, XFF=%q) = %q: not the peer or an XFF entry", remoteAddr, xff, got)
	})
}
