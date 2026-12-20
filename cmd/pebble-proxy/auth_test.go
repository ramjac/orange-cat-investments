package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestPebbleGatewayAuth(t *testing.T) {
	router := NewRouter(nil, nil)

	t.Run("fails closed when PEBBLE_GATEWAY_TOKEN is unset", func(t *testing.T) {
		t.Setenv("PEBBLE_GATEWAY_TOKEN", "")
		t.Setenv("PEBBLE_GATEWAY_AUTH_DISABLED", "")
		req := httptest.NewRequest(http.MethodGet, "/ops/pebble/alerts", nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
	})

	t.Run("passes through when auth explicitly disabled for development", func(t *testing.T) {
		t.Setenv("PEBBLE_GATEWAY_TOKEN", "")
		t.Setenv("PEBBLE_GATEWAY_AUTH_DISABLED", "true")
		req := httptest.NewRequest(http.MethodGet, "/ops/pebble/alerts", nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusOK, rec.Code)
	})

	t.Run("rejects missing or wrong token when PEBBLE_GATEWAY_TOKEN is set", func(t *testing.T) {
		t.Setenv("PEBBLE_GATEWAY_TOKEN", "pebble-secret-token-123")

		reqMissing := httptest.NewRequest(http.MethodGet, "/ops/pebble/alerts", nil)
		recMissing := httptest.NewRecorder()
		router.ServeHTTP(recMissing, reqMissing)
		assert.Equal(t, http.StatusUnauthorized, recMissing.Code)

		reqWrong := httptest.NewRequest(http.MethodPost, "/api/v1/ops/pebble/ack", nil)
		reqWrong.Header.Set("Authorization", "Bearer wrong-token")
		recWrong := httptest.NewRecorder()
		router.ServeHTTP(recWrong, reqWrong)
		assert.Equal(t, http.StatusUnauthorized, recWrong.Code)
	})

	t.Run("accepts Bearer Authorization and X-Pebble-Token headers", func(t *testing.T) {
		t.Setenv("PEBBLE_GATEWAY_TOKEN", "pebble-secret-token-123")

		reqBearer := httptest.NewRequest(http.MethodGet, "/ops/pebble/alerts", nil)
		reqBearer.Header.Set("Authorization", "Bearer pebble-secret-token-123")
		recBearer := httptest.NewRecorder()
		router.ServeHTTP(recBearer, reqBearer)
		assert.Equal(t, http.StatusOK, recBearer.Code)

		reqHeader := httptest.NewRequest(http.MethodGet, "/api/v1/ops/pebble/alerts", nil)
		reqHeader.Header.Set("X-Pebble-Token", "pebble-secret-token-123")
		recHeader := httptest.NewRecorder()
		router.ServeHTTP(recHeader, reqHeader)
		assert.Equal(t, http.StatusOK, recHeader.Code)
	})

	t.Run("CORS preflight OPTIONS succeeds without token", func(t *testing.T) {
		t.Setenv("PEBBLE_GATEWAY_TOKEN", "pebble-secret-token-123")

		req := httptest.NewRequest(http.MethodOptions, "/ops/pebble/alerts", nil)
		req.Header.Set("Origin", "https://config.oci.local")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusNoContent, rec.Code)
	})
}
