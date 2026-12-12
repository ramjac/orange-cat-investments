package envelope

import (
	"errors"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill"
	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/ThreeDotsLabs/watermill/pubsub/gochannel"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeAMQPPublisher struct {
	mu     sync.Mutex
	topics []string
	closed bool
}

func (f *fakeAMQPPublisher) Publish(topic string, _ ...*message.Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.topics = append(f.topics, topic)
	return nil
}

func (f *fakeAMQPPublisher) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	return nil
}

func (f *fakeAMQPPublisher) publishedTopics() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.topics...)
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func newTestReconnectingPublisher(dialFn func(string, *slog.Logger) (message.Publisher, error)) *reconnectingPublisher {
	wmLogger := watermill.NewStdLogger(false, false)
	p := &reconnectingPublisher{
		amqpURL:           "amqp://broker.invalid:5672/",
		logger:            discardLogger(),
		current:           gochannel.NewGoChannel(gochannel.Config{}, wmLogger),
		dialFn:            dialFn,
		reconnectInterval: 5 * time.Millisecond,
		done:              make(chan struct{}),
	}
	go p.reconnectLoop()
	return p
}

// TestReconnectingPublisherSwitchesToAMQPWhenBrokerRecovers covers the
// production incident where a service started while RabbitMQ was still
// booting: the one-shot GoChannel fallback silently dropped every event for
// the lifetime of the process. The fallback must keep retrying and route
// subsequent publishes to the durable broker once it becomes reachable.
func TestReconnectingPublisherSwitchesToAMQPWhenBrokerRecovers(t *testing.T) {
	var attempts atomic.Int32
	fake := &fakeAMQPPublisher{}
	p := newTestReconnectingPublisher(func(string, *slog.Logger) (message.Publisher, error) {
		if attempts.Add(1) <= 2 {
			return nil, errors.New("connect: connection refused")
		}
		return fake, nil
	})
	defer func() { _ = p.Close() }()

	// While the broker is down, publishes are accepted via the in-memory
	// fallback (no error, no panic).
	err := p.Publish("events.test.fallback", message.NewMessage("m1", []byte("payload")))
	require.NoError(t, err)

	// Once the recovered broker is wired in, publishes reach it.
	deadline := time.Now().Add(3 * time.Second)
	var reached bool
	for time.Now().Before(deadline) {
		_ = p.Publish("events.test.recovered", message.NewMessage("m2", []byte("payload")))
		if len(fake.publishedTopics()) > 0 {
			reached = true
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	require.True(t, reached, "publishes never reached the recovered AMQP publisher")
	assert.Equal(t, []string{"events.test.recovered"}, fake.publishedTopics())
	require.GreaterOrEqual(t, attempts.Load(), int32(3))
}

// TestReconnectingPublisherStaysOnGoChannelWhileBrokerDown verifies the
// fallback keeps accepting publishes (in-memory) and never swaps in a broken
// publisher while every dial attempt fails.
func TestReconnectingPublisherStaysOnGoChannelWhileBrokerDown(t *testing.T) {
	var attempts atomic.Int32
	p := newTestReconnectingPublisher(func(string, *slog.Logger) (message.Publisher, error) {
		attempts.Add(1)
		return nil, errors.New("connect: connection refused")
	})

	for i := range 20 {
		err := p.Publish("events.test.down", message.NewMessage("m", []byte("x")))
		require.NoError(t, err, "publish %d during broker outage", i)
	}
	require.Eventually(t, func() bool { return attempts.Load() >= 2 }, 3*time.Second, 5*time.Millisecond,
		"retry loop should keep dialing while the broker is down")

	p.mu.Lock()
	assert.NotNil(t, p.current)
	p.mu.Unlock()

	require.NoError(t, p.Close())
}

// TestReconnectingPublisherCloseIsIdempotentAndFinal verifies Close stops the
// reconnect loop, is safe to call repeatedly, and Publish fails closed after
// Close.
func TestReconnectingPublisherCloseIsIdempotentAndFinal(t *testing.T) {
	fake := &fakeAMQPPublisher{}
	p := newTestReconnectingPublisher(func(string, *slog.Logger) (message.Publisher, error) {
		return fake, nil
	})

	require.NoError(t, p.Close())
	require.NoError(t, p.Close(), "second Close must be a no-op")

	err := p.Publish("events.test.after-close", message.NewMessage("m", []byte("x")))
	assert.ErrorIs(t, err, ErrPublisherClosed)
}