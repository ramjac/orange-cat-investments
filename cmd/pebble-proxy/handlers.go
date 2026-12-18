package main

import (
	"log/slog"
	"os"
	"sync"
	"time"

	internalbllv1 "github.com/orange-cat-investments/oci/pkg/gen/go/internal_bll/v1"
	opsv1 "github.com/orange-cat-investments/oci/pkg/gen/go/ops/v1"
)

const (
	alertCreatedAtTTL        = time.Hour
	maxAlertCreatedAtEntries = 512

	// alertDedupDefaultTTL keeps the alert-occurrence -> ticket mapping alive
	// well beyond Alertmanager's repeat interval so repeated deliveries of the
	// same firing alert reuse the original ticket.
	alertDedupDefaultTTL = 24 * time.Hour
	maxAlertDedupEntries = 1024
)

type alertCreatedAtEntry struct {
	createdAt time.Time
	expiresAt time.Time
}

type alertDedupEntry struct {
	ticket    *opsv1.ITTicket
	expiresAt time.Time
}

type GatewayHandler struct {
	bllClient        internalbllv1.InternalBLLServiceClient
	logger           *slog.Logger
	alertCreatedAtMu sync.RWMutex
	alertCreatedAt   map[string]alertCreatedAtEntry
	alertDedupMu     sync.Mutex
	alertDedup       map[string]alertDedupEntry
}

func NewGatewayHandler(bllClient internalbllv1.InternalBLLServiceClient, logger *slog.Logger) *GatewayHandler {
	if logger == nil {
		logger = slog.Default()
	}
	return &GatewayHandler{
		bllClient:      bllClient,
		logger:         logger,
		alertCreatedAt: make(map[string]alertCreatedAtEntry),
		alertDedup:     make(map[string]alertDedupEntry),
	}
}

func alertDedupTTL() time.Duration {
	if v := os.Getenv("ALERT_DEDUP_TTL"); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
	}
	return alertDedupDefaultTTL
}

// lookupDedupTicket returns the ticket previously created for an alert
// occurrence (e.g. "am-<fingerprint>"), if the mapping has not expired.
func (h *GatewayHandler) lookupDedupTicket(occurrenceID string) (*opsv1.ITTicket, bool) {
	if occurrenceID == "" {
		return nil, false
	}
	now := time.Now().UTC()
	h.alertDedupMu.Lock()
	defer h.alertDedupMu.Unlock()

	h.evictExpiredDedupLocked(now)
	entry, ok := h.alertDedup[occurrenceID]
	if !ok || !now.Before(entry.expiresAt) {
		return nil, false
	}
	return entry.ticket, true
}

// recordDedupTicket stores the ticket created for an alert occurrence so
// repeated deliveries can reuse it.
func (h *GatewayHandler) recordDedupTicket(occurrenceID string, ticket *opsv1.ITTicket) {
	if occurrenceID == "" || ticket == nil {
		return
	}
	now := time.Now().UTC()
	h.alertDedupMu.Lock()
	defer h.alertDedupMu.Unlock()

	if h.alertDedup == nil {
		h.alertDedup = make(map[string]alertDedupEntry)
	}
	h.evictExpiredDedupLocked(now)

	if _, exists := h.alertDedup[occurrenceID]; !exists {
		for len(h.alertDedup) >= maxAlertDedupEntries {
			var oldestID string
			var oldestExp time.Time
			first := true
			for id, entry := range h.alertDedup {
				if first || entry.expiresAt.Before(oldestExp) {
					oldestID = id
					oldestExp = entry.expiresAt
					first = false
				}
			}
			if oldestID == "" {
				break
			}
			delete(h.alertDedup, oldestID)
		}
	}

	h.alertDedup[occurrenceID] = alertDedupEntry{
		ticket:    ticket,
		expiresAt: now.Add(alertDedupTTL()),
	}
}

func (h *GatewayHandler) evictExpiredDedupLocked(now time.Time) {
	for id, entry := range h.alertDedup {
		if !now.Before(entry.expiresAt) {
			delete(h.alertDedup, id)
		}
	}
}

func (h *GatewayHandler) evictExpiredAlertsLocked(now time.Time) {
	for id, entry := range h.alertCreatedAt {
		if !now.Before(entry.expiresAt) {
			delete(h.alertCreatedAt, id)
		}
	}
}

func (h *GatewayHandler) recordAlertCreatedAt(ticketID string, createdAt time.Time) {
	if ticketID == "" || createdAt.IsZero() {
		return
	}
	now := time.Now().UTC()
	h.alertCreatedAtMu.Lock()
	defer h.alertCreatedAtMu.Unlock()

	if h.alertCreatedAt == nil {
		h.alertCreatedAt = make(map[string]alertCreatedAtEntry)
	}
	h.evictExpiredAlertsLocked(now)

	if _, exists := h.alertCreatedAt[ticketID]; !exists {
		for len(h.alertCreatedAt) >= maxAlertCreatedAtEntries {
			var oldestID string
			var oldestExp time.Time
			first := true
			for id, entry := range h.alertCreatedAt {
				if first || entry.expiresAt.Before(oldestExp) {
					oldestID = id
					oldestExp = entry.expiresAt
					first = false
				}
			}
			if oldestID == "" {
				break
			}
			delete(h.alertCreatedAt, oldestID)
		}
	}

	h.alertCreatedAt[ticketID] = alertCreatedAtEntry{
		createdAt: createdAt,
		expiresAt: now.Add(alertCreatedAtTTL),
	}
}

func (h *GatewayHandler) popAlertCreatedAt(ticketID string) (time.Time, bool) {
	if ticketID == "" {
		return time.Time{}, false
	}
	now := time.Now().UTC()
	h.alertCreatedAtMu.Lock()
	defer h.alertCreatedAtMu.Unlock()

	entry, ok := h.alertCreatedAt[ticketID]
	if ok {
		delete(h.alertCreatedAt, ticketID)
	}
	h.evictExpiredAlertsLocked(now)
	if !ok || !now.Before(entry.expiresAt) {
		return time.Time{}, false
	}
	return entry.createdAt, true
}

func (h *GatewayHandler) pruneInactiveAlerts(activeTicketIDs map[string]struct{}) {
	now := time.Now().UTC()
	h.alertCreatedAtMu.Lock()
	defer h.alertCreatedAtMu.Unlock()

	for id, entry := range h.alertCreatedAt {
		if !now.Before(entry.expiresAt) {
			delete(h.alertCreatedAt, id)
			continue
		}
		if _, active := activeTicketIDs[id]; !active {
			delete(h.alertCreatedAt, id)
		}
	}
}
