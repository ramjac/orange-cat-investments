package main

import (
	"testing"
	"time"

	core_invest_repo "github.com/orange-cat-investments/oci/internal/repository/core_invest"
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
