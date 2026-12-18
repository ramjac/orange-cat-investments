package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	opsv1 "github.com/orange-cat-investments/oci/pkg/gen/go/ops/v1"
	"github.com/orange-cat-investments/oci/pkg/pebble"
	"github.com/orange-cat-investments/oci/pkg/telemetry"
)

func (h *GatewayHandler) Healthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"status":"ok","service":"pebble-proxy"}`))
}

func (h *GatewayHandler) GetAlerts(w http.ResponseWriter, r *http.Request) {
	if h.bllClient == nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`[]`))
		return
	}

	res, err := h.bllClient.ListAlerts(r.Context(), &opsv1.ListAlertsRequest{
		UnacknowledgedOnly: true,
	})
	if err != nil {
		h.logger.Error("failed to list alerts from internal-bll", "error", err)
		http.Error(w, `{"error":"failed to list alerts"}`, http.StatusInternalServerError)
		return
	}

	alerts := res.Alerts
	activeTicketIDs := make(map[string]struct{}, len(alerts))
	payloads := make([]*pebble.PebbleAlertPayload, 0, len(alerts))
	for _, a := range alerts {
		priority := "HIGH"
		sev := strings.ToLower(a.Severity)
		if sev == "urgent" || sev == "critical" {
			priority = "CRITICAL"
		} else if sev == "low" {
			priority = "LOW"
		}

		createdAt := time.Now().UTC()
		if a.CreatedAt != "" {
			if t, err := time.Parse(time.RFC3339, a.CreatedAt); err == nil {
				createdAt = t
			}
		}
		if a.TicketID != "" {
			activeTicketIDs[a.TicketID] = struct{}{}
		}
		h.recordAlertCreatedAt(a.TicketID, createdAt)

		dict := map[uint32]string{
			pebble.PebbleKeyCmd:       "1",
			pebble.PebbleKeyTicketID:  a.TicketID,
			pebble.PebbleKeyTitle:     a.Title,
			pebble.PebbleKeyBody:      a.Body,
			pebble.PebbleKeyPriority:  priority,
			pebble.PebbleKeyAuthor:    a.Author,
			pebble.PebbleKeyTimestamp: createdAt.Format(time.RFC3339),
		}

		payloads = append(payloads, &pebble.PebbleAlertPayload{
			TicketID:       a.TicketID,
			Title:          a.Title,
			Priority:       priority,
			Body:           a.Body,
			Author:         a.Author,
			CreatedAt:      createdAt,
			AppMessageDict: dict,
		})
	}
	h.pruneInactiveAlerts(activeTicketIDs)

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(payloads)
}

func (h *GatewayHandler) SubmitAck(w http.ResponseWriter, r *http.Request) {
	var req pebble.PebbleAckRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request body: "+err.Error(), http.StatusBadRequest)
		return
	}

	if req.TicketID == "" {
		http.Error(w, "ticket_id is required for Pebble ACK", http.StatusBadRequest)
		return
	}

	ackBy := req.AcknowledgedBy
	if ackBy == "" {
		if req.WatchID != "" {
			ackBy = req.WatchID
		} else if req.DeviceID != "" {
			ackBy = req.DeviceID
		} else if onCall := os.Getenv("DEFAULT_ON_CALL_ENGINEER"); onCall != "" {
			ackBy = onCall
		} else {
			ackBy = "emp-oncall-engineer"
		}
	}

	if h.bllClient == nil {
		http.Error(w, "internal-bll client unavailable", http.StatusServiceUnavailable)
		return
	}

	createdAt, hasCreatedAt := h.popAlertCreatedAt(req.TicketID)
	if !hasCreatedAt {
		if listRes, listErr := h.bllClient.ListAlerts(r.Context(), &opsv1.ListAlertsRequest{
			UnacknowledgedOnly: true,
		}); listErr == nil && listRes != nil {
			for _, a := range listRes.Alerts {
				if a.TicketID == req.TicketID && a.CreatedAt != "" {
					if t, parseErr := time.Parse(time.RFC3339, a.CreatedAt); parseErr == nil {
						createdAt = t
						hasCreatedAt = true
					}
					break
				}
			}
		}
	}

	res, err := h.bllClient.AcknowledgeAlert(r.Context(), &opsv1.AcknowledgeAlertRequest{
		AlertID:        req.TicketID,
		AcknowledgedBy: ackBy,
		WatchID:        req.WatchID,
		DeviceID:       req.DeviceID,
		ButtonID:       int32(req.ButtonID),
	})
	if err != nil {
		h.logger.Error("failed to acknowledge alert via internal-bll", "error", err)
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	ackTime := time.Now().UTC()
	if res.AcknowledgedAt != "" {
		if t, err := time.Parse(time.RFC3339, res.AcknowledgedAt); err == nil {
			ackTime = t
		}
	}

	if hasCreatedAt && !createdAt.IsZero() {
		mttaSec := ackTime.Sub(createdAt).Seconds()
		if mttaSec < 0 {
			mttaSec = 0
		}
		telemetry.RecordPebbleMTTA(r.Context(), mttaSec)
	}

	resp := &pebble.PebbleAckResponse{
		TicketID:       res.AlertID,
		State:          res.State,
		AcknowledgedAt: ackTime,
		AcknowledgedBy: res.AcknowledgedBy,
		StatusMessage:  res.StatusMessage,
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(resp)
}

type incidentBroadcastRequest struct {
	IncidentID  string `json:"incident_id"`
	Title       string `json:"title"`
	Category    string `json:"category"`
	Severity    string `json:"severity"`
	RoomZone    string `json:"room_zone"`
	Description string `json:"description"`
}

type alertmanagerWebhookPayload struct {
	Version string `json:"version"`
	Status  string `json:"status"`
	Alerts  []struct {
		Status      string            `json:"status"`
		Labels      map[string]string `json:"labels"`
		Annotations map[string]string `json:"annotations"`
		Fingerprint string            `json:"fingerprint"`
	} `json:"alerts"`
}

func firstNonEmptyAlertField(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func (h *GatewayHandler) createIncidentAlertAndTicket(r *http.Request, req incidentBroadcastRequest) (*opsv1.ITTicket, error) {
	// Repeated deliveries of the same alert occurrence (Alertmanager group
	// updates, webhook retries, repeat-interval re-fires) must reuse the
	// original ticket instead of opening another urgent one.
	if req.IncidentID != "" {
		if existing, ok := h.lookupDedupTicket(req.IncidentID); ok {
			h.logger.Info("reusing existing ticket for repeated alert occurrence delivery", "incident_id", req.IncidentID, "ticket_id", existing.TicketID)
			return existing, nil
		}
		if recovered, ok := h.findExistingTicketForOccurrence(r.Context(), req.IncidentID); ok {
			h.recordDedupTicket(req.IncidentID, recovered)
			h.logger.Info("recovered alert occurrence ticket mapping from persistent ticket store", "incident_id", req.IncidentID, "ticket_id", recovered.TicketID)
			return recovered, nil
		}
	}

	ticketID := req.IncidentID
	if ticketID == "" {
		ticketID = fmt.Sprintf("inc-%d", time.Now().UnixNano())
	}

	var title string
	if req.RoomZone != "" {
		title = fmt.Sprintf("🚨 %s (%s)", req.Title, req.RoomZone)
	} else {
		title = fmt.Sprintf("🚨 %s", req.Title)
	}

	severity := req.Severity
	if severity == "" {
		severity = "critical"
	}

	ticketCategory := "habitat"
	if req.Category == "unauthorized_treat" {
		ticketCategory = "general"
	} else if req.Category == "software" || req.Category == "hardware" || req.Category == "trading" {
		ticketCategory = req.Category
	}

	desc := req.Description
	if req.IncidentID != "" {
		desc = fmt.Sprintf("[Workforce Incident ID: %s] %s", req.IncidentID, req.Description)
	}

	h.recordAlertCreatedAt(ticketID, time.Now().UTC())
	_, _ = h.bllClient.CreateAlert(r.Context(), &opsv1.CreateAlertRequest{
		TicketID: ticketID,
		Title:    title,
		Severity: severity,
		RoomZone: req.RoomZone,
	})

	ticketResp, err := h.bllClient.CreateTicket(r.Context(), &opsv1.CreateTicketRequest{
		Title:          title,
		Body:           desc,
		Severity:       severity,
		Category:       ticketCategory,
		Source:         "system",
		AuthorUsername: "incident-pipeline",
		IsUrgent:       true,
	})
	if err != nil {
		return nil, err
	}

	created := ticketResp.Ticket
	if created == nil {
		created = &opsv1.ITTicket{
			TicketID:       ticketID,
			Title:          title,
			Body:           desc,
			State:          "open",
			Severity:       severity,
			Category:       ticketCategory,
			Source:         "system",
			AuthorUsername: "incident-pipeline",
			IsUrgent:       true,
			CreatedAt:      time.Now().UTC().Format(time.RFC3339),
			UpdatedAt:      time.Now().UTC().Format(time.RFC3339),
		}
	} else if created.TicketID == "" {
		created.TicketID = ticketID
	}

	h.recordDedupTicket(req.IncidentID, created)
	h.logger.Info("registered workplace incident alert for Pebble wearable push", "ticket_id", created.TicketID, "severity", severity)
	return created, nil
}

// findExistingTicketForOccurrence is the persistent fallback for the in-process
// occurrence -> ticket mapping (for example after a gateway restart). It scans
// recent system-created tickets for the occurrence marker embedded in the
// ticket body and returns the first match.
func (h *GatewayHandler) findExistingTicketForOccurrence(ctx context.Context, occurrenceID string) (*opsv1.ITTicket, bool) {
	if h.bllClient == nil {
		return nil, false
	}
	res, err := h.bllClient.ListTickets(ctx, &opsv1.ListTicketsRequest{Source: "system", Limit: 100})
	if err != nil || res == nil {
		if err != nil {
			h.logger.Warn("persistent alert occurrence lookup failed", "incident_id", occurrenceID, "error", err)
		}
		return nil, false
	}
	marker := fmt.Sprintf("[Workforce Incident ID: %s]", occurrenceID)
	for _, t := range res.Tickets {
		if t != nil && t.Body != "" && strings.Contains(t.Body, marker) {
			return t, true
		}
	}
	return nil, false
}

func (h *GatewayHandler) HandleIncidentBroadcast(w http.ResponseWriter, r *http.Request) {
	bodyBytes, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil || len(bodyBytes) == 0 {
		http.Error(w, `{"error":"invalid incident payload"}`, http.StatusBadRequest)
		return
	}

	if h.bllClient == nil {
		http.Error(w, "internal-bll client unavailable", http.StatusServiceUnavailable)
		return
	}

	var amPayload alertmanagerWebhookPayload
	if err := json.Unmarshal(bodyBytes, &amPayload); err == nil && (len(amPayload.Alerts) > 0 || (amPayload.Version != "" && amPayload.Alerts != nil)) {
		var lastCreated *opsv1.ITTicket
		firingCount := 0
		for _, a := range amPayload.Alerts {
			if strings.ToLower(strings.TrimSpace(a.Status)) != "firing" {
				continue
			}
			incidentReq := incidentBroadcastRequest{
				IncidentID:  "am-" + firstNonEmptyAlertField(a.Fingerprint, a.Labels["alertname"], fmt.Sprintf("%d", time.Now().UnixNano())),
				Title:       firstNonEmptyAlertField(a.Annotations["summary"], a.Labels["alertname"], "Prometheus Alert Firing"),
				Category:    "software",
				Severity:    firstNonEmptyAlertField(a.Labels["severity"], "critical"),
				RoomZone:    firstNonEmptyAlertField(a.Labels["namespace"], a.Labels["tier"], "monitoring"),
				Description: firstNonEmptyAlertField(a.Annotations["description"], a.Annotations["summary"], "Automated Alertmanager alert"),
			}
			created, createErr := h.createIncidentAlertAndTicket(r, incidentReq)
			if createErr != nil {
				h.logger.Error("failed to create alertmanager incident alert ticket for pebble", "error", createErr)
				http.Error(w, `{"error":"failed to create incident alert"}`, http.StatusInternalServerError)
				return
			}
			lastCreated = created
			firingCount++
		}
		w.Header().Set("Content-Type", "application/json")
		if firingCount == 0 {
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ignored_resolved", "alerts_processed": 0})
			return
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(lastCreated)
		return
	}

	var req incidentBroadcastRequest
	if err := json.Unmarshal(bodyBytes, &req); err != nil {
		http.Error(w, `{"error":"invalid incident payload"}`, http.StatusBadRequest)
		return
	}

	created, err := h.createIncidentAlertAndTicket(r, req)
	if err != nil {
		h.logger.Error("failed to create incident alert ticket for pebble", "error", err)
		http.Error(w, `{"error":"failed to create incident alert"}`, http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(created)
}

func requireServiceAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		expectedKey := os.Getenv("INTERNAL_SERVICE_KEY")
		if expectedKey == "" {
			expectedKey = "oci-internal-service-secret"
		}
		token := r.Header.Get("X-Internal-Service-Key")
		if token == "" {
			authHeader := r.Header.Get("Authorization")
			if strings.HasPrefix(authHeader, "Bearer ") {
				token = strings.TrimPrefix(authHeader, "Bearer ")
			}
		}
		if token != expectedKey {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"error": "unauthorized: valid internal service key required",
			})
			return
		}
		next(w, r)
	}
}
