package envelope

import (
	"errors"
	"log/slog"
	"net/url"
	"sync"
	"time"

	"github.com/ThreeDotsLabs/watermill"
	"github.com/ThreeDotsLabs/watermill-amqp/v2/pkg/amqp"
	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/ThreeDotsLabs/watermill/pubsub/gochannel"
)

// amqpReconnectInterval is how often a publisher that fell back to GoChannel
// retries the AMQP dial while the broker is unreachable.
const amqpReconnectInterval = 10 * time.Second

// ErrPublisherClosed is returned by the reconnecting fallback publisher after
// Close has been called.
var ErrPublisherClosed = errors.New("envelope: publisher closed")

// redactAMQPURL strips userinfo credentials from an AMQP URL so it is safe
// to log: configured broker URLs embed the RabbitMQ username and password
// (CWE-532). Only the scheme and host:port are retained; an unparseable URL
// is reported as fully redacted.
func redactAMQPURL(rawURL string) string {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return "[redacted]"
	}
	if parsed.User != nil {
		parsed.User = nil
	}
	return parsed.String()
}

// PubSub combines Watermill Publisher and Subscriber interfaces.
type PubSub interface {
	message.Publisher
	message.Subscriber
}

// NewPublisherWithFallback returns a durable AMQP publisher when amqpURL is configured and reachable,
// or falls back to an in-memory GoChannel publisher.
//
// When the initial AMQP dial fails (e.g. the broker is still starting up), the
// returned publisher keeps retrying the dial in the background and switches
// over to the durable AMQP publisher as soon as the broker becomes reachable.
// A one-shot fallback would otherwise silently drop every event published by
// the process for its entire lifetime, even after RabbitMQ recovers.
func NewPublisherWithFallback(amqpURL string, logger *slog.Logger) message.Publisher {
	if logger == nil {
		logger = slog.Default()
	}
	wmLogger := watermill.NewStdLogger(false, false)
	if amqpURL != "" {
		amqpConfig := amqp.NewDurableQueueConfig(amqpURL)
		pub, err := amqp.NewPublisher(amqpConfig, wmLogger)
		if err == nil {
			logger.Info("connected to RabbitMQ event bus", "url", redactAMQPURL(amqpURL))
			return NewPublisherWithTracing(pub)
		}
		logger.Warn("failed to connect to RabbitMQ, falling back to GoChannel; retrying in background",
			"error", err, "retry_interval", amqpReconnectInterval)
		return NewPublisherWithTracing(newReconnectingPublisher(amqpURL, logger))
	}
	return NewPublisherWithTracing(gochannel.NewGoChannel(gochannel.Config{}, wmLogger))
}

// reconnectingPublisher delegates to an in-memory GoChannel while the AMQP
// broker is unreachable and retries the dial in the background. When the
// broker becomes reachable it atomically switches over to the durable AMQP
// publisher so subsequent events reach RabbitMQ subscribers. Events published
// during the outage window are not buffered; the transactional outbox remains
// the durable path for financial events.
type reconnectingPublisher struct {
	amqpURL string
	logger  *slog.Logger

	mu      sync.Mutex
	current message.Publisher
	closed  bool

	dialFn            func(amqpURL string, logger *slog.Logger) (message.Publisher, error)
	reconnectInterval time.Duration
	done              chan struct{}
}

func newReconnectingPublisher(amqpURL string, logger *slog.Logger) *reconnectingPublisher {
	wmLogger := watermill.NewStdLogger(false, false)
	p := &reconnectingPublisher{
		amqpURL:           amqpURL,
		logger:            logger,
		current:           gochannel.NewGoChannel(gochannel.Config{}, wmLogger),
		dialFn:            dialAMQPPublisher,
		reconnectInterval: amqpReconnectInterval,
		done:              make(chan struct{}),
	}
	go p.reconnectLoop()
	return p
}

func dialAMQPPublisher(amqpURL string, _ *slog.Logger) (message.Publisher, error) {
	amqpConfig := amqp.NewDurableQueueConfig(amqpURL)
	return amqp.NewPublisher(amqpConfig, watermill.NewStdLogger(false, false))
}

func (p *reconnectingPublisher) reconnectLoop() {
	ticker := time.NewTicker(p.reconnectInterval)
	defer ticker.Stop()
	for {
		select {
		case <-p.done:
			return
		case <-ticker.C:
			pub, err := p.dialFn(p.amqpURL, p.logger)
			if err != nil {
				continue
			}
			p.mu.Lock()
			if p.closed {
				p.mu.Unlock()
				_ = pub.Close()
				return
			}
			p.current = pub
			p.mu.Unlock()
			p.logger.Info("RabbitMQ event bus reachable; fallback publisher switched to durable AMQP",
				"url", redactAMQPURL(p.amqpURL))
			return
		}
	}
}

// Publish forwards to the current publisher: the in-memory GoChannel while the
// broker is unreachable, the durable AMQP publisher once it recovers.
func (p *reconnectingPublisher) Publish(topic string, messages ...*message.Message) error {
	p.mu.Lock()
	pub := p.current
	closed := p.closed
	p.mu.Unlock()
	if closed {
		return ErrPublisherClosed
	}
	return pub.Publish(topic, messages...)
}

// Close stops the background reconnect loop and closes the current publisher.
func (p *reconnectingPublisher) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil
	}
	p.closed = true
	close(p.done)
	return p.current.Close()
}

// NewPubSubWithFallback returns a durable AMQP PubSub when amqpURL is configured and reachable,
// or falls back to an in-memory GoChannel.
func NewPubSubWithFallback(amqpURL string, logger *slog.Logger) (message.Publisher, message.Subscriber) {
	if logger == nil {
		logger = slog.Default()
	}
	wmLogger := watermill.NewStdLogger(false, false)
	if amqpURL != "" {
		amqpConfig := amqp.NewDurableQueueConfig(amqpURL)
		pub, pubErr := amqp.NewPublisher(amqpConfig, wmLogger)
		sub, subErr := amqp.NewSubscriber(amqpConfig, wmLogger)
		if pubErr == nil && subErr == nil {
			logger.Info("connected worker to RabbitMQ event bus", "url", redactAMQPURL(amqpURL))
			return NewPublisherWithTracing(pub), sub
		}
		logger.Warn("failed to connect to RabbitMQ, falling back to GoChannel", "pub_err", pubErr, "sub_err", subErr)
	}
	ch := gochannel.NewGoChannel(gochannel.Config{Persistent: true}, wmLogger)
	return NewPublisherWithTracing(ch), ch
}
