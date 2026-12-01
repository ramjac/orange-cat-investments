package customerbll

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	coreinvestv1 "github.com/orange-cat-investments/oci/pkg/gen/go/core_invest/v1"
	customerbllv1 "github.com/orange-cat-investments/oci/pkg/gen/go/customer_bll/v1"
	envelope "github.com/orange-cat-investments/oci/pkg/envelope"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/ThreeDotsLabs/watermill/message"
	"google.golang.org/grpc/metadata"
)

// recordingPublisher captures published topics and payloads for assertions.
type recordingPublisher struct {
	mu     sync.Mutex
	topic  string
	payload []byte
	count  int
}

func (p *recordingPublisher) Close() error { return nil }

func (p *recordingPublisher) Publish(topic string, msgs ...*message.Message) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, m := range msgs {
		if topic == p.topic {
			p.payload = append([]byte(nil), m.Payload...)
			p.count++
		}
	}
	return nil
}

// stubCITradeClient serves an active portfolio and records orders with the
// configured execution status, emulating the domain-client execution path.
type stubCITradeClient struct {
	coreinvestv1.CoreInvestServiceClient
	orderStatus string
}

func (c *stubCITradeClient) GetPortfolio(_ context.Context, in *coreinvestv1.GetPortfolioRequest) (*coreinvestv1.GetPortfolioResponse, error) {
	return &coreinvestv1.GetPortfolioResponse{
		Portfolio: &coreinvestv1.Portfolio{
			PortfolioID:    in.PortfolioID,
			Status:         "active",
			CashBalanceUSD: 1_000_000_000,
		},
	}, nil
}

func (c *stubCITradeClient) CreateOrder(_ context.Context, in *coreinvestv1.CreateOrderRequest) (*coreinvestv1.CreateOrderResponse, error) {
	return &coreinvestv1.CreateOrderResponse{
		Order: &coreinvestv1.BrokerageOrder{
			OrderID:     "ord-ci-1",
			PortfolioID: in.PortfolioID,
			Symbol:      in.Symbol,
			Side:        in.Side,
			Quantity:    in.Quantity,
			Price:       in.Price,
			Status:      c.orderStatus,
			BrokerName:  "core-invest",
			ExecutedAt:  time.Now().UTC().Format(time.RFC3339),
		},
	}, nil
}

func newDomainPathServer(t *testing.T, orderStatus string) (*Server, *recordingPublisher) {
	t.Helper()
	pub := &recordingPublisher{topic: envelope.TopicTradeExecuted}
	srv := NewServer(Config{DefaultFelineID: "feline-1"})
	srv.SetWorkforceClient(&stubWorkforceForOrders{})
	srv.SetCoreInvestClient(&stubCITradeClient{orderStatus: orderStatus})
	srv.SetPublisher(pub)
	return srv, pub
}

func TestValidateAndExecuteOrder_DomainClientPathPublishesExecutionNotification(t *testing.T) {
	srv, pub := newDomainPathServer(t, "filled")
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("x-customer-email", "tabby@oci.local"))

	resp, err := srv.ValidateAndExecuteOrder(ctx, &customerbllv1.ValidateAndExecuteOrderRequest{
		PortfolioID: "port-1",
		Symbol:      "NVDA",
		Side:        "buy",
		Quantity:    2,
		OrderType:   "limit",
		LimitPrice:  100,
		FelineID:    "feline-1",
	})
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, "ord-ci-1", resp.OrderID)

	require.Equal(t, 1, pub.count, "domain-client path must publish the trade_executed notification")
	var env envelope.EventEnvelope[envelope.TradeExecutedPayload]
	require.NoError(t, json.Unmarshal(pub.payload, &env))
	assert.Equal(t, "tabby@oci.local", env.Payload.CustomerEmail)
	assert.Equal(t, "filled", env.Payload.Status)
	assert.Equal(t, float64(100), env.Payload.Price)
	assert.Equal(t, float64(2), env.Payload.Quantity)
}

func TestValidateAndExecuteOrder_SubmittedOrderDoesNotPublishExecution(t *testing.T) {
	srv, pub := newDomainPathServer(t, "submitted")
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("x-customer-email", "tabby@oci.local"))

	_, err := srv.ValidateAndExecuteOrder(ctx, &customerbllv1.ValidateAndExecuteOrderRequest{
		PortfolioID: "port-1",
		Symbol:      "NVDA",
		Side:        "buy",
		Quantity:    2,
		OrderType:   "limit",
		LimitPrice:  100,
		FelineID:    "feline-1",
	})
	require.NoError(t, err)

	assert.Equal(t, 0, pub.count, "mere submissions must not report executions")
}

func TestValidateAndExecuteOrder_MissingVerifiedEmailSkipsNotification(t *testing.T) {
	srv, pub := newDomainPathServer(t, "filled")

	_, err := srv.ValidateAndExecuteOrder(context.Background(), &customerbllv1.ValidateAndExecuteOrderRequest{
		PortfolioID: "port-1",
		Symbol:      "NVDA",
		Side:        "buy",
		Quantity:    2,
		OrderType:   "limit",
		LimitPrice:  100,
		FelineID:    "feline-1",
	})
	require.NoError(t, err)

	assert.Equal(t, 0, pub.count, "no verified email means no notification, and no invented @oci.local recipient")
}
