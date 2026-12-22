package employeebff_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/orange-cat-investments/oci/internal/app/employeebff"
)

func FuzzHandleForgejoLogin(f *testing.F) {
	f.Add(`{"username":"garfield","password":"lasagna"}`)
	f.Add(`{"username":"","password":""}`)
	f.Add(`{"username":42,"password":true}`)
	f.Add(`not json`)
	f.Add(``)
	f.Add(`{"username":"garfield"}`)

	// No Forgejo URL configured: every request must terminate at the
	// decode/validation layer with a 4xx/503 response, never a panic.
	h := employeebff.NewAuthHandler(nil, "", false)

	f.Fuzz(func(t *testing.T, body string) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/employee/auth/forgejo/login", strings.NewReader(body))
		rec := httptest.NewRecorder()
		h.HandleForgejoLogin(rec, req)
		switch rec.Code {
		case http.StatusBadRequest, http.StatusServiceUnavailable:
		default:
			t.Fatalf("HandleForgejoLogin(%q) = %d, want 400 or 503", body, rec.Code)
		}
	})
}
