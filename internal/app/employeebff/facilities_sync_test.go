package employeebff

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	facilitiesv1 "github.com/orange-cat-investments/oci/pkg/gen/go/facilities/v1"
	internalbllv1 "github.com/orange-cat-investments/oci/pkg/gen/go/internal_bll/v1"
)

type captureSyncBLL struct {
	internalbllv1.InternalBLLServiceClient
	lastReq *facilitiesv1.SyncOfflineLogsRequest
}

func (m *captureSyncBLL) SyncOfflineLogs(_ context.Context, in *facilitiesv1.SyncOfflineLogsRequest) (*facilitiesv1.SyncOfflineLogsResponse, error) {
	m.lastReq = in
	return &facilitiesv1.SyncOfflineLogsResponse{SyncedCount: int32(len(in.Logs))}, nil
}

func TestSyncOfflineLogsSanitizesNonUUIDFields(t *testing.T) {
	bll := &captureSyncBLL{}
	bff := NewEmployeeBFF(bll, nil)
	mux := http.NewServeMux()
	bff.RegisterFacilitiesRoutes(mux)

	const validAssetUUID = "018e0000-0000-7000-8000-000000000001"
	const validTechUUID = "11111111-1111-7111-8111-111111111111"
	const validTicketUUID = "22222222-2222-7222-8222-222222222222"

	body := `[
		{
			"client_log_id": "log-1",
			"asset_id": "` + validAssetUUID + `",
			"technician_id": "emp-non-uuid",
			"ticket_id": "not-a-uuid",
			"qr_code_scanned": "QR-CAM-01",
			"action_taken": "Cleaned lens"
		},
		{
			"client_log_id": "log-2",
			"asset_id": "` + validAssetUUID + `",
			"technician_id": "` + validTechUUID + `",
			"ticket_id": "` + validTicketUUID + `",
			"qr_code_scanned": "QR-CAM-01",
			"action_taken": "Replaced mount"
		}
	]`

	sess, err := bff.SessionStore().Create("emp-fac-01", "fac@example.com", "Fac", "facilities", "Facilities")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/facilities/sync/maintenance-logs", strings.NewReader(body))
	req.AddCookie(&http.Cookie{Name: "__Host-employee-session", Value: sess.SessionID})
	req.AddCookie(&http.Cookie{Name: "employee_csrf_token", Value: "test-csrf"})
	req.Header.Set("X-CSRF-Token", "test-csrf")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
	}
	if bll.lastReq == nil || len(bll.lastReq.Logs) != 2 {
		t.Fatalf("expected 2 forwarded logs, got %+v", bll.lastReq)
	}
	if bll.lastReq.Logs[0].TechnicianID != "" {
		t.Fatalf("non-UUID technician_id should be cleared, got %q", bll.lastReq.Logs[0].TechnicianID)
	}
	if bll.lastReq.Logs[0].TicketID != "" {
		t.Fatalf("non-UUID ticket_id should be cleared, got %q", bll.lastReq.Logs[0].TicketID)
	}
	if bll.lastReq.Logs[1].TechnicianID != validTechUUID {
		t.Fatalf("valid UUID technician_id should be preserved, got %q", bll.lastReq.Logs[1].TechnicianID)
	}
	if bll.lastReq.Logs[1].TicketID != validTicketUUID {
		t.Fatalf("valid UUID ticket_id should be preserved, got %q", bll.lastReq.Logs[1].TicketID)
	}
}
