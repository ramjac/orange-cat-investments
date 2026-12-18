-- 007-seed-allocation-strategies.sql
-- Idempotent migration (Phase 13 / 7.54): seed the three default feline
-- allocation strategies referenced by the Employee Portal Backtesting Workbench
-- so live backtest runs resolve cleanly in both oci-core and oci-dev.

-- +goose Up
INSERT INTO core_invest.allocation_strategies (strategy_id, name, trigger_activity, action_type, target_asset_symbol, multiplier, is_active)
VALUES
    ('018f3a9a-4444-7000-8000-000000000004', 'Garfield Zoomies Multiplier', 'zooming', 'buy', 'AAPL', 1.5000, true),
    ('018f3a9a-4444-7000-8000-000000000005', 'Nap-time Hedging Strategy', 'napping', 'sell', 'TSLA', 0.7500, true),
    ('018f3a9a-4444-7000-8000-000000000006', 'Tail Flick Volatility Scalper', 'playful_pounce', 'buy', 'AAPL', 1.2500, true)
ON CONFLICT (name) DO NOTHING;
