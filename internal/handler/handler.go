package handler

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"

	cachevalkey "github.com/orange-cat-investments/oci/pkg/cache/valkey"
	internalbllv1 "github.com/orange-cat-investments/oci/pkg/gen/go/internal_bll/v1"
	workforcev1 "github.com/orange-cat-investments/oci/pkg/gen/go/workforce/v1"
	"github.com/orange-cat-investments/oci/pkg/grpcutil"
	"github.com/orange-cat-investments/oci/pkg/session"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func outgoingActorCtx(r *http.Request) context.Context {
	ctx := r.Context()
	if sess := session.EmployeeFromContext(ctx); sess != nil {
		return grpcutil.WithOutgoingActor(ctx, grpcutil.ActorContext{
			ActorID:    sess.EmployeeID,
			Role:       sess.Role,
			Department: sess.Department,
			Email:      sess.Email,
		})
	}
	return ctx
}

type WorkforceHandler struct {
	bllClient             internalbllv1.InternalBLLServiceClient
	EnableFelineWorkforce bool
	cache                 cachevalkey.Cache
	// enforceAuth is set when RegisterRoutes receives a non-nil protect
	// middleware (production Employee BFF). Handler-level session/role
	// checks are then enforced as defense in depth; nil-protect test
	// registrations keep their historical unauthenticated behavior.
	enforceAuth bool
}

func (h *WorkforceHandler) SetCache(c cachevalkey.Cache) {
	h.cache = c
}

func (h *WorkforceHandler) SetBLLClient(client internalbllv1.InternalBLLServiceClient) {
	h.bllClient = client
}

func NewWorkforceHandler(bllClient internalbllv1.InternalBLLServiceClient) *WorkforceHandler {
	return &WorkforceHandler{
		bllClient:             bllClient,
		EnableFelineWorkforce: true,
	}
}

func NewWorkforceHandlerWithBLL(bllClient internalbllv1.InternalBLLServiceClient) *WorkforceHandler {
	return NewWorkforceHandler(bllClient)
}

// RegisterRoutes registers the workforce endpoints. protect, when non-nil, is
// applied to the employee-sensitive timesheet & payroll routes so that a
// session-authentication middleware runs before them; the ownership checks in
// those handlers depend on the authenticated session being present in context.
func (h *WorkforceHandler) RegisterRoutes(mux *http.ServeMux, protect func(http.Handler) http.Handler) {
	h.enforceAuth = protect != nil
	if protect == nil {
		protect = func(next http.Handler) http.Handler { return next }
	}
	mux.Handle("GET /api/v1/workforce/employees", protect(http.HandlerFunc(h.listEmployees)))
	mux.Handle("GET /api/v1/workforce/leave-requests", protect(http.HandlerFunc(h.listLeaveRequests)))
	mux.Handle("POST /api/v1/workforce/leave-requests", protect(http.HandlerFunc(h.createLeaveRequest)))
	mux.Handle("PUT /api/v1/workforce/leave-requests/{id}/status", protect(http.HandlerFunc(h.updateLeaveRequestStatus)))
	mux.Handle("GET /api/v1/workforce/review-cycles", protect(http.HandlerFunc(h.listReviewCycles)))
	mux.Handle("POST /api/v1/workforce/review-cycles", protect(http.HandlerFunc(h.createReviewCycle)))
	mux.Handle("GET /api/v1/workforce/review-cycles/{id}", protect(http.HandlerFunc(h.getReviewCycle)))
	mux.Handle("PUT /api/v1/workforce/review-cycles/{id}", protect(http.HandlerFunc(h.updateReviewCycle)))
	mux.Handle("POST /api/v1/workforce/review-cycles/{id}/self-appraisal", protect(http.HandlerFunc(h.handleReviewSelfAppraisal)))
	mux.Handle("POST /api/v1/workforce/review-cycles/{id}/peer-feedback", protect(http.HandlerFunc(h.handleReviewPeerFeedback)))
	mux.Handle("POST /api/v1/workforce/review-cycles/{id}/manager-assessment", protect(http.HandlerFunc(h.handleReviewManagerAssessment)))
	mux.Handle("POST /api/v1/workforce/review-cycles/{id}/vet-audit", protect(http.HandlerFunc(h.handleReviewVeterinaryAudit)))

	mux.Handle("GET /api/v1/employee/review-cycles", protect(http.HandlerFunc(h.listReviewCycles)))
	mux.Handle("POST /api/v1/employee/review-cycles", protect(http.HandlerFunc(h.createReviewCycle)))
	mux.Handle("GET /api/v1/employee/review-cycles/{id}", protect(http.HandlerFunc(h.getReviewCycle)))
	mux.Handle("PUT /api/v1/employee/review-cycles/{id}", protect(http.HandlerFunc(h.updateReviewCycle)))
	mux.Handle("POST /api/v1/employee/review-cycles/{id}/self-appraisal", protect(http.HandlerFunc(h.handleReviewSelfAppraisal)))
	mux.Handle("POST /api/v1/employee/review-cycles/{id}/peer-feedback", protect(http.HandlerFunc(h.handleReviewPeerFeedback)))
	mux.Handle("POST /api/v1/employee/review-cycles/{id}/manager-assessment", protect(http.HandlerFunc(h.handleReviewManagerAssessment)))
	mux.Handle("POST /api/v1/employee/review-cycles/{id}/vet-audit", protect(http.HandlerFunc(h.handleReviewVeterinaryAudit)))
	mux.Handle("POST /api/v1/workforce/incidents", protect(http.HandlerFunc(h.createIncident)))
	mux.Handle("GET /api/v1/workforce/incidents", protect(http.HandlerFunc(h.listIncidents)))
	mux.Handle("PUT /api/v1/workforce/incidents/{id}/status", protect(http.HandlerFunc(h.updateIncidentStatus)))
	mux.Handle("GET /api/v1/workforce/timesheets", protect(http.HandlerFunc(h.listTimesheets)))
	mux.Handle("POST /api/v1/workforce/timesheets", protect(http.HandlerFunc(h.submitTimesheet)))
	mux.Handle("GET /api/v1/workforce/timesheets/{id}", protect(http.HandlerFunc(h.getTimesheet)))
	mux.Handle("PUT /api/v1/workforce/timesheets/{id}/status", protect(http.HandlerFunc(h.updateTimesheetStatus)))
	mux.Handle("GET /api/v1/workforce/payroll/slips", protect(http.HandlerFunc(h.listSalarySlips)))
	mux.Handle("GET /api/v1/workforce/payroll/slips/{id}", protect(http.HandlerFunc(h.getSalarySlip)))
	mux.Handle("POST /api/v1/workforce/payroll/run", protect(http.HandlerFunc(h.processPayrollRun)))
	mux.Handle("GET /api/v1/employee/payroll/slips", protect(http.HandlerFunc(h.listSalarySlips)))
	mux.Handle("GET /api/v1/employee/payroll/slips/{id}", protect(http.HandlerFunc(h.getSalarySlip)))
	mux.Handle("POST /api/v1/workforce/employees/onboard", protect(http.HandlerFunc(h.handleOnboardEmployee)))
	mux.Handle("POST /api/v1/workforce/employees/{id}/offboard", protect(http.HandlerFunc(h.handleOffboardEmployee)))
	mux.Handle("GET /api/v1/workforce/employees/{id}/lifecycle", protect(http.HandlerFunc(h.handleGetEmployeeLifecycle)))
	mux.Handle("POST /api/v1/employee/lifecycle/onboard", protect(http.HandlerFunc(h.handleOnboardEmployee)))
	mux.Handle("POST /api/v1/employee/lifecycle/{id}/offboard", protect(http.HandlerFunc(h.handleOffboardEmployee)))
	mux.Handle("GET /api/v1/employee/lifecycle/{id}", protect(http.HandlerFunc(h.handleGetEmployeeLifecycle)))
	mux.HandleFunc("POST /api/v1/webhooks/frappe-hr", h.handleFrappeHRWebhook)

	// Intranet Hub Folders
	mux.Handle("GET /api/v1/workforce/hub/folders", protect(http.HandlerFunc(h.listGroupFolders)))
	mux.Handle("POST /api/v1/workforce/hub/folders", protect(http.HandlerFunc(h.createGroupFolder)))
	mux.Handle("GET /api/v1/employee/hub/folders", protect(http.HandlerFunc(h.listGroupFolders)))
	mux.Handle("POST /api/v1/employee/hub/folders", protect(http.HandlerFunc(h.createGroupFolder)))

	// Intranet Documents
	mux.Handle("GET /api/v1/workforce/documents", protect(http.HandlerFunc(h.listDocuments)))
	mux.Handle("GET /api/v1/workforce/documents/{id}", protect(http.HandlerFunc(h.getDocument)))
	mux.Handle("POST /api/v1/workforce/documents", protect(http.HandlerFunc(h.publishDocument)))
	mux.Handle("GET /api/v1/employee/documents", protect(http.HandlerFunc(h.listDocuments)))
	mux.Handle("GET /api/v1/employee/documents/{id}", protect(http.HandlerFunc(h.getDocument)))
	mux.Handle("POST /api/v1/employee/documents", protect(http.HandlerFunc(h.publishDocument)))

	// Shared Calendar Events
	mux.Handle("GET /api/v1/workforce/calendar/events", protect(http.HandlerFunc(h.listCalendarEvents)))
	mux.Handle("POST /api/v1/workforce/calendar/events", protect(http.HandlerFunc(h.createCalendarEvent)))
	mux.Handle("GET /api/v1/employee/calendar/events", protect(http.HandlerFunc(h.listCalendarEvents)))
	mux.Handle("POST /api/v1/employee/calendar/events", protect(http.HandlerFunc(h.createCalendarEvent)))

	// Direct route aliases matching OpenAPI spec & Nextcloud compatibility
	mux.Handle("GET /workforce/hub/folders", protect(http.HandlerFunc(h.listGroupFolders)))
	mux.Handle("POST /workforce/hub/folders", protect(http.HandlerFunc(h.createGroupFolder)))
	mux.Handle("GET /workforce/documents", protect(http.HandlerFunc(h.listDocuments)))
	mux.Handle("GET /workforce/documents/{id}", protect(http.HandlerFunc(h.getDocument)))
	mux.Handle("POST /workforce/documents", protect(http.HandlerFunc(h.publishDocument)))
	mux.Handle("GET /workforce/calendar/events", protect(http.HandlerFunc(h.listCalendarEvents)))
	mux.Handle("POST /workforce/calendar/events", protect(http.HandlerFunc(h.createCalendarEvent)))

	mux.Handle("GET /nextcloud/api/v1/documents", protect(http.HandlerFunc(h.listDocuments)))
	mux.Handle("GET /api/v1/nextcloud/documents", protect(http.HandlerFunc(h.listDocuments)))
	mux.Handle("GET /nextcloud/api/v1/documents/{id}", protect(http.HandlerFunc(h.getDocument)))
	mux.Handle("POST /nextcloud/api/v1/documents", protect(http.HandlerFunc(h.publishDocument)))
	mux.Handle("POST /api/v1/nextcloud/documents", protect(http.HandlerFunc(h.publishDocument)))
	mux.Handle("GET /nextcloud/api/v1/calendar/events", protect(http.HandlerFunc(h.listCalendarEvents)))
	mux.Handle("POST /nextcloud/api/v1/calendar/events", protect(http.HandlerFunc(h.createCalendarEvent)))
	mux.Handle("GET /api/v1/nextcloud/calendar/events", protect(http.HandlerFunc(h.listCalendarEvents)))
	mux.Handle("POST /api/v1/nextcloud/calendar/events", protect(http.HandlerFunc(h.createCalendarEvent)))
	mux.Handle("GET /nextcloud/api/v1/hub/folders", protect(http.HandlerFunc(h.listGroupFolders)))
	mux.Handle("GET /api/v1/nextcloud/hub/folders", protect(http.HandlerFunc(h.listGroupFolders)))
	mux.Handle("POST /nextcloud/api/v1/chat/messages", protect(http.HandlerFunc(h.handleNextcloudChat)))
	mux.Handle("POST /api/v1/nextcloud/chat/messages", protect(http.HandlerFunc(h.handleNextcloudChat)))

	mux.Handle("GET /workforce/employees", protect(http.HandlerFunc(h.listEmployees)))
	mux.Handle("POST /workforce/employees/onboard", protect(http.HandlerFunc(h.handleOnboardEmployee)))
	mux.Handle("POST /workforce/employees/{id}/offboard", protect(http.HandlerFunc(h.handleOffboardEmployee)))
	mux.Handle("GET /workforce/employees/{id}/lifecycle", protect(http.HandlerFunc(h.handleGetEmployeeLifecycle)))
	mux.Handle("GET /workforce/leave-requests", protect(http.HandlerFunc(h.listLeaveRequests)))
	mux.Handle("POST /workforce/leave-requests", protect(http.HandlerFunc(h.createLeaveRequest)))
	mux.Handle("PUT /workforce/leave-requests/{id}/status", protect(http.HandlerFunc(h.updateLeaveRequestStatus)))
	mux.Handle("GET /workforce/review-cycles", protect(http.HandlerFunc(h.listReviewCycles)))
	mux.Handle("POST /workforce/review-cycles", protect(http.HandlerFunc(h.createReviewCycle)))
	mux.Handle("GET /workforce/review-cycles/{id}", protect(http.HandlerFunc(h.getReviewCycle)))
	mux.Handle("PUT /workforce/review-cycles/{id}", protect(http.HandlerFunc(h.updateReviewCycle)))
	mux.Handle("POST /workforce/review-cycles/{id}/self-appraisal", protect(http.HandlerFunc(h.handleReviewSelfAppraisal)))
	mux.Handle("POST /workforce/review-cycles/{id}/peer-feedback", protect(http.HandlerFunc(h.handleReviewPeerFeedback)))
	mux.Handle("POST /workforce/review-cycles/{id}/manager-assessment", protect(http.HandlerFunc(h.handleReviewManagerAssessment)))
	mux.Handle("POST /workforce/review-cycles/{id}/vet-audit", protect(http.HandlerFunc(h.handleReviewVeterinaryAudit)))
	mux.Handle("POST /workforce/incidents", protect(http.HandlerFunc(h.createIncident)))
	mux.Handle("GET /workforce/incidents", protect(http.HandlerFunc(h.listIncidents)))
	mux.Handle("PUT /workforce/incidents/{id}/status", protect(http.HandlerFunc(h.updateIncidentStatus)))
	mux.Handle("GET /workforce/timesheets", protect(http.HandlerFunc(h.listTimesheets)))
	mux.Handle("POST /workforce/timesheets", protect(http.HandlerFunc(h.submitTimesheet)))
	mux.Handle("GET /workforce/timesheets/{id}", protect(http.HandlerFunc(h.getTimesheet)))
	mux.Handle("PUT /workforce/timesheets/{id}/status", protect(http.HandlerFunc(h.updateTimesheetStatus)))
	mux.Handle("GET /workforce/payroll/slips", protect(http.HandlerFunc(h.listSalarySlips)))
	mux.Handle("GET /workforce/payroll/slips/{id}", protect(http.HandlerFunc(h.getSalarySlip)))
	mux.Handle("POST /workforce/payroll/run", protect(http.HandlerFunc(h.processPayrollRun)))
	mux.HandleFunc("POST /webhooks/frappe-hr", h.handleFrappeHRWebhook)

	// Business Intelligence & Automated Executive Reporting
	mux.Handle("GET /api/v1/workforce/bi/metrics", protect(http.HandlerFunc(h.getBIMetrics)))
	mux.Handle("GET /api/v1/employee/bi/metrics", protect(http.HandlerFunc(h.getBIMetrics)))
	mux.Handle("GET /api/v1/workforce/reports/monthly", protect(http.HandlerFunc(h.listExecutiveReports)))
	mux.Handle("POST /api/v1/workforce/reports/monthly/generate", protect(http.HandlerFunc(h.generateMonthlyReport)))
	mux.Handle("GET /api/v1/workforce/reports/monthly/{id}", protect(http.HandlerFunc(h.getExecutiveReport)))
	mux.Handle("GET /api/v1/workforce/reports/monthly/{id}/download", protect(http.HandlerFunc(h.downloadExecutiveReport)))
	mux.Handle("GET /api/v1/employee/reports/monthly", protect(http.HandlerFunc(h.listExecutiveReports)))
	mux.Handle("POST /api/v1/employee/reports/monthly/generate", protect(http.HandlerFunc(h.generateMonthlyReport)))
	mux.Handle("GET /api/v1/employee/reports/monthly/{id}", protect(http.HandlerFunc(h.getExecutiveReport)))
	mux.Handle("GET /api/v1/employee/reports/monthly/{id}/download", protect(http.HandlerFunc(h.downloadExecutiveReport)))

	mux.Handle("GET /workforce/bi/metrics", protect(http.HandlerFunc(h.getBIMetrics)))
	mux.Handle("GET /workforce/reports/monthly", protect(http.HandlerFunc(h.listExecutiveReports)))
	mux.Handle("POST /workforce/reports/monthly/generate", protect(http.HandlerFunc(h.generateMonthlyReport)))
	mux.Handle("GET /workforce/reports/monthly/{id}", protect(http.HandlerFunc(h.getExecutiveReport)))
	mux.Handle("GET /workforce/reports/monthly/{id}/download", protect(http.HandlerFunc(h.downloadExecutiveReport)))

	// Feline-specific workforce routes gated by EnableFelineWorkforce
	if h.EnableFelineWorkforce {
		mux.Handle("GET /api/v1/workforce/care-schedules/{felineId}", protect(http.HandlerFunc(h.getCareSchedule)))
		mux.Handle("PUT /api/v1/workforce/care-schedules/{felineId}", protect(http.HandlerFunc(h.updateCareSchedule)))
		mux.Handle("POST /api/v1/workforce/care-schedules/{felineId}/medical-hold", protect(http.HandlerFunc(h.toggleEmergencyMedicalHold)))
		mux.Handle("POST /api/v1/workforce/vhr", protect(http.HandlerFunc(h.createVHRRecord)))
		mux.Handle("GET /api/v1/workforce/vhr", protect(http.HandlerFunc(h.listVHRRecords)))

		mux.Handle("GET /workforce/care-schedules/{felineId}", protect(http.HandlerFunc(h.getCareSchedule)))
		mux.Handle("PUT /workforce/care-schedules/{felineId}", protect(http.HandlerFunc(h.updateCareSchedule)))
		mux.Handle("POST /workforce/care-schedules/{felineId}/medical-hold", protect(http.HandlerFunc(h.toggleEmergencyMedicalHold)))
		mux.Handle("POST /workforce/vhr", protect(http.HandlerFunc(h.createVHRRecord)))
		mux.Handle("GET /workforce/vhr", protect(http.HandlerFunc(h.listVHRRecords)))
	}
}

// requireSession enforces an authenticated employee session when the
// handler was registered with a protect middleware (production). It
// returns false after writing 401 when enforcement is on and no session
// is present in context.
func (h *WorkforceHandler) requireSession(w http.ResponseWriter, r *http.Request) bool {
	if !h.enforceAuth {
		return true
	}
	if session.EmployeeFromContext(r.Context()) == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized: valid employee session required")
		return false
	}
	return true
}

// requireRoles enforces an authenticated session with one of the allowed
// roles (admin always allowed) when enforcement is on. It returns false
// after writing 401/403 on failure.
func (h *WorkforceHandler) requireRoles(w http.ResponseWriter, r *http.Request, allowed ...string) bool {
	if !h.requireSession(w, r) {
		return false
	}
	if !h.enforceAuth {
		return true
	}
	sess := session.EmployeeFromContext(r.Context())
	role := strings.ToLower(strings.TrimSpace(sess.Role))
	if role == "admin" {
		return true
	}
	for _, a := range allowed {
		if role == strings.ToLower(strings.TrimSpace(a)) {
			return true
		}
	}
	writeError(w, http.StatusForbidden, "forbidden: insufficient permissions for employee role")
	return false
}

func (h *WorkforceHandler) listEmployees(w http.ResponseWriter, r *http.Request) {
	if !h.requireRoles(w, r, "hr", "ops", "engineering", "facilities", "veterinary", "investment", "staff") {
		return
	}
	empType := r.URL.Query().Get("employee_type")
	status := r.URL.Query().Get("status")

	if h.bllClient != nil {
		resp, err := h.bllClient.ListEmployees(r.Context(), &workforcev1.ListEmployeesRequest{
			EmployeeType: empType,
			Status:       status,
		})
		if err != nil {
			writeGRPCError(w, "ListEmployees", err, http.StatusInternalServerError)
			return
		}
		items := resp.Employees
		if items == nil {
			items = []*workforcev1.Employee{}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"items": items,
			"total": len(items),
		})
		return
	}

	writeError(w, http.StatusServiceUnavailable, "workforce service unavailable")
}

func writeJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

func containsSensitiveDetails(msg string) bool {
	lower := strings.ToLower(msg)
	for _, needle := range []string{
		"dial tcp",
		"connection refused",
		"transport:",
		"user=",
		"database=",
		"password=",
		"sqlstate",
		"failed to connect to",
		"rpc error:",
		"frappe api error",
		"exc_type",
		"doesnotexisterror",
		"validationerror",
		"traceback",
	} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

func sanitizeWorkforceError(httpStatus int, message string) string {
	trimmed := strings.TrimSpace(message)
	if trimmed != "" && !containsSensitiveDetails(trimmed) {
		return trimmed
	}
	switch httpStatus {
	case http.StatusServiceUnavailable:
		return "workforce service temporarily unavailable"
	case http.StatusGatewayTimeout:
		return "workforce service request timed out"
	case http.StatusNotFound:
		return "resource not found"
	case http.StatusBadRequest:
		return "invalid request parameters"
	default:
		return "internal workforce service error"
	}
}

func writeGRPCError(w http.ResponseWriter, op string, err error, fallbackStatus int) {
	st, ok := status.FromError(err)
	code := status.Code(err)
	rawMsg := err.Error()
	if ok && st.Message() != "" {
		rawMsg = st.Message()
	}

	httpStatus := fallbackStatus
	switch code {
	case codes.Unavailable:
		httpStatus = http.StatusServiceUnavailable
	case codes.DeadlineExceeded:
		httpStatus = http.StatusGatewayTimeout
	case codes.NotFound:
		httpStatus = http.StatusNotFound
	case codes.InvalidArgument:
		httpStatus = http.StatusBadRequest
	case codes.PermissionDenied:
		httpStatus = http.StatusForbidden
	case codes.AlreadyExists:
		httpStatus = http.StatusConflict
	case codes.Unauthenticated:
		httpStatus = http.StatusUnauthorized
	}

	if httpStatus >= 500 || code == codes.Unavailable || code == codes.DeadlineExceeded || code == codes.Internal || code == codes.Unknown {
		if httpStatus >= 500 {
			slog.Error("internal-bll workforce gRPC call failed",
				"downstream", "internal-bll",
				"operation", op,
				"grpc_code", code.String(),
				"http_status", httpStatus,
				"error", err,
			)
		} else {
			slog.Warn("internal-bll workforce gRPC call failed",
				"downstream", "internal-bll",
				"operation", op,
				"grpc_code", code.String(),
				"http_status", httpStatus,
				"error", err,
			)
		}
	}

	writeJSON(w, httpStatus, map[string]string{
		"code":    http.StatusText(httpStatus),
		"message": sanitizeWorkforceError(httpStatus, rawMsg),
	})
}

func writeError(w http.ResponseWriter, status int, message string) {
	if status >= 500 || containsSensitiveDetails(message) {
		if status >= 500 {
			slog.Error("workforce handler error",
				"downstream", "internal-bll",
				"http_status", status,
				"error", message,
			)
		} else {
			slog.Warn("workforce handler upstream error",
				"downstream", "internal-bll",
				"http_status", status,
				"error", message,
			)
		}
	}
	if status == http.StatusBadRequest && (strings.Contains(strings.ToLower(message), "code = unavailable") || strings.Contains(strings.ToLower(message), "connection refused")) {
		status = http.StatusServiceUnavailable
	}
	if status == http.StatusBadRequest && strings.Contains(strings.ToLower(message), "code = deadlineexceeded") {
		status = http.StatusGatewayTimeout
	}
	writeJSON(w, status, map[string]string{
		"code":    http.StatusText(status),
		"message": sanitizeWorkforceError(status, message),
	})
}
