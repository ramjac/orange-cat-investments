package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	internalbllv1 "github.com/orange-cat-investments/oci/pkg/gen/go/internal_bll/v1"
	opsv1 "github.com/orange-cat-investments/oci/pkg/gen/go/ops/v1"
)

type stubCORSBLL struct {
	internalbllv1.InternalBLLServiceClient
}

func (s *stubCORSBLL) ListAlerts(_ context.Context, _ *opsv1.ListAlertsRequest) (*opsv1.ListAlertsResponse, error) {
	return &opsv1.ListAlertsResponse{}, nil
}

func TestPebbleCORSPreflightAndHeaders(t *testing.T) {
	t.Setenv("PEBBLE_GATEWAY_AUTH_DISABLED", "true")
	router := NewRouter(&stubCORSBLL{}, nil)

	t.Run("OPTIONS preflight on /ops/pebble/ack returns 204 with CORS headers", func(t *testing.T) {
		for _, path := range []string{"/ops/pebble/ack", "/api/v1/ops/pebble/ack", "/ops/pebble/alerts"} {
			req := httptest.NewRequest(http.MethodOptions, path, nil)
			req.Header.Set("Origin", "https://rebble.io")
			req.Header.Set("Access-Control-Request-Method", "POST")
			rec := httptest.NewRecorder()

			router.ServeHTTP(rec, req)

			if rec.Code != http.StatusNoContent {
				t.Fatalf("%s: status = %d, want 204", path, rec.Code)
			}
			if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "*" {
				t.Fatalf("%s: Access-Control-Allow-Origin = %q, want *", path, got)
			}
			if got := rec.Header().Get("Access-Control-Allow-Methods"); got == "" {
				t.Fatalf("%s: missing Access-Control-Allow-Methods", path)
			}
		}
	})

	t.Run("GET /ops/pebble/alerts includes CORS header", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/ops/pebble/alerts", nil)
		req.Header.Set("Origin", "null")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "*" {
			t.Fatalf("Access-Control-Allow-Origin = %q, want *", got)
		}
	})

	t.Run("PEBBLE_CORS_ORIGINS allowlist restricts allowed origins", func(t *testing.T) {
		t.Setenv("PEBBLE_CORS_ORIGINS", "https://app.rebble.io, https://employee.oci.local")

		allowedReq := httptest.NewRequest(http.MethodOptions, "/ops/pebble/ack", nil)
		allowedReq.Header.Set("Origin", "https://app.rebble.io")
		allowedRec := httptest.NewRecorder()
		router.ServeHTTP(allowedRec, allowedReq)
		if got := allowedRec.Header().Get("Access-Control-Allow-Origin"); got != "https://app.rebble.io" {
			t.Fatalf("allowed origin header = %q, want https://app.rebble.io", got)
		}

		deniedReq := httptest.NewRequest(http.MethodOptions, "/ops/pebble/ack", nil)
		deniedReq.Header.Set("Origin", "https://evil.example.test")
		deniedRec := httptest.NewRecorder()
		router.ServeHTTP(deniedRec, deniedReq)
		if got := deniedRec.Header().Get("Access-Control-Allow-Origin"); got != "" {
			t.Fatalf("disallowed origin should not get ACAO header, got %q", got)
		}
	})

	t.Run("non-pebble routes do not receive pebble CORS headers", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		req.Header.Set("Origin", "https://app.rebble.io")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
			t.Fatalf("/healthz should not set Access-Control-Allow-Origin, got %q", got)
		}
	})
}
