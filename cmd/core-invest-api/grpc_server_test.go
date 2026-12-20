package main

import (
	"context"
	"errors"
	"testing"
	"time"

	core_invest_repo "github.com/orange-cat-investments/oci/internal/repository/core_invest"
	core_invest_svc "github.com/orange-cat-investments/oci/internal/service/core_invest"
	coreinvestv1 "github.com/orange-cat-investments/oci/pkg/gen/go/core_invest/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestToProtoBacktestRun_Nil(t *testing.T) {
	assert.Nil(t, toProtoBacktestRun(nil))
}

func TestToProtoBacktestRun_PendingRunHasZeroMetrics(t *testing.T) {
	created := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	proto := toProtoBacktestRun(&core_invest_repo.BacktestRun{
		BacktestID: "bt-pending-01",
		StrategyID: "strat-1",
		StartDate:  time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		EndDate:    time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC),
		Status:     "running",
		Results:    "",
		CreatedAt:  created,
	})
	require.NotNil(t, proto)
	assert.Equal(t, "bt-pending-01", proto.RunID)
	assert.Equal(t, "running", proto.Status)
	assert.Equal(t, "2026-01-01", proto.StartDate)
	assert.Equal(t, "2026-02-01", proto.EndDate)
	assert.Equal(t, created.Format(time.RFC3339), proto.CreatedAt)
	assert.Zero(t, proto.SharpeRatio)
	assert.Zero(t, proto.MaxDrawdown)
	assert.Zero(t, proto.InitialCapital)
	assert.Zero(t, proto.FinalCapital)
}

func TestToProtoBacktestRun_CompletedRunPopulatesMetrics(t *testing.T) {
	proto := toProtoBacktestRun(&core_invest_repo.BacktestRun{
		BacktestID: "bt-completed-01",
		StrategyID: "strat-1",
		Status:     "completed",
		Results:    `{"initial_capital":100000,"final_capital":112480,"sharpe_ratio":1.85,"alpha":0.12,"max_drawdown":0.08}`,
	})
	require.NotNil(t, proto)
	assert.Equal(t, 1.85, proto.SharpeRatio)
	assert.Equal(t, 0.08, proto.MaxDrawdown)
	assert.Equal(t, 100000.0, proto.InitialCapital)
	assert.Equal(t, 112480.0, proto.FinalCapital)
}

func TestToProtoBacktestRun_PartialResults(t *testing.T) {
	proto := toProtoBacktestRun(&core_invest_repo.BacktestRun{
		BacktestID: "bt-partial-01",
		StrategyID: "strat-2",
		Status:     "completed",
		Results:    `{"sharpe_ratio":2.1}`,
	})
	require.NotNil(t, proto)
	assert.Equal(t, 2.1, proto.SharpeRatio)
	assert.Zero(t, proto.MaxDrawdown)
	assert.Zero(t, proto.FinalCapital)
}

func TestToProtoBacktestRun_NonJSONResultsIgnored(t *testing.T) {
	proto := toProtoBacktestRun(&core_invest_repo.BacktestRun{
		BacktestID: "bt-legacy-01",
		StrategyID: "strat-3",
		Status:     "completed",
		Results:    "not-json",
	})
	require.NotNil(t, proto)
	assert.Equal(t, "bt-legacy-01", proto.RunID)
	assert.Zero(t, proto.SharpeRatio)
	assert.Zero(t, proto.MaxDrawdown)
}

type customerFallbackPortfolioRepo struct {
	core_invest_repo.Repository
	custID      string
	portfolioID string
}

func (r *customerFallbackPortfolioRepo) GetPortfolioByCustomerID(_ context.Context, id string) (*core_invest_repo.Portfolio, error) {
	if id == r.custID {
		return &core_invest_repo.Portfolio{
			PortfolioID: r.portfolioID,
			CustomerID:  r.custID,
			Status:      "active",
		}, nil
	}
	return nil, errors.New("no rows in result set")
}

func (r *customerFallbackPortfolioRepo) GetPortfolioByID(_ context.Context, id string) (*core_invest_repo.Portfolio, error) {
	if id == r.portfolioID {
		return &core_invest_repo.Portfolio{
			PortfolioID: r.portfolioID,
			CustomerID:  r.custID,
			Status:      "active",
		}, nil
	}
	return nil, errors.New("no rows in result set")
}

func TestGetPortfolio_FallsBackToCustomerID(t *testing.T) {
	repo := &customerFallbackPortfolioRepo{
		Repository:  core_invest_repo.NewMockRepository(),
		custID:      "018e0000-0000-7000-8000-000000000098",
		portfolioID: "018f3a9a-2222-7000-8000-000000000003",
	}
	svc := core_invest_svc.NewService(repo)
	srv := &CoreInvestGRPCServer{svc: svc, repo: repo}

	resp, err := srv.GetPortfolio(context.Background(), &coreinvestv1.GetPortfolioRequest{
		PortfolioID: "port-018e0000-0000-7000-8000-000000000098",
		CustomerID:  "018e0000-0000-7000-8000-000000000098",
	})
	require.NoError(t, err)
	require.NotNil(t, resp.Portfolio)
	assert.Equal(t, "018e0000-0000-7000-8000-000000000098", resp.Portfolio.CustomerID)
	assert.Equal(t, "018f3a9a-2222-7000-8000-000000000003", resp.Portfolio.PortfolioID)
}

func TestGetPortfolio_ExplicitUnknownIDDoesNotFallBack(t *testing.T) {
	repo := &customerFallbackPortfolioRepo{
		Repository:  core_invest_repo.NewMockRepository(),
		custID:      "018e0000-0000-7000-8000-000000000098",
		portfolioID: "018f3a9a-2222-7000-8000-000000000003",
	}
	svc := core_invest_svc.NewService(repo)
	srv := &CoreInvestGRPCServer{svc: svc, repo: repo}

	_, err := srv.GetPortfolio(context.Background(), &coreinvestv1.GetPortfolioRequest{
		PortfolioID: "018f3a9a-2222-7000-8000-000000000099",
		CustomerID:  "018e0000-0000-7000-8000-000000000098",
	})
	require.Error(t, err)
}
