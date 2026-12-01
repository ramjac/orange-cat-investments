package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ThreeDotsLabs/watermill"
	"github.com/ThreeDotsLabs/watermill/pubsub/gochannel"
	"github.com/orange-cat-investments/oci/internal/app/customerbll"
	"github.com/orange-cat-investments/oci/pkg/broker/alpaca"
	coreinvestv1 "github.com/orange-cat-investments/oci/pkg/gen/go/core_invest/v1"
	customerbllv1 "github.com/orange-cat-investments/oci/pkg/gen/go/customer_bll/v1"
	workforcev1 "github.com/orange-cat-investments/oci/pkg/gen/go/workforce/v1"
	"github.com/orange-cat-investments/oci/pkg/grpcutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
)

type stubWorkforceServer struct {
	workforcev1.UnimplementedWorkforceServiceServer
	medicalHold     bool
	failCareSched   bool
	queriedFelineID string
	employees       []*workforcev1.Employee
}

func (s *stubWorkforceServer) GetCareSchedule(ctx context.Context, in *workforcev1.GetCareScheduleRequest) (*workforcev1.GetCareScheduleResponse, error) {
	s.queriedFelineID = in.FelineID
	if s.failCareSched {
		return nil, errors.New("workforce care schedule database failure")
	}
	return &workforcev1.GetCareScheduleResponse{
		CareSchedule: &workforcev1.CareSchedule{
			FelineID:             in.FelineID,
			EmergencyMedicalHold: s.medicalHold,
		},
	}, nil
}

func (s *stubWorkforceServer) ListEmployees(ctx context.Context, in *workforcev1.ListEmployeesRequest) (*workforcev1.ListEmployeesResponse, error) {
	return &workforcev1.ListEmployeesResponse{
		Employees: s.employees,
	}, nil
}

type stubCoreInvestServer struct {
	coreinvestv1.UnimplementedCoreInvestServiceServer
	orderPersisted            atomic.Bool
	recurringCreated          atomic.Bool
	portfolios                map[string]*coreinvestv1.Portfolio
	statements                map[string][]*coreinvestv1.CustomerStatement
	streams                   []*coreinvestv1.CameraStream
	failStreams               bool
	recurringDeposits         []*coreinvestv1.RecurringDeposit
	failListRecurringDeposits bool
	advancedDeposits          []*coreinvestv1.AdvanceRecurringDepositRequest
	failListPorts             bool
	failGenStmtFor            map[string]bool
}

func (s *stubCoreInvestServer) CreateOrder(ctx context.Context, in *coreinvestv1.CreateOrderRequest) (*coreinvestv1.CreateOrderResponse, error) {
	s.orderPersisted.Store(true)
	return &coreinvestv1.CreateOrderResponse{
		Order: &coreinvestv1.BrokerageOrder{
			OrderID:     "ord-persisted-1",
			PortfolioID: in.PortfolioID,
			Symbol:      in.Symbol,
			Side:        in.Side,
			Quantity:    in.Quantity,
			Price:       in.Price,
			Status:      "filled",
		},
	}, nil
}

func (s *stubCoreInvestServer) CreateRecurringDeposit(ctx context.Context, in *coreinvestv1.CreateRecurringDepositRequest) (*coreinvestv1.CreateRecurringDepositResponse, error) {
	if in.Frequency != "one_time" {
		s.recurringCreated.Store(true)
	}
	return &coreinvestv1.CreateRecurringDepositResponse{
		Deposit: &coreinvestv1.RecurringDeposit{
			DepositID:   "dep-01",
			CustomerID:  in.CustomerID,
			PortfolioID: in.PortfolioID,
			AmountUSD:   in.AmountUSD,
			Frequency:   in.Frequency,
			Status:      "active",
		},
	}, nil
}

func (s *stubCoreInvestServer) GetPortfolio(ctx context.Context, in *coreinvestv1.GetPortfolioRequest) (*coreinvestv1.GetPortfolioResponse, error) {
	if s.portfolios != nil {
		if p, ok := s.portfolios[in.PortfolioID]; ok {
			return &coreinvestv1.GetPortfolioResponse{Portfolio: p}, nil
		}
	}
	return nil, status.Error(codes.NotFound, "portfolio not found")
}

func (s *stubCoreInvestServer) ListCameraStreams(ctx context.Context, in *coreinvestv1.ListCameraStreamsRequest) (*coreinvestv1.ListCameraStreamsResponse, error) {
	if s.failStreams {
		return nil, status.Error(codes.Unavailable, "core-invest unavailable")
	}
	return &coreinvestv1.ListCameraStreamsResponse{Streams: s.streams}, nil
}

func (s *stubCoreInvestServer) ListRecurringDeposits(ctx context.Context, in *coreinvestv1.ListRecurringDepositsRequest) (*coreinvestv1.ListRecurringDepositsResponse, error) {
	if s.failListRecurringDeposits {
		return nil, status.Error(codes.Internal, "database failure listing recurring deposits")
	}
	return &coreinvestv1.ListRecurringDepositsResponse{
		Deposits: s.recurringDeposits,
	}, nil
}

func (s *stubCoreInvestServer) AdvanceRecurringDeposit(ctx context.Context, in *coreinvestv1.AdvanceRecurringDepositRequest) (*coreinvestv1.AdvanceRecurringDepositResponse, error) {
	s.advancedDeposits = append(s.advancedDeposits, in)
	return &coreinvestv1.AdvanceRecurringDepositResponse{
		Status: "ok",
	}, nil
}

func (s *stubCoreInvestServer) StreamPortfolioValuation(ctx context.Context, in *coreinvestv1.StreamPortfolioValuationRequest) (coreinvestv1.CoreInvestService_StreamPortfolioValuationClient, error) {
	return nil, status.Error(codes.Unimplemented, "not implemented")
}

func (s *stubCoreInvestServer) ListStatements(ctx context.Context, in *coreinvestv1.ListStatementsRequest) (*coreinvestv1.ListStatementsResponse, error) {
	if s.statements != nil {
		if stmts, ok := s.statements[in.CustomerID]; ok {
			return &coreinvestv1.ListStatementsResponse{Statements: stmts}, nil
		}
	}
	return &coreinvestv1.ListStatementsResponse{Statements: []*coreinvestv1.CustomerStatement{}}, nil
}

func (s *stubCoreInvestServer) ListPortfolios(ctx context.Context, in *coreinvestv1.ListPortfoliosRequest) (*coreinvestv1.ListPortfoliosResponse, error) {
	if s.failListPorts {
		return nil, status.Error(codes.Internal, "database error listing portfolios")
	}
	var list []*coreinvestv1.Portfolio
	for _, p := range s.portfolios {
		list = append(list, p)
	}
	return &coreinvestv1.ListPortfoliosResponse{Portfolios: list}, nil
}

func (s *stubCoreInvestServer) GenerateStatement(ctx context.Context, in *coreinvestv1.GenerateStatementRequest) (*coreinvestv1.GenerateStatementResponse, error) {
	if s.failGenStmtFor != nil && s.failGenStmtFor[in.PortfolioID] {
		return nil, status.Error(codes.Internal, "failed to generate statement for portfolio")
	}
	return &coreinvestv1.GenerateStatementResponse{
		StatementID: "stmt-" + in.PortfolioID,
		PortfolioID: in.PortfolioID,
		Status:      "generated",
	}, nil
}

func (s *stubCoreInvestServer) GenerateMonthlyStatement(ctx context.Context, in *coreinvestv1.GenerateMonthlyStatementRequest) (*coreinvestv1.GenerateMonthlyStatementResponse, error) {
	if s.failGenStmtFor != nil && s.failGenStmtFor[in.PortfolioID] {
		return nil, status.Error(codes.Internal, "failed to generate statement for portfolio")
	}
	return &coreinvestv1.GenerateMonthlyStatementResponse{
		Statement: &coreinvestv1.CustomerStatement{
			StatementID: "stmt-" + in.PortfolioID,
			CustomerID:  in.CustomerID,
			PortfolioID: in.PortfolioID,
			Status:      "generated",
		},
		PDFBytes: []byte("%PDF-1.4 Stub Monthly Statement"),
	}, nil
}

func startCustomerBLLTestServer(t *testing.T, srv *customerbll.Server) customerbllv1.CustomerBLLServiceClient {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = lis.Close() })

	grpcSrv := grpcutil.NewServer(nil)
	customerbllv1.RegisterCustomerBLLServiceServer(grpcSrv, srv)
	healthSrv := health.NewServer()
	healthSrv.SetServingStatus("", grpc_health_v1.HealthCheckResponse_SERVING)
	grpc_health_v1.RegisterHealthServer(grpcSrv, healthSrv)

	go func() { _ = grpcSrv.Serve(lis) }()
	t.Cleanup(func() { grpcSrv.Stop() })

	conn, err := grpcutil.Dial(t.Context(), lis.Addr().String(), nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	return customerbllv1.NewCustomerBLLServiceClient(conn)
}

func TestCustomerBLL_GRPCHealth(t *testing.T) {
	srv := customerbll.NewServer(customerbll.Config{})
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer lis.Close()

	grpcSrv := grpcutil.NewServer(nil)
	customerbllv1.RegisterCustomerBLLServiceServer(grpcSrv, srv)
	healthSrv := health.NewServer()
	healthSrv.SetServingStatus("", grpc_health_v1.HealthCheckResponse_SERVING)
	grpc_health_v1.RegisterHealthServer(grpcSrv, healthSrv)

	go func() { _ = grpcSrv.Serve(lis) }()
	defer grpcSrv.Stop()

	conn, err := grpcutil.Dial(t.Context(), lis.Addr().String(), nil)
	require.NoError(t, err)
	defer conn.Close()

	hc := grpc_health_v1.NewHealthClient(conn)
	res, err := hc.Check(t.Context(), &grpc_health_v1.HealthCheckRequest{})
	require.NoError(t, err)
	assert.Equal(t, grpc_health_v1.HealthCheckResponse_SERVING, res.Status)
}

func TestCustomerBLL_OrderExecution_Validations(t *testing.T) {
	watermillLogger := watermill.NewStdLogger(false, false)
	pubSub := gochannel.NewGoChannel(gochannel.Config{OutputChannelBuffer: 100}, watermillLogger)

	bll := customerbll.NewServer(customerbll.Config{Publisher: pubSub})
	client := startCustomerBLLTestServer(t, bll)

	// 1. Missing fields
	_, err := client.ValidateAndExecuteOrder(t.Context(), &customerbllv1.ValidateAndExecuteOrderRequest{PortfolioID: ""})
	require.Error(t, err)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))

	// 2. Invalid side
	_, err = client.ValidateAndExecuteOrder(t.Context(), &customerbllv1.ValidateAndExecuteOrderRequest{
		PortfolioID: "port-001",
		Symbol:      "AAPL",
		Side:        "hold",
		Quantity:    10,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "side must be 'buy' or 'sell'")

	// 3. Unsupported order type
	_, err = client.ValidateAndExecuteOrder(t.Context(), &customerbllv1.ValidateAndExecuteOrderRequest{
		PortfolioID: "port-001",
		Symbol:      "AAPL",
		Side:        "buy",
		Quantity:    10,
		OrderType:   "bracket",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported order type")

	// 4. Limit order with price <= 0
	_, err = client.ValidateAndExecuteOrder(t.Context(), &customerbllv1.ValidateAndExecuteOrderRequest{
		PortfolioID: "port-001",
		Symbol:      "AAPL",
		Side:        "buy",
		Quantity:    10,
		OrderType:   "limit",
		LimitPrice:  0,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "limit order requires limit_price > 0")
}

func TestCustomerBLL_OrderExecution_NormalAndMedicalHold(t *testing.T) {
	watermillLogger := watermill.NewStdLogger(false, false)
	pubSub := gochannel.NewGoChannel(gochannel.Config{OutputChannelBuffer: 100}, watermillLogger)

	wfStub := &stubWorkforceServer{medicalHold: false}
	ciStub := &stubCoreInvestServer{portfolios: map[string]*coreinvestv1.Portfolio{
		"port-001": {PortfolioID: "port-001", Status: "active", CashBalanceUSD: 250_000},
	}}

	mockBrokerServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v2/stocks/") {
			// Trusted quote route used for market-order notional estimation.
			_ = json.NewEncoder(w).Encode(map[string]any{
				"symbol": "AAPL",
				"quote":  map[string]any{"bp": 182.40, "bs": 10, "ap": 182.60, "as": 10},
			})
			return
		}
		price := 182.50
		_ = json.NewEncoder(w).Encode(alpaca.Order{
			ID:             "ord-alpaca-999",
			Status:         "filled",
			FilledAvgPrice: &price,
			FilledQty:      10,
		})
	}))
	defer mockBrokerServer.Close()

	bll := customerbll.NewServer(customerbll.Config{
		Publisher:    pubSub,
		BrokerClient: alpaca.NewClient(alpaca.Config{BaseURL: mockBrokerServer.URL}),
	})
	bll.SetWorkforceClient(wfStub)
	bll.SetCoreInvestClient(ciStub)

	client := startCustomerBLLTestServer(t, bll)

	// Case 1: Medical hold false -> Order executes successfully and persists to core-invest
	orderReq := &customerbllv1.ValidateAndExecuteOrderRequest{
		PortfolioID: "port-001",
		FelineID:    "emp-feline-garfield",
		Symbol:      "AAPL",
		Side:        "buy",
		Quantity:    10.0,
		OrderType:   "market",
	}
	res, err := client.ValidateAndExecuteOrder(t.Context(), orderReq)
	require.NoError(t, err)
	assert.Equal(t, "filled", res.Status)
	assert.Equal(t, "AAPL", res.Symbol)
	assert.Equal(t, 182.50, res.Price)
	assert.True(t, ciStub.orderPersisted.Load(), "order must be persisted via core-invest-api")

	// Case 2: Medical hold active -> Order rejected
	wfStub.medicalHold = true
	_, err = client.ValidateAndExecuteOrder(t.Context(), orderReq)
	require.Error(t, err)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Contains(t, err.Error(), "emergency medical hold active")
}

func TestCustomerBLL_OrderExecution_MedicalHoldFailClosed(t *testing.T) {
	watermillLogger := watermill.NewStdLogger(false, false)
	pubSub := gochannel.NewGoChannel(gochannel.Config{OutputChannelBuffer: 100}, watermillLogger)

	wfStub := &stubWorkforceServer{failCareSched: true}
	bll := customerbll.NewServer(customerbll.Config{
		Publisher:       pubSub,
		DefaultFelineID: "emp-feline-felix",
	})
	bll.SetWorkforceClient(wfStub)

	client := startCustomerBLLTestServer(t, bll)

	_, err := client.ValidateAndExecuteOrder(t.Context(), &customerbllv1.ValidateAndExecuteOrderRequest{
		PortfolioID: "port-001",
		Symbol:      "AAPL",
		Side:        "buy",
		Quantity:    5.0,
	})
	require.Error(t, err)
	assert.Equal(t, codes.Unavailable, status.Code(err))
	assert.Contains(t, err.Error(), "feline medical hold safety check unavailable; failing closed")
}

func TestCustomerBLL_DefaultFeline_FromConfiguration(t *testing.T) {
	watermillLogger := watermill.NewStdLogger(false, false)
	pubSub := gochannel.NewGoChannel(gochannel.Config{OutputChannelBuffer: 100}, watermillLogger)

	wfStub := &stubWorkforceServer{medicalHold: false}
	ciStub := &stubCoreInvestServer{portfolios: map[string]*coreinvestv1.Portfolio{
		"port-001": {PortfolioID: "port-001", Status: "active", CashBalanceUSD: 250_000},
	}}
	mockBrokerServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v2/stocks/") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"symbol": "MSFT",
				"quote":  map[string]any{"bp": 418.10, "bs": 20, "ap": 418.40, "as": 20},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(alpaca.Order{ID: "ord-1", Status: "submitted"})
	}))
	defer mockBrokerServer.Close()

	bll := customerbll.NewServer(customerbll.Config{
		Publisher:       pubSub,
		BrokerClient:    alpaca.NewClient(alpaca.Config{BaseURL: mockBrokerServer.URL}),
		DefaultFelineID: "emp-configured-cat-42",
	})
	bll.SetWorkforceClient(wfStub)
	bll.SetCoreInvestClient(ciStub)

	client := startCustomerBLLTestServer(t, bll)

	res, err := client.ValidateAndExecuteOrder(t.Context(), &customerbllv1.ValidateAndExecuteOrderRequest{
		PortfolioID: "port-001",
		Symbol:      "MSFT",
		Side:        "buy",
		Quantity:    5.0,
		OrderType:   "market",
	})
	require.NoError(t, err)
	assert.Equal(t, "submitted", res.Status)
	assert.Equal(t, "emp-configured-cat-42", wfStub.queriedFelineID)
}

func TestCustomerBLL_DefaultFeline_FromWorkforceDatabase(t *testing.T) {
	watermillLogger := watermill.NewStdLogger(false, false)
	pubSub := gochannel.NewGoChannel(gochannel.Config{OutputChannelBuffer: 100}, watermillLogger)

	wfStub := &stubWorkforceServer{
		medicalHold: false,
		employees: []*workforcev1.Employee{
			{EmployeeID: "emp-db-feline-alpha", FirstName: "Barnaby", EmployeeType: "feline", Status: "active"},
		},
	}

	ciStub := &stubCoreInvestServer{portfolios: map[string]*coreinvestv1.Portfolio{
		"port-002": {PortfolioID: "port-002", Status: "active", CashBalanceUSD: 250_000},
	}}
	mockBrokerServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v2/stocks/") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"symbol": "GOOGL",
				"quote":  map[string]any{"bp": 152.30, "bs": 40, "ap": 152.55, "as": 40},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(alpaca.Order{ID: "ord-2", Status: "submitted"})
	}))
	defer mockBrokerServer.Close()

	bll := customerbll.NewServer(customerbll.Config{
		Publisher:    pubSub,
		BrokerClient: alpaca.NewClient(alpaca.Config{BaseURL: mockBrokerServer.URL}),
	})
	bll.SetWorkforceClient(wfStub)
	bll.SetCoreInvestClient(ciStub)

	client := startCustomerBLLTestServer(t, bll)

	res, err := client.ValidateAndExecuteOrder(t.Context(), &customerbllv1.ValidateAndExecuteOrderRequest{
		PortfolioID: "port-002",
		Symbol:      "GOOGL",
		Side:        "buy",
		Quantity:    2.0,
		OrderType:   "market",
	})
	require.NoError(t, err)
	assert.Equal(t, "submitted", res.Status)
	assert.Equal(t, "emp-db-feline-alpha", wfStub.queriedFelineID)
}

func TestCustomerBLL_ACHDeposit_OneTimeAndRecurring(t *testing.T) {
	watermillLogger := watermill.NewStdLogger(false, false)
	pubSub := gochannel.NewGoChannel(gochannel.Config{OutputChannelBuffer: 100}, watermillLogger)

	ciStub := &stubCoreInvestServer{}
	bll := customerbll.NewServer(customerbll.Config{Publisher: pubSub})
	bll.SetCoreInvestClient(ciStub)

	client := startCustomerBLLTestServer(t, bll)

	// Case 1: One-time deposit
	res, err := client.InitiateACHDeposit(t.Context(), &customerbllv1.InitiateACHDepositRequest{
		CustomerID:  "cust-123",
		PortfolioID: "port-123",
		BankAccount: "act-456",
		AmountUSD:   500.0,
		Frequency:   "one_time",
	})
	require.NoError(t, err)
	assert.Equal(t, "pending_settlement", res.Status)
	assert.False(t, ciStub.recurringCreated.Load())

	// Case 2: Recurring monthly deposit
	res2, err := client.InitiateACHDeposit(t.Context(), &customerbllv1.InitiateACHDepositRequest{
		CustomerID:  "cust-123",
		PortfolioID: "port-123",
		BankAccount: "act-456",
		AmountUSD:   500.0,
		Frequency:   "monthly",
	})
	require.NoError(t, err)
	assert.Equal(t, "pending_settlement", res2.Status)
	assert.True(t, ciStub.recurringCreated.Load(), "recurring schedule should be persisted to core-invest-api")
}

func TestCustomerBLL_PortfolioMetrics_Validation(t *testing.T) {
	ciStub := &stubCoreInvestServer{
		portfolios: map[string]*coreinvestv1.Portfolio{
			"port-existing": {
				PortfolioID:     "port-existing",
				CustomerID:      "cust-test-01",
				CashBalanceUSD:  2500.50,
				TotalBalanceUSD: 17500.50,
			},
		},
	}

	bll := customerbll.NewServer(customerbll.Config{})
	bll.SetCoreInvestClient(ciStub)
	client := startCustomerBLLTestServer(t, bll)

	// Case 1: Missing portfolio_id
	_, err := client.GetPortfolioMetrics(t.Context(), &customerbllv1.GetPortfolioMetricsRequest{})
	require.Error(t, err)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))

	// Case 2: Nonexistent portfolio
	_, err = client.GetPortfolioMetrics(t.Context(), &customerbllv1.GetPortfolioMetricsRequest{PortfolioID: "port-nonexistent"})
	require.Error(t, err)
	assert.Equal(t, codes.NotFound, status.Code(err))

	// Case 3: Existing portfolio -> metrics returned with actual balances
	metrics, err := client.GetPortfolioMetrics(t.Context(), &customerbllv1.GetPortfolioMetricsRequest{PortfolioID: "port-existing"})
	require.NoError(t, err)
	assert.Equal(t, "port-existing", metrics.PortfolioID)
	assert.Equal(t, 2500.50, metrics.CashBalance)
	assert.Equal(t, 17500.50, metrics.TotalValue)
}

func TestCustomerBLL_GetStreams(t *testing.T) {
	ciStub := &stubCoreInvestServer{
		streams: []*coreinvestv1.CameraStream{
			{
				StreamID:  "stream-01",
				StreamURL: "webrtc://streams.oci.local/live/test-cam",
				Protocol:  "webrtc",
				Status:    "active",
			},
		},
	}

	bll := customerbll.NewServer(customerbll.Config{})
	bll.SetCoreInvestClient(ciStub)
	client := startCustomerBLLTestServer(t, bll)

	resp, err := client.ListCameraStreams(t.Context(), &customerbllv1.ListCameraStreamsRequest{})
	require.NoError(t, err)
	assert.Len(t, resp.Streams, 1)

	// Case 2: core-invest is unavailable -> returns empty slice gracefully
	ciStub.failStreams = true
	respEmpty, err := client.ListCameraStreams(t.Context(), &customerbllv1.ListCameraStreamsRequest{})
	require.NoError(t, err)
	assert.Empty(t, respEmpty.Streams)
}

func TestCustomerBLL_ListStatements(t *testing.T) {
	ciStub := &stubCoreInvestServer{
		statements: map[string][]*coreinvestv1.CustomerStatement{
			"cust-777": {
				{
					StatementID:   "stmt-777-1",
					CustomerID:    "cust-777",
					PortfolioID:   "port-777",
					StatementType: "monthly",
					Period:        "2026-03",
					Status:        "generated",
				},
			},
		},
	}

	bll := customerbll.NewServer(customerbll.Config{})
	bll.SetCoreInvestClient(ciStub)
	client := startCustomerBLLTestServer(t, bll)

	// Case 1: Existing statements for customer
	resp, err := client.ListStatements(t.Context(), &customerbllv1.ListStatementsRequest{CustomerID: "cust-777"})
	require.NoError(t, err)
	assert.Len(t, resp.Statements, 1)
	assert.Equal(t, "stmt-777-1", resp.Statements[0].StatementID)

	// Case 2: No statements for customer
	respEmpty, err := client.ListStatements(t.Context(), &customerbllv1.ListStatementsRequest{CustomerID: "cust-unknown"})
	require.NoError(t, err)
	assert.Empty(t, respEmpty.Statements)
}

func TestCustomerBLL_ClaimDueRecurringDeposits(t *testing.T) {
	// Case 1: CoreInvest client unavailable (ciClient == nil)
	bllNoCI := customerbll.NewServer(customerbll.Config{})
	clientNoCI := startCustomerBLLTestServer(t, bllNoCI)

	_, err := clientNoCI.ClaimDueRecurringDeposits(t.Context(), &customerbllv1.ClaimDueRecurringDepositsRequest{})
	require.Error(t, err)
	assert.Equal(t, codes.Unavailable, status.Code(err))
	assert.Contains(t, err.Error(), "core-invest service unavailable")

	// Case 2: CoreInvest returns error on listing recurring deposits
	ciStub := &stubCoreInvestServer{failListRecurringDeposits: true}
	bll := customerbll.NewServer(customerbll.Config{})
	bll.SetCoreInvestClient(ciStub)
	client := startCustomerBLLTestServer(t, bll)
	_, err = client.ClaimDueRecurringDeposits(t.Context(), &customerbllv1.ClaimDueRecurringDepositsRequest{})
	require.Error(t, err)
	assert.Equal(t, codes.Internal, status.Code(err))
	assert.Contains(t, err.Error(), "failed to list recurring deposits")

	// Case 3: Processing and filtering recurring deposits
	pastTime := "2025-01-01T00:00:00Z"
	futureTime := "2099-01-01T00:00:00Z"

	ciStub.failListRecurringDeposits = false
	ciStub.recurringDeposits = []*coreinvestv1.RecurringDeposit{
		{
			DepositID:    "dep-inactive",
			CustomerID:   "cust-01",
			PortfolioID:  "port-01",
			AmountUSD:    100.0,
			Frequency:    "monthly",
			BankAccount:  "bank-01",
			Status:       "paused",
			NextChargeAt: pastTime,
		},
		{
			DepositID:    "dep-future",
			CustomerID:   "cust-02",
			PortfolioID:  "port-02",
			AmountUSD:    200.0,
			Frequency:    "monthly",
			BankAccount:  "bank-02",
			Status:       "active",
			NextChargeAt: futureTime,
		},
		{
			DepositID:    "dep-weekly",
			CustomerID:   "cust-03",
			PortfolioID:  "port-03",
			AmountUSD:    300.0,
			Frequency:    "weekly",
			BankAccount:  "bank-03",
			Status:       "active",
			NextChargeAt: pastTime,
		},
		{
			DepositID:    "dep-biweekly",
			CustomerID:   "cust-04",
			PortfolioID:  "port-04",
			AmountUSD:    400.0,
			Frequency:    "biweekly",
			BankAccount:  "bank-04",
			Status:       "active",
			NextChargeAt: pastTime,
		},
		{
			DepositID:    "dep-biweekly-underscore",
			CustomerID:   "cust-05",
			PortfolioID:  "port-05",
			AmountUSD:    500.0,
			Frequency:    "bi_weekly",
			BankAccount:  "bank-05",
			Status:       "active",
			NextChargeAt: pastTime,
		},
		{
			DepositID:    "dep-monthly",
			CustomerID:   "cust-06",
			PortfolioID:  "port-06",
			AmountUSD:    600.0,
			Frequency:    "monthly",
			BankAccount:  "bank-06",
			Status:       "active",
			NextChargeAt: pastTime,
		},
		{
			DepositID:    "dep-default-freq",
			CustomerID:   "cust-07",
			PortfolioID:  "port-07",
			AmountUSD:    700.0,
			Frequency:    "custom",
			BankAccount:  "bank-07",
			Status:       "active",
			NextChargeAt: pastTime,
		},
		{
			DepositID:    "dep-zerotime",
			CustomerID:   "cust-08",
			PortfolioID:  "port-08",
			AmountUSD:    800.0,
			Frequency:    "monthly",
			BankAccount:  "bank-08",
			Status:       "active",
			NextChargeAt: "",
		},
	}

	res, err := client.ClaimDueRecurringDeposits(t.Context(), &customerbllv1.ClaimDueRecurringDepositsRequest{})
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.Len(t, res.DueDeposits, 6)

	// Verify IDs of claimed deposits
	claimedIDs := make([]string, len(res.DueDeposits))
	for i, d := range res.DueDeposits {
		claimedIDs[i] = d.DepositID
		assert.Equal(t, "active", d.Status)
		assert.NotEmpty(t, d.NextChargeAt)
	}
	assert.Contains(t, claimedIDs, "dep-weekly")
	assert.Contains(t, claimedIDs, "dep-biweekly")
	assert.Contains(t, claimedIDs, "dep-biweekly-underscore")
	assert.Contains(t, claimedIDs, "dep-monthly")
	assert.Contains(t, claimedIDs, "dep-default-freq")
	assert.Contains(t, claimedIDs, "dep-zerotime")

	// Verify advance calls recorded in stub
	assert.Len(t, ciStub.advancedDeposits, 6)
}

func TestCustomerBLL_GenerateBatchStatements(t *testing.T) {
	// Case 1: core-invest client is nil -> Unavailable
	bllNil := customerbll.NewServer(customerbll.Config{})
	clientNil := startCustomerBLLTestServer(t, bllNil)
	_, err := clientNil.GenerateBatchStatements(t.Context(), &customerbllv1.GenerateBatchStatementsRequest{})
	require.Error(t, err)
	assert.Equal(t, codes.Unavailable, status.Code(err))
	assert.Contains(t, err.Error(), "core-invest service unavailable")

	// Case 2: ListPortfolios returns an error -> Internal
	ciStubFailList := &stubCoreInvestServer{failListPorts: true}
	bllFailList := customerbll.NewServer(customerbll.Config{})
	bllFailList.SetCoreInvestClient(ciStubFailList)
	clientFailList := startCustomerBLLTestServer(t, bllFailList)
	_, err = clientFailList.GenerateBatchStatements(t.Context(), &customerbllv1.GenerateBatchStatementsRequest{})
	require.Error(t, err)
	assert.Equal(t, codes.Internal, status.Code(err))
	assert.Contains(t, err.Error(), "failed to list portfolios")

	// Case 3: Success path with default parameters (Year=0, Period="") and partial portfolio statement failure
	ciStub := &stubCoreInvestServer{
		portfolios: map[string]*coreinvestv1.Portfolio{
			"port-1": {PortfolioID: "port-1", CustomerID: "cust-1"},
			"port-2": {PortfolioID: "port-2", CustomerID: "cust-2"},
			"port-3": {PortfolioID: "port-3", CustomerID: "cust-3"},
		},
		failGenStmtFor: map[string]bool{
			"port-2": true, // statement generation fails for port-2
		},
	}
	bll := customerbll.NewServer(customerbll.Config{})
	bll.SetCoreInvestClient(ciStub)
	client := startCustomerBLLTestServer(t, bll)

	res, err := client.GenerateBatchStatements(t.Context(), &customerbllv1.GenerateBatchStatementsRequest{})
	require.NoError(t, err)
	assert.Equal(t, int32(2), res.TotalPortfolios) // 2 out of 3 succeeded
	assert.Equal(t, "completed", res.Status)
	assert.NotEmpty(t, res.Period)
	assert.NotEmpty(t, res.GeneratedAt)

	// Case 4: Success path with explicit Year and Period
	resExplicit, err := client.GenerateBatchStatements(t.Context(), &customerbllv1.GenerateBatchStatementsRequest{
		Year:   2025,
		Period: "2025-01",
	})
	require.NoError(t, err)
	assert.Equal(t, int32(2), resExplicit.TotalPortfolios)
	assert.Equal(t, "2025-01", resExplicit.Period)
	assert.Equal(t, "completed", resExplicit.Status)
}
