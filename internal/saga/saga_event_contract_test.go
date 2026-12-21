package saga

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/orange-cat-investments/oci/internal/repository/workforce"
	wfService "github.com/orange-cat-investments/oci/internal/service/workforce"
	envelope "github.com/orange-cat-investments/oci/pkg/envelope"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type recordingSagaPublisher struct {
	mu      sync.Mutex
	topic   string
	payload []byte
	count   int
	ctxVal  any
}

func (p *recordingSagaPublisher) Close() error { return nil }

func (p *recordingSagaPublisher) Publish(topic string, msgs ...*message.Message) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, m := range msgs {
		if topic == p.topic {
			p.payload = append([]byte(nil), m.Payload...)
			p.ctxVal = m.Context().Value(sagaCtxKey{})
			p.count++
		}
	}
	return nil
}

// TestOnboardingSaga_PublishesTopicContractPayload verifies that the saga
// emits the topic's producer contract (EmployeeOnboardedPayload) with the
// verified registration contact, rather than the OnboardingResult aggregate
// that carries no recipient fields.
type sagaCtxKey struct{}

func TestOnboardingSaga_PublishesTopicContractPayload(t *testing.T) {
	repo := workforce.NewMockRepository()
	wfSvc := wfService.NewService(repo)
	pub := &recordingSagaPublisher{topic: "events.workforce.employee_onboarded.v1"}
	saga := NewOnboardingSaga(wfSvc, pub, nil)

	req := OnboardingRequest{
		EmployeeID:   "emp-contract-rick",
		EmployeeType: "human",
		FirstName:    "Rick",
		LastName:     "Newhire",
		Email:        "rick.newhire@oci.local",
		RoleTitle:    "Junior Operations Associate",
		Department:   "Workforce Operations",
	}
	res, err := saga.Execute(context.WithValue(context.Background(), sagaCtxKey{}, "trace-marker"), req)
	require.NoError(t, err)
	assert.Equal(t, "onboarding", res.Status)

	require.Equal(t, 1, pub.count, "saga must publish the employee_onboarded event")
	assert.Equal(t, "trace-marker", pub.ctxVal, "published message must carry Execute's context for trace propagation")

	var env EventEnvelope[envelope.EmployeeOnboardedPayload]
	require.NoError(t, json.Unmarshal(pub.payload, &env))
	assert.Equal(t, "events.workforce.employee_onboarded.v1", env.EventType)
	assert.Equal(t, res.EmployeeID, env.Payload.EmployeeID)
	assert.Equal(t, "human", env.Payload.EmployeeType)
	assert.Equal(t, "Rick", env.Payload.FirstName)
	assert.Equal(t, "rick.newhire@oci.local", env.Payload.Email)

	// The event must be consumable by the worker's notification handler.
	var workerEnv struct {
		Payload envelope.EmployeeOnboardedPayload `json:"payload"`
	}
	require.NoError(t, json.Unmarshal(pub.payload, &workerEnv))
	assert.Equal(t, "rick.newhire@oci.local", workerEnv.Payload.Email)
}
