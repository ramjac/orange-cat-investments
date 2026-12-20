package main

import (
	"crypto/subtle"
	"net/http"
	"os"
	"strings"

	"github.com/orange-cat-investments/oci/pkg/httputil"
)

// requirePebbleGatewayAuth enforces bearer or X-Pebble-Token authentication on
// companion endpoints (/ops/pebble/alerts, /ops/pebble/ack) when
// PEBBLE_GATEWAY_TOKEN is configured. When PEBBLE_GATEWAY_TOKEN is unset, it
// preserves backward-compatible unauthenticated access in local dev setups.
func requirePebbleGatewayAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		expected := strings.TrimSpace(os.Getenv("PEBBLE_GATEWAY_TOKEN"))
		if expected == "" {
			next.ServeHTTP(w, r)
			return
		}

		provided := extractPebbleGatewayToken(r)
		if provided == "" || subtle.ConstantTimeCompare([]byte(provided), []byte(expected)) != 1 {
			httputil.WriteError(w, http.StatusUnauthorized, "unauthorized: invalid or missing pebble gateway token")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func extractPebbleGatewayToken(r *http.Request) string {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(auth) > 7 && strings.EqualFold(auth[:7], "Bearer ") {
		if tok := strings.TrimSpace(auth[7:]); tok != "" {
			return tok
		}
	}
	return strings.TrimSpace(r.Header.Get("X-Pebble-Token"))
}
