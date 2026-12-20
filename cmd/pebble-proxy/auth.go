package main

import (
	"crypto/subtle"
	"net/http"
	"os"
	"strings"

	"github.com/orange-cat-investments/oci/pkg/httputil"
)

// requirePebbleGatewayAuth enforces bearer or X-Pebble-Token authentication on
// companion endpoints (/ops/pebble/alerts, /ops/pebble/ack). When
// PEBBLE_GATEWAY_TOKEN is unset it fails closed, unless the explicit
// development-only opt-in PEBBLE_GATEWAY_AUTH_DISABLED=true is set.
func requirePebbleGatewayAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.EqualFold(strings.TrimSpace(os.Getenv("PEBBLE_GATEWAY_AUTH_DISABLED")), "true") {
			next.ServeHTTP(w, r)
			return
		}
		expected := strings.TrimSpace(os.Getenv("PEBBLE_GATEWAY_TOKEN"))
		if expected == "" {
			httputil.WriteError(w, http.StatusServiceUnavailable, "pebble gateway authentication is not configured")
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
