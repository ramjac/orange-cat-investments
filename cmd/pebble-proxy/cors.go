package main

import (
	"net/http"
	"os"
	"strings"
)

// pebbleCORSMiddleware adds CORS headers and handles OPTIONS preflight requests
// for the Pebble companion WebView endpoints (/ops/pebble/alerts, /ops/pebble/ack).
// Allowed origins are read from PEBBLE_CORS_ORIGINS (comma-separated); when unset,
// "*" is returned because these endpoints do not use browser session cookies.
func pebbleCORSMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		allowOrigin := resolvePebbleCORSOrigin(r.Header.Get("Origin"), os.Getenv("PEBBLE_CORS_ORIGINS"))
		if allowOrigin != "" {
			w.Header().Set("Access-Control-Allow-Origin", allowOrigin)
			if allowOrigin != "*" {
				w.Header().Add("Vary", "Origin")
			}
		}
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-Pebble-Token")
		w.Header().Set("Access-Control-Max-Age", "600")

		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func resolvePebbleCORSOrigin(requestOrigin, configured string) string {
	configured = strings.TrimSpace(configured)
	if configured == "" || configured == "*" {
		return "*"
	}
	if requestOrigin == "" {
		return ""
	}
	for _, entry := range strings.Split(configured, ",") {
		if strings.TrimSpace(entry) == requestOrigin {
			return requestOrigin
		}
	}
	return ""
}
