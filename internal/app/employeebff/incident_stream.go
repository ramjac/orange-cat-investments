package employeebff

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"
)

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

func firstNonEmptyIncidentField(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// sseEvent couples an SSE event type with its JSON payload so the broker can
// fan out distinct event streams (workplace incidents vs. infrastructure alerts).
type sseEvent struct {
	EventType string
	Payload   []byte
}

// IncidentBroker manages active SSE client connections and fans out incident events.
type IncidentBroker struct {
	mu      sync.RWMutex
	clients map[chan sseEvent]bool
	logger  *slog.Logger
}

// NewIncidentBroker creates an IncidentBroker instance.
func NewIncidentBroker(logger *slog.Logger) *IncidentBroker {
	if logger == nil {
		logger = slog.Default()
	}
	return &IncidentBroker{
		clients: make(map[chan sseEvent]bool),
		logger:  logger,
	}
}

// AddClient registers a new SSE client channel.
func (b *IncidentBroker) AddClient(ch chan sseEvent) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.clients[ch] = true
}

// RemoveClient unregisters and closes an SSE client channel.
func (b *IncidentBroker) RemoveClient(ch chan sseEvent) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.clients[ch]; ok {
		delete(b.clients, ch)
		close(ch)
	}
}

// ClientCount returns the number of active SSE clients.
func (b *IncidentBroker) ClientCount() int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return len(b.clients)
}

// Broadcast sends raw workplace incident JSON data to all active SSE subscribers.
func (b *IncidentBroker) Broadcast(msg []byte) {
	b.broadcast(sseEvent{EventType: "incident", Payload: msg})
}

// BroadcastInfraAlert sends an infrastructure alert payload to all active SSE
// subscribers as a distinct event type, keeping Alertmanager notifications out
// of the workplace incident stream.
func (b *IncidentBroker) BroadcastInfraAlert(payload []byte) {
	b.broadcast(sseEvent{EventType: "infrastructure_alert", Payload: payload})
}

func (b *IncidentBroker) broadcast(ev sseEvent) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	for ch := range b.clients {
		select {
		case ch <- ev:
		default:
			b.logger.Warn("dropping incident event for slow SSE client")
		}
	}
}

// HandleStream handles Server-Sent Events (SSE) connections from the Employee Web Portal.
func (b *IncidentBroker) HandleStream(w http.ResponseWriter, r *http.Request) {
	if _, ok := w.(http.Flusher); !ok {
		http.Error(w, `{"error":"streaming unsupported"}`, http.StatusInternalServerError)
		return
	}

	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.Header().Set("Access-Control-Allow-Origin", "*")

	clientChan := make(chan sseEvent, 16)
	b.AddClient(clientChan)
	defer b.RemoveClient(clientChan)

	// Send initial connected handshake event
	if _, err := fmt.Fprintf(w, "event: connected\ndata: {\"status\":\"connected\"}\n\n"); err != nil {
		return
	}
	if err := rc.Flush(); err != nil {
		return
	}

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-clientChan:
			if !ok {
				return
			}
			if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.EventType, ev.Payload); err != nil {
				return
			}
			if err := rc.Flush(); err != nil {
				return
			}
		}
	}
}

// HandleBroadcast receives incoming incident alerts and fans them out to active SSE clients.
func (b *IncidentBroker) HandleBroadcast(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	body, err := io.ReadAll(r.Body)
	if err != nil || len(body) == 0 {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"error": "invalid or empty incident payload",
		})
		return
	}

	var jsonCheck any
	if err := json.Unmarshal(body, &jsonCheck); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"error": "malformed JSON incident payload",
		})
		return
	}

	var amPayload alertmanagerWebhookPayload
	if err := json.Unmarshal(body, &amPayload); err == nil && (len(amPayload.Alerts) > 0 || (amPayload.Version != "" && amPayload.Alerts != nil)) {
		processed := 0
		for _, a := range amPayload.Alerts {
			alertStatus := strings.ToLower(strings.TrimSpace(a.Status))
			if alertStatus != "firing" && alertStatus != "resolved" {
				continue
			}
			incidentID := "am-" + firstNonEmptyIncidentField(a.Fingerprint, a.Labels["alertname"], fmt.Sprintf("%d", time.Now().UnixNano()))
			incident := map[string]any{
				"incident_id": incidentID,
				"title":       firstNonEmptyIncidentField(a.Annotations["summary"], a.Labels["alertname"], "Prometheus Alert Firing"),
				"category":    "infrastructure_alert",
				"severity":    firstNonEmptyIncidentField(a.Labels["severity"], "critical"),
				"room_zone":   firstNonEmptyIncidentField(a.Labels["namespace"], a.Labels["tier"], "monitoring"),
				"status":      alertStatus,
				"description": firstNonEmptyIncidentField(a.Annotations["description"], a.Annotations["summary"], "Automated Alertmanager alert"),
			}
			if encoded, mErr := json.Marshal(incident); mErr == nil {
				b.BroadcastInfraAlert(encoded)
				processed++
			}
		}
		b.logger.Info("processed Alertmanager webhook for SSE clients", "alerts_processed", processed, "client_count", b.ClientCount())
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":           "broadcasted",
			"alerts_processed": processed,
			"client_count":     b.ClientCount(),
		})
		return
	}

	compactBody := &bytes.Buffer{}
	if err := json.Compact(compactBody, body); err == nil {
		body = compactBody.Bytes()
	}

	b.Broadcast(body)
	b.logger.Info("broadcasted workplace incident to SSE clients", "client_count", b.ClientCount())

	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":       "broadcasted",
		"client_count": b.ClientCount(),
	})
}
