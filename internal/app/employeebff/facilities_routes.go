package employeebff

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/google/uuid"
	facilitiesv1 "github.com/orange-cat-investments/oci/pkg/gen/go/facilities/v1"
	internalbllv1 "github.com/orange-cat-investments/oci/pkg/gen/go/internal_bll/v1"
	opsv1 "github.com/orange-cat-investments/oci/pkg/gen/go/ops/v1"
	"github.com/orange-cat-investments/oci/pkg/session"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// RegisterFacilitiesRoutes mounts Facilities domain endpoints onto the Employee BFF mux.
// All business logic and domain persistence are delegated to the Tier 3 internal-bll over gRPC.
func (b *EmployeeBFF) RegisterFacilitiesRoutes(mux *http.ServeMux) {
	// Assets: List & Create
	listAssets := func(w http.ResponseWriter, r *http.Request) {
		if b.bllClient == nil {
			http.Error(w, "internal-bll unavailable", http.StatusServiceUnavailable)
			return
		}
		assetType := r.URL.Query().Get("asset_type")
		resp, err := b.bllClient.ListAssets(r.Context(), &facilitiesv1.ListAssetsRequest{Limit: 100, AssetType: assetType})
		if err != nil {
			b.handleGRPCError(w, "ListAssets", err, http.StatusInternalServerError)
			return
		}
		assets := resp.Assets
		if assets == nil {
			assets = []*facilitiesv1.HardwareAsset{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"items": assets,
			"total": len(assets),
		})
	}
	mux.HandleFunc("GET /facilities/assets", listAssets)
	mux.HandleFunc("GET /api/v1/facilities/assets", listAssets)

	createAsset := func(w http.ResponseWriter, r *http.Request) {
		if b.bllClient == nil {
			http.Error(w, "internal-bll unavailable", http.StatusServiceUnavailable)
			return
		}
		var req struct {
			SerialNumber       string `json:"serial_number"`
			AssetType          string `json:"asset_type"`
			Model              string `json:"model"`
			ZoneID             string `json:"zone_id"`
			AssignedTo         string `json:"assigned_to"`
			AssignedEmployeeID string `json:"assigned_employee_id"`
			Notes              string `json:"notes"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		resp, err := b.bllClient.CreateAsset(r.Context(), &facilitiesv1.CreateAssetRequest{
			SerialNumber: req.SerialNumber,
			AssetType:    req.AssetType,
			Model:        req.Model,
			ZoneID:       req.ZoneID,
		})
		if err != nil {
			b.handleGRPCError(w, "CreateAsset", err, http.StatusBadRequest)
			return
		}

		assigned := req.AssignedTo
		if assigned == "" {
			assigned = req.AssignedEmployeeID
		}

		respMap := map[string]any{
			"asset_id":      resp.Asset.AssetID,
			"serial_number": resp.Asset.SerialNumber,
			"asset_type":    resp.Asset.AssetType,
			"model":         resp.Asset.Model,
			"zone_id":       resp.Asset.ZoneID,
			"status":        resp.Asset.Status,
			"created_at":    resp.Asset.CreatedAt,
		}
		if assigned != "" {
			respMap["assigned_to"] = assigned
			respMap["assigned_employee_id"] = assigned
		}
		if req.Notes != "" {
			respMap["notes"] = req.Notes
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(respMap)
	}
	mux.HandleFunc("POST /facilities/assets", createAsset)
	mux.HandleFunc("POST /api/v1/facilities/assets", createAsset)

	// Asset Maintenance Ticket
	maintenanceHandler := func(w http.ResponseWriter, r *http.Request) {
		if b.bllClient == nil {
			http.Error(w, "internal-bll unavailable", http.StatusServiceUnavailable)
			return
		}
		assetID := r.PathValue("id")
		var req struct {
			Title          string `json:"title"`
			Description    string `json:"description"`
			Priority       string `json:"priority"`
			AuthorUsername string `json:"author_username"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		author := req.AuthorUsername
		if emp := session.EmployeeFromContext(r.Context()); emp != nil {
			if emp.EmployeeID != "" {
				author = emp.EmployeeID
			} else if emp.Name != "" {
				author = emp.Name
			}
		}
		if author == "" {
			author = "system"
		}

		tResp, err := b.bllClient.CreateTicket(r.Context(), &opsv1.CreateTicketRequest{
			ForgejoRepo:    "facilities/assets",
			Title:          req.Title,
			Body:           fmt.Sprintf("Asset %s maintenance: %s", assetID, req.Description),
			AuthorUsername: author,
			Severity:       req.Priority,
			Category:       "facilities",
		})
		if err != nil {
			b.handleGRPCError(w, "CreateTicket", err, http.StatusBadRequest)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(tResp.Ticket)
	}
	mux.HandleFunc("POST /facilities/assets/{id}/maintenance", maintenanceHandler)
	mux.HandleFunc("POST /api/v1/facilities/assets/{id}/maintenance", maintenanceHandler)

	// Offline Maintenance Logs Sync
	syncLogs := func(w http.ResponseWriter, r *http.Request) {
		if b.bllClient == nil {
			http.Error(w, "internal-bll unavailable", http.StatusServiceUnavailable)
			return
		}
		bodyBytes, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		type logEntry struct {
			ClientLogID   string `json:"client_log_id"`
			TicketID      string `json:"ticket_id"`
			AssetID       string `json:"asset_id"`
			QRCodeScanned string `json:"qr_code_scanned"`
			ActionTaken   string `json:"action_taken"`
			PerformedBy   string `json:"performed_by"`
			TechnicianID  string `json:"technician_id"`
			Notes         string `json:"notes"`
			Timestamp     string `json:"timestamp"`
			CreatedAt     string `json:"created_at"`
		}

		var entries []logEntry
		// Try parsing as JSON array
		if err := json.Unmarshal(bodyBytes, &entries); err != nil {
			// Fallback: try parsing as wrapped object {"logs": [...]}
			var req struct {
				Logs []logEntry `json:"logs"`
			}
			if err2 := json.Unmarshal(bodyBytes, &req); err2 != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			entries = req.Logs
		}

		var pbLogs []*facilitiesv1.MaintenanceLog
		var clearedTechCount, clearedTicketCount int
		for _, l := range entries {
			techID := strings.TrimSpace(l.PerformedBy)
			if techID == "" {
				techID = strings.TrimSpace(l.TechnicianID)
			}
			if techID != "" {
				if _, err := uuid.Parse(techID); err != nil {
					techID = ""
					clearedTechCount++
				}
			}
			ticketID := strings.TrimSpace(l.TicketID)
			if ticketID != "" {
				if _, err := uuid.Parse(ticketID); err != nil {
					ticketID = ""
					clearedTicketCount++
				}
			}
			syncedAt := l.Timestamp
			if syncedAt == "" {
				syncedAt = l.CreatedAt
			}
			qrCode := l.QRCodeScanned
			if qrCode == "" {
				qrCode = "QR-" + l.AssetID
			}
			pbLogs = append(pbLogs, &facilitiesv1.MaintenanceLog{
				LogID:         l.ClientLogID,
				TicketID:      ticketID,
				AssetID:       l.AssetID,
				QRCodeScanned: qrCode,
				ActionTaken:   l.ActionTaken,
				TechnicianID:  techID,
				Notes:         l.Notes,
				SyncedAt:      syncedAt,
			})
		}
		if clearedTechCount > 0 || clearedTicketCount > 0 {
			b.logger.Warn("cleared non-UUID identifiers in offline maintenance log sync",
				"cleared_technician_ids", clearedTechCount,
				"cleared_ticket_ids", clearedTicketCount,
			)
		}

		resp, err := b.bllClient.SyncOfflineLogs(r.Context(), &facilitiesv1.SyncOfflineLogsRequest{Logs: pbLogs})
		if err != nil {
			b.handleGRPCError(w, "SyncOfflineLogs", err, http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "success",
			"synced": resp.SyncedCount,
		})
	}
	mux.HandleFunc("POST /facilities/logs/sync", syncLogs)
	mux.HandleFunc("POST /api/v1/facilities/logs/sync", syncLogs)
	mux.HandleFunc("POST /facilities/sync/maintenance-logs", syncLogs)
	mux.HandleFunc("POST /api/v1/facilities/sync/maintenance-logs", syncLogs)

	// Firmware Releases
	listFirmware := func(w http.ResponseWriter, r *http.Request) {
		if b.bllClient == nil {
			http.Error(w, "internal-bll unavailable", http.StatusServiceUnavailable)
			return
		}
		deviceType := r.URL.Query().Get("device_type")
		resp, err := b.bllClient.ListFirmwareReleases(r.Context(), &facilitiesv1.ListFirmwareReleasesRequest{
			DeviceType: deviceType,
		})
		if err != nil {
			b.handleGRPCError(w, "ListFirmwareReleases", err, http.StatusInternalServerError)
			return
		}
		releases := resp.Releases
		if releases == nil {
			releases = []*facilitiesv1.FirmwareRelease{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"items": releases,
			"total": len(releases),
		})
	}
	mux.HandleFunc("GET /facilities/firmware/releases", listFirmware)
	mux.HandleFunc("GET /api/v1/facilities/firmware/releases", listFirmware)

	createFirmware := func(w http.ResponseWriter, r *http.Request) {
		if b.bllClient == nil {
			http.Error(w, "internal-bll unavailable", http.StatusServiceUnavailable)
			return
		}
		var req struct {
			ReleaseID       string `json:"release_id"`
			Version         string `json:"version"`
			TargetHardware  string `json:"target_hardware"`
			DeviceType      string `json:"device_type"`
			ChecksumSHA256  string `json:"checksum_sha256"`
			Checksum        string `json:"checksum"`
			BinaryURL       string `json:"binary_url"`
			FileURL         string `json:"file_url"`
			CosignSignature string `json:"cosign_signature"`
			Status          string `json:"status"`
			ReleaseNotes    string `json:"release_notes"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		deviceType := req.TargetHardware
		if deviceType == "" {
			deviceType = req.DeviceType
		}
		checksum := req.ChecksumSHA256
		if checksum == "" {
			checksum = req.Checksum
		}
		fileURL := req.BinaryURL
		if fileURL == "" {
			fileURL = req.FileURL
		}
		if fileURL == "" {
			fileURL = req.ReleaseID
		}
		relStatus := req.Status
		if relStatus == "" || relStatus == "available" {
			relStatus = "published"
		}
		resp, err := b.bllClient.CreateFirmwareRelease(r.Context(), &facilitiesv1.CreateFirmwareReleaseRequest{
			DeviceType:      deviceType,
			Version:         req.Version,
			FileURL:         fileURL,
			Checksum:        checksum,
			CosignSignature: req.CosignSignature,
			Status:          relStatus,
		})
		if err != nil {
			b.handleGRPCError(w, "CreateFirmwareRelease", err, http.StatusBadRequest)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(resp.Release)
	}
	mux.HandleFunc("POST /facilities/firmware/releases", createFirmware)
	mux.HandleFunc("POST /api/v1/facilities/firmware/releases", createFirmware)

	// OTA Jobs: Trigger & List
	triggerOTA := func(w http.ResponseWriter, r *http.Request) {
		if b.bllClient == nil {
			http.Error(w, "internal-bll unavailable", http.StatusServiceUnavailable)
			return
		}
		var req struct {
			ReleaseID string   `json:"release_id"`
			AssetIDs  []string `json:"asset_ids"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		resp, err := b.bllClient.TriggerOTARollout(r.Context(), &facilitiesv1.CreateOTAJobRequest{
			ReleaseID: req.ReleaseID,
			AssetIDs:  req.AssetIDs,
		})
		if err != nil {
			b.handleGRPCError(w, "TriggerOTARollout", err, http.StatusBadRequest)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "triggered",
			"jobs":   resp.Jobs,
		})
	}
	mux.HandleFunc("POST /facilities/ota/trigger", triggerOTA)
	mux.HandleFunc("POST /api/v1/facilities/ota/trigger", triggerOTA)

	listOTAJobs := func(w http.ResponseWriter, r *http.Request) {
		if b.bllClient == nil {
			http.Error(w, "internal-bll unavailable", http.StatusServiceUnavailable)
			return
		}
		assetID := r.URL.Query().Get("asset_id")
		status := r.URL.Query().Get("status")

		resp, err := b.bllClient.ListOTAJobs(r.Context(), &facilitiesv1.ListOTAJobsRequest{
			AssetID: assetID,
			Status:  status,
		})
		if err != nil {
			b.handleGRPCError(w, "ListOTAJobs", err, http.StatusInternalServerError)
			return
		}
		jobs := resp.Jobs
		if jobs == nil {
			jobs = []*facilitiesv1.DeviceOTAJob{}
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"items": jobs,
			"total": len(jobs),
		})
	}
	mux.HandleFunc("GET /facilities/ota/jobs", listOTAJobs)
	mux.HandleFunc("GET /api/v1/facilities/ota/jobs", listOTAJobs)

	listDeviceConnectivity := func(w http.ResponseWriter, r *http.Request) {
		if b.bllClient == nil {
			http.Error(w, "internal-bll unavailable", http.StatusServiceUnavailable)
			return
		}
		zoneID := r.URL.Query().Get("zone_id")
		resp, err := b.bllClient.ListDeviceConnectivity(r.Context(), &internalbllv1.ListDeviceConnectivityRequest{
			ZoneID: zoneID,
		})
		if err != nil {
			b.handleGRPCError(w, "ListDeviceConnectivity", err, http.StatusInternalServerError)
			return
		}
		items := resp.Assets
		if items == nil {
			items = []*facilitiesv1.AssetConnectivity{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"items": items,
			"total": len(items),
		})
	}
	sessionAuth := SessionAuthMiddleware(b.sessionStore)
	mux.Handle("GET /facilities/devices/connectivity", sessionAuth(http.HandlerFunc(listDeviceConnectivity)))
	mux.Handle("GET /api/v1/facilities/devices/connectivity", sessionAuth(http.HandlerFunc(listDeviceConnectivity)))
}

func containsSensitiveInternalError(msg string) bool {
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
	} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

func sanitizeEmployeeErrorMessage(code codes.Code, msg string) string {
	trimmed := strings.TrimSpace(msg)
	if trimmed != "" && !containsSensitiveInternalError(trimmed) {
		return trimmed
	}
	switch code {
	case codes.Unavailable:
		return "internal service temporarily unavailable"
	case codes.DeadlineExceeded:
		return "internal service request timed out"
	case codes.NotFound:
		return "resource not found"
	case codes.InvalidArgument:
		return "invalid request parameters"
	case codes.PermissionDenied:
		return "permission denied"
	case codes.Unauthenticated:
		return "authentication required"
	default:
		return "internal service error"
	}
}

func (b *EmployeeBFF) handleGRPCError(w http.ResponseWriter, op string, err error, fallbackStatus int) {
	logger := b.logger
	if logger == nil {
		logger = slog.Default()
	}
	st, ok := status.FromError(err)
	code := status.Code(err)
	rawMsg := err.Error()
	if ok && st.Message() != "" {
		rawMsg = st.Message()
	}

	var httpStatus int
	switch code {
	case codes.NotFound:
		httpStatus = http.StatusNotFound
	case codes.InvalidArgument:
		httpStatus = http.StatusBadRequest
	case codes.PermissionDenied:
		httpStatus = http.StatusForbidden
	case codes.Unauthenticated:
		httpStatus = http.StatusUnauthorized
	case codes.AlreadyExists:
		httpStatus = http.StatusConflict
	case codes.Unavailable:
		httpStatus = http.StatusServiceUnavailable
	case codes.DeadlineExceeded:
		httpStatus = http.StatusGatewayTimeout
	default:
		httpStatus = fallbackStatus
	}

	if httpStatus >= 500 || code == codes.Unavailable || code == codes.DeadlineExceeded || code == codes.Internal || code == codes.Unknown {
		logger.Error("internal-bll gRPC call failed",
			"downstream", "internal-bll",
			"operation", op,
			"grpc_code", code.String(),
			"http_status", httpStatus,
			"error", err,
		)
	}

	http.Error(w, sanitizeEmployeeErrorMessage(code, rawMsg), httpStatus)
}

func writeGRPCError(w http.ResponseWriter, err error) {
	(&EmployeeBFF{logger: slog.Default()}).handleGRPCError(w, "internal-bll", err, http.StatusInternalServerError)
}
