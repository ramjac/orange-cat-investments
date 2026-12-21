package employeebff_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/orange-cat-investments/oci/internal/app/employeebff"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPhase16_SearchRejectsUnlistedCategory(t *testing.T) {
	bff := employeebff.NewEmployeeBFF(nil, nil)
	router := bff.SetupRouter()
	sess, err := bff.SessionStore().Create("emp-1", "e@example.com", "E", "staff", "General")
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/employee/search?q=x&category=secrets", nil)
	req.AddCookie(&http.Cookie{Name: "__Host-employee-session", Value: sess.SessionID})
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}
