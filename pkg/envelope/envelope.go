package envelope

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/trace"
)

// EventEnvelope standardizes event messaging across RabbitMQ and internal event brokers.
// It wraps arbitrary domain event payloads with distributed tracing metadata.
type EventEnvelope[T any] struct {
	EventID       string    `json:"event_id"`
	EventType     string    `json:"event_type"`
	OccurredAt    time.Time `json:"occurred_at"`
	CorrelationID string    `json:"correlation_id"`
	Payload       T         `json:"payload"`
}

// NewEventID returns a new time-ordered UUIDv7 event identifier, per the
// Event Protocol Standard.
func NewEventID() string {
	if id, err := uuid.NewV7(); err == nil {
		return id.String()
	}
	return uuid.NewString()
}

// CorrelationIDFromContext returns the W3C trace ID carried by ctx, or a
// fresh trace-ID-shaped value (32 hexadecimal characters) when no trace is
// present, so CorrelationID is never empty and always parses with
// trace.TraceIDFromHex.
func CorrelationIDFromContext(ctx context.Context) string {
	if ctx != nil {
		spanCtx := trace.SpanFromContext(ctx).SpanContext()
		if spanCtx.HasTraceID() {
			return spanCtx.TraceID().String()
		}
	}
	for {
		if id, err := trace.TraceIDFromHex(strings.ReplaceAll(NewEventID(), "-", "")); err == nil && id.IsValid() {
			return id.String()
		}
	}
}

// NewCompliantEventEnvelope builds an EventEnvelope with a UUIDv7 EventID,
// EventType equal to the publish topic, and a non-empty W3C CorrelationID
// (explicit value, else trace ID, else fresh trace-ID-shaped fallback).
func NewCompliantEventEnvelope[T any](ctx context.Context, topic, correlationID string, payload T) EventEnvelope[T] {
	if correlationID == "" {
		correlationID = CorrelationIDFromContext(ctx)
	}
	return EventEnvelope[T]{
		EventID:       NewEventID(),
		EventType:     topic,
		OccurredAt:    time.Now().UTC(),
		CorrelationID: correlationID,
		Payload:       payload,
	}
}

// PublishWithRetry invokes publish up to three times with backoff, logging
// the final failure (topic and event ID only, never payload contents)
// instead of discarding it.
func PublishWithRetry(logger *slog.Logger, topic, eventID string, publish func() error) {
	if logger == nil {
		logger = slog.Default()
	}
	var err error
	for attempt := 1; attempt <= 3; attempt++ {
		if err = publish(); err == nil {
			return
		}
		if attempt < 3 {
			time.Sleep(time.Duration(attempt) * 100 * time.Millisecond)
		}
	}
	logger.Error("event publish failed after retries", "topic", topic, "event_id", eventID, "error", err)
}

// NewEventEnvelope constructs a new EventEnvelope with a given ID, event type, correlation trace ID, and payload.
// If the context contains a trace ID and correlationID is empty, it uses the trace ID as the correlationID.
func NewEventEnvelope[T any](ctx context.Context, eventID, eventType, correlationID string, payload T) EventEnvelope[T] {
	if correlationID == "" && ctx != nil {
		spanCtx := trace.SpanFromContext(ctx).SpanContext()
		if spanCtx.HasTraceID() {
			correlationID = spanCtx.TraceID().String()
		}
	}
	return EventEnvelope[T]{
		EventID:       eventID,
		EventType:     eventType,
		OccurredAt:    time.Now().UTC(),
		CorrelationID: correlationID,
		Payload:       payload,
	}
}
