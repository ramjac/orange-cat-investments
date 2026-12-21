package envelope_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/orange-cat-investments/oci/pkg/envelope"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewCompliantEventEnvelope(t *testing.T) {
	evt := envelope.NewCompliantEventEnvelope(context.Background(), "events.workforce.timesheet_approved.v1", "", map[string]string{"id": "1"})
	parsed, err := uuid.Parse(evt.EventID)
	require.NoError(t, err)
	assert.Equal(t, uuid.Version(7), parsed.Version())
	assert.Equal(t, "events.workforce.timesheet_approved.v1", evt.EventType)
	assert.NotEmpty(t, evt.CorrelationID)
	assert.False(t, evt.OccurredAt.IsZero())

	explicit := envelope.NewCompliantEventEnvelope[map[string]string](context.Background(), "events.x.v1", "corr-explicit", nil)
	assert.Equal(t, "corr-explicit", explicit.CorrelationID)
}
