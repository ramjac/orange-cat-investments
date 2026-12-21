package employeebff_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/orange-cat-investments/oci/internal/app/employeebff"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPhase16_FacilitiesRoutesRequireSessionCSRFAndRole(t *testing.T) {
	bff := employeebff.NewEmployeeBFF(nil, nil)
	router := bff.SetupRouter()

	// Unauthenticated mutation: 401.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/facilities/ota/trigger", strings.NewReader(`{"release_id":"r1","asset_ids":["a1"]}`))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusUnauthorized, rec.Code)

	// Authenticated but missing CSRF: 403.
	sessStore := bff.SessionStore()
	sess, err := sessStore.Create("emp-fac-01", "fac@example.com", "Fac", "facilities", "Facilities")
	require.NoError(t, err)
	req = httptest.NewRequest(http.MethodPost, "/api/v1/facilities/ota/trigger", strings.NewReader(`{"release_id":"r1","asset_ids":["a1"]}`))
	req.AddCookie(&http.Cookie{Name: "__Host-employee-session", Value: sess.SessionID})
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusForbidden, rec.Code)

	// Wrong role with valid CSRF: 403.
	staff, err := sessStore.Create("emp-staff-01", "staff@example.com", "Staff", "staff", "General")
	require.NoError(t, err)
	req = httptest.NewRequest(http.MethodPost, "/api/v1/facilities/ota/trigger", strings.NewReader(`{"release_id":"r1","asset_ids":["a1"]}`))
	req.AddCookie(&http.Cookie{Name: "__Host-employee-session", Value: staff.SessionID})
	req.AddCookie(&http.Cookie{Name: "employee_csrf_token", Value: "csrf-1"})
	req.Header.Set("X-CSRF-Token", "csrf-1")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusForbidden, rec.Code)

	// Workforce mutation (timesheet) without session: 401; incident status
	// without session: 401.
	for _, tc := range []struct {
		method, target string
	}{
		{http.MethodPost, "/api/v1/workforce/timesheets"},
		{http.MethodPut, "/api/v1/workforce/incidents/inc-1/status"},
	} {
		r := httptest.NewRequest(tc.method, tc.target, strings.NewReader(`{}`))
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		assert.Equal(t, http.StatusUnauthorized, w.Code, tc.target)
	}
}
