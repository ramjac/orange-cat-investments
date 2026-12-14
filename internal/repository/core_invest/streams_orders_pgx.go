package core_invest

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/orange-cat-investments/oci/pkg/envelope"
	"github.com/orange-cat-investments/oci/pkg/outbox"
)

func (r *pgxRepository) GetCameraStreamByID(ctx context.Context, id string) (*CameraStream, error) {
	if r.db == nil {
		return nil, fmt.Errorf("database connection is nil")
	}
	var s CameraStream
	query := `SELECT stream_id, camera_asset_id, stream_url, protocol, status, ingest_settings, created_at, updated_at
              FROM core_invest.camera_streams WHERE stream_id = $1`
	err := r.db.QueryRow(ctx, query, id).Scan(&s.StreamID, &s.CameraAssetID, &s.StreamURL, &s.Protocol, &s.Status, &s.IngestSettings, &s.CreatedAt, &s.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &s, nil
}

func (r *pgxRepository) ListCameraStreams(ctx context.Context, limit, offset int32) ([]*CameraStream, error) {
	if r.db == nil {
		return nil, fmt.Errorf("database connection is nil")
	}
	query := `SELECT stream_id, camera_asset_id, stream_url, protocol, status, ingest_settings, created_at, updated_at
              FROM core_invest.camera_streams ORDER BY created_at DESC LIMIT $1 OFFSET $2`
	rows, err := r.db.Query(ctx, query, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var streams []*CameraStream
	for rows.Next() {
		var s CameraStream
		if err := rows.Scan(&s.StreamID, &s.CameraAssetID, &s.StreamURL, &s.Protocol, &s.Status, &s.IngestSettings, &s.CreatedAt, &s.UpdatedAt); err != nil {
			return nil, err
		}
		streams = append(streams, &s)
	}
	return streams, rows.Err()
}

func (r *pgxRepository) CreateCameraStream(ctx context.Context, stream *CameraStream) (*CameraStream, error) {
	if r.db == nil {
		return nil, fmt.Errorf("database connection is nil")
	}
	query := `INSERT INTO core_invest.camera_streams (
                  camera_asset_id, stream_url, protocol, status, ingest_settings
              ) VALUES ($1, $2, $3, $4, $5)
              RETURNING stream_id, camera_asset_id, stream_url, protocol, status, ingest_settings, created_at, updated_at`
	var s CameraStream
	err := r.db.QueryRow(ctx, query, stream.CameraAssetID, stream.StreamURL, stream.Protocol, stream.Status, stream.IngestSettings).
		Scan(&s.StreamID, &s.CameraAssetID, &s.StreamURL, &s.Protocol, &s.Status, &s.IngestSettings, &s.CreatedAt, &s.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &s, nil
}

func (r *pgxRepository) UpdateCameraStreamStatus(ctx context.Context, cameraAssetID string, status string) (*CameraStream, error) {
	if r.db == nil {
		return nil, fmt.Errorf("database connection is nil")
	}
	query := `UPDATE core_invest.camera_streams
              SET status = $2, updated_at = CURRENT_TIMESTAMP
              WHERE camera_asset_id = $1
              RETURNING stream_id, camera_asset_id, stream_url, protocol, status, ingest_settings, created_at, updated_at`
	var s CameraStream
	err := r.db.QueryRow(ctx, query, cameraAssetID, status).
		Scan(&s.StreamID, &s.CameraAssetID, &s.StreamURL, &s.Protocol, &s.Status, &s.IngestSettings, &s.CreatedAt, &s.UpdatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrCameraStreamNotFound
		}
		return nil, err
	}
	return &s, nil
}

func (r *pgxRepository) GetBrokerageOrderByID(ctx context.Context, id string) (*BrokerageOrder, error) {
	if r.db == nil {
		return nil, fmt.Errorf("database connection is nil")
	}
	var o BrokerageOrder
	query := `SELECT order_id, portfolio_id, strategy_id, event_id, broker_name, symbol, side, quantity, price, status, executed_at, created_at, updated_at
              FROM core_invest.brokerage_orders WHERE order_id = $1`
	err := r.db.QueryRow(ctx, query, id).Scan(&o.OrderID, &o.PortfolioID, &o.StrategyID, &o.EventID, &o.BrokerName, &o.Symbol, &o.Side, &o.Quantity, &o.Price, &o.Status, &o.ExecutedAt, &o.CreatedAt, &o.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &o, nil
}

func (r *pgxRepository) ListBrokerageOrders(ctx context.Context, limit, offset int32) ([]*BrokerageOrder, error) {
	if r.db == nil {
		return nil, fmt.Errorf("database connection is nil")
	}
	query := `SELECT order_id, portfolio_id, strategy_id, event_id, broker_name, symbol, side, quantity, price, status, executed_at, created_at, updated_at
              FROM core_invest.brokerage_orders ORDER BY created_at DESC LIMIT $1 OFFSET $2`
	rows, err := r.db.Query(ctx, query, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var orders []*BrokerageOrder
	for rows.Next() {
		var o BrokerageOrder
		if err := rows.Scan(&o.OrderID, &o.PortfolioID, &o.StrategyID, &o.EventID, &o.BrokerName, &o.Symbol, &o.Side, &o.Quantity, &o.Price, &o.Status, &o.ExecutedAt, &o.CreatedAt, &o.UpdatedAt); err != nil {
			return nil, err
		}
		orders = append(orders, &o)
	}
	return orders, rows.Err()
}

func (r *pgxRepository) CreateBrokerageOrder(ctx context.Context, order *BrokerageOrder) (*BrokerageOrder, error) {
	if r.db == nil {
		return nil, fmt.Errorf("database connection is nil")
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin brokerage order tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	query := `INSERT INTO core_invest.brokerage_orders (
                  portfolio_id, strategy_id, event_id, broker_name, symbol, side, quantity, price, status
              ) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
              RETURNING order_id, portfolio_id, strategy_id, event_id, broker_name, symbol, side, quantity, price, status, executed_at, created_at, updated_at`
	var o BrokerageOrder
	err = tx.QueryRow(ctx, query, order.PortfolioID, order.StrategyID, order.EventID, order.BrokerName, order.Symbol, order.Side, order.Quantity, order.Price, order.Status).
		Scan(&o.OrderID, &o.PortfolioID, &o.StrategyID, &o.EventID, &o.BrokerName, &o.Symbol, &o.Side, &o.Quantity, &o.Price, &o.Status, &o.ExecutedAt, &o.CreatedAt, &o.UpdatedAt)
	if err != nil {
		return nil, err
	}

	evID, envBytes, err := outbox.BuildEnvelopeBytes(ctx, "", envelope.TopicOrderPlaced, o.OrderID, o)
	if err != nil {
		return nil, err
	}
	if err := outbox.InsertTx(ctx, tx, outbox.SchemaCoreInvest, evID, envelope.TopicOrderPlaced, o.OrderID, envBytes); err != nil {
		return nil, fmt.Errorf("insert order outbox event: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit brokerage order tx: %w", err)
	}
	return &o, nil
}

func (r *pgxRepository) UpdateBrokerageOrderStatus(ctx context.Context, id string, status string, executedAt *time.Time) (*BrokerageOrder, error) {
	if r.db == nil {
		return nil, fmt.Errorf("database connection is nil")
	}
	query := `UPDATE core_invest.brokerage_orders
              SET status = $2, executed_at = $3, updated_at = CURRENT_TIMESTAMP
              WHERE order_id = $1
              RETURNING order_id, portfolio_id, strategy_id, event_id, broker_name, symbol, side, quantity, price, status, executed_at, created_at, updated_at`
	var o BrokerageOrder
	err := r.db.QueryRow(ctx, query, id, status, executedAt).
		Scan(&o.OrderID, &o.PortfolioID, &o.StrategyID, &o.EventID, &o.BrokerName, &o.Symbol, &o.Side, &o.Quantity, &o.Price, &o.Status, &o.ExecutedAt, &o.CreatedAt, &o.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &o, nil
}

func (r *pgxRepository) GetBacktestRunByID(ctx context.Context, id string) (*BacktestRun, error) {
	if r.db == nil {
		return nil, fmt.Errorf("database connection is nil")
	}
	var b BacktestRun
	query := `SELECT backtest_id, strategy_id, start_date, end_date, parameters, results, status, created_at, updated_at
              FROM core_invest.backtest_runs WHERE backtest_id = $1`
	err := r.db.QueryRow(ctx, query, id).Scan(&b.BacktestID, &b.StrategyID, &b.StartDate, &b.EndDate, &b.Parameters, &b.Results, &b.Status, &b.CreatedAt, &b.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &b, nil
}

func (r *pgxRepository) ListBacktestRuns(ctx context.Context, limit, offset int32) ([]*BacktestRun, error) {
	if r.db == nil {
		return nil, fmt.Errorf("database connection is nil")
	}
	query := `SELECT backtest_id, strategy_id, start_date, end_date, parameters, results, status, created_at, updated_at
              FROM core_invest.backtest_runs ORDER BY created_at DESC LIMIT $1 OFFSET $2`
	rows, err := r.db.Query(ctx, query, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var runs []*BacktestRun
	for rows.Next() {
		var b BacktestRun
		if err := rows.Scan(&b.BacktestID, &b.StrategyID, &b.StartDate, &b.EndDate, &b.Parameters, &b.Results, &b.Status, &b.CreatedAt, &b.UpdatedAt); err != nil {
			return nil, err
		}
		runs = append(runs, &b)
	}
	return runs, rows.Err()
}

func (r *pgxRepository) CreateBacktestRun(ctx context.Context, run *BacktestRun) (*BacktestRun, error) {
	if r.db == nil {
		return nil, fmt.Errorf("database connection is nil")
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin backtest run tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	query := `INSERT INTO core_invest.backtest_runs (
                  strategy_id, start_date, end_date, parameters, status
              ) VALUES ($1, $2, $3, $4, 'pending')
              RETURNING backtest_id, strategy_id, start_date, end_date, parameters, results, status, created_at, updated_at`
	var b BacktestRun
	err = tx.QueryRow(ctx, query, run.StrategyID, run.StartDate, run.EndDate, run.Parameters).
		Scan(&b.BacktestID, &b.StrategyID, &b.StartDate, &b.EndDate, &b.Parameters, &b.Results, &b.Status, &b.CreatedAt, &b.UpdatedAt)
	if err != nil {
		return nil, err
	}

	evID, envBytes, err := outbox.BuildEnvelopeBytes(ctx, "", envelope.TopicBacktestRun, b.BacktestID, b)
	if err != nil {
		return nil, err
	}
	if err := outbox.InsertTx(ctx, tx, outbox.SchemaCoreInvest, evID, envelope.TopicBacktestRun, b.BacktestID, envBytes); err != nil {
		return nil, fmt.Errorf("insert backtest outbox event: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit backtest run tx: %w", err)
	}
	return &b, nil
}

// GetAllocationStrategyIDByRef resolves a strategy reference to its allocation
// strategy UUID. Callers may pass either the UUID primary key or the exact
// strategy name; backtest_runs.strategy_id is a UUID foreign key, so slugs or
// unknown references must never reach the insert.
func (r *pgxRepository) GetAllocationStrategyIDByRef(ctx context.Context, ref string) (string, error) {
	if r.db == nil {
		return "", fmt.Errorf("database connection is nil")
	}
	query := `SELECT strategy_id::text FROM core_invest.allocation_strategies
              WHERE strategy_id::text = $1 OR name = $1`
	var id string
	if err := r.db.QueryRow(ctx, query, ref).Scan(&id); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", fmt.Errorf("no allocation strategy with id or name %q", ref)
		}
		return "", fmt.Errorf("resolve allocation strategy %q: %w", ref, err)
	}
	return id, nil
}

func (r *pgxRepository) UpdateBacktestRunResults(ctx context.Context, id string, status string, results string) (*BacktestRun, error) {
	if r.db == nil {
		return nil, fmt.Errorf("database connection is nil")
	}
	query := `UPDATE core_invest.backtest_runs
              SET status = $2, results = $3, updated_at = CURRENT_TIMESTAMP
              WHERE backtest_id = $1
              RETURNING backtest_id, strategy_id, start_date, end_date, parameters, results, status, created_at, updated_at`
	var b BacktestRun
	err := r.db.QueryRow(ctx, query, id, status, results).
		Scan(&b.BacktestID, &b.StrategyID, &b.StartDate, &b.EndDate, &b.Parameters, &b.Results, &b.Status, &b.CreatedAt, &b.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &b, nil
}

func (r *pgxRepository) CreateRecurringDeposit(ctx context.Context, dep *RecurringDeposit) (*RecurringDeposit, error) {
	if r.db == nil {
		return nil, fmt.Errorf("database connection is nil")
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin recurring deposit tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	query := `INSERT INTO core_invest.recurring_deposits (customer_id, portfolio_id, amount_usd, frequency, bank_account, status, next_charge_at)
              VALUES ($1, $2, $3, $4, $5, $6, $7)
              RETURNING deposit_id, customer_id, portfolio_id, amount_usd, frequency, bank_account, status, next_charge_at, created_at`
	var created RecurringDeposit
	err = tx.QueryRow(ctx, query, dep.CustomerID, dep.PortfolioID, dep.AmountUSD, dep.Frequency, dep.BankAccount, dep.Status, dep.NextChargeAt).
		Scan(&created.DepositID, &created.CustomerID, &created.PortfolioID, &created.AmountUSD, &created.Frequency, &created.BankAccount, &created.Status, &created.NextChargeAt, &created.CreatedAt)
	if err != nil {
		return nil, fmt.Errorf("failed to create recurring deposit: %w", err)
	}

	evID, envBytes, err := outbox.BuildEnvelopeBytes(ctx, "", envelope.TopicACHTransferRequested, created.DepositID, envelope.ACHTransferRequestedPayload{
		TransferID:   "ach-" + created.DepositID,
		CustomerID:   created.CustomerID,
		PortfolioID:  created.PortfolioID,
		BankAccount:  created.BankAccount,
		AmountUSD:    created.AmountUSD,
		TransferType: "deposit",
	})
	if err != nil {
		return nil, err
	}
	if err := outbox.InsertTx(ctx, tx, outbox.SchemaCoreInvest, evID, envelope.TopicACHTransferRequested, created.DepositID, envBytes); err != nil {
		return nil, fmt.Errorf("insert deposit outbox event: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit recurring deposit tx: %w", err)
	}
	return &created, nil
}

func (r *pgxRepository) ListRecurringDeposits(ctx context.Context, customerID string) ([]*RecurringDeposit, error) {
	if r.db == nil {
		return nil, fmt.Errorf("database connection is nil")
	}
	var (
		rows pgx.Rows
		err  error
	)
	if customerID == "" {
		query := `SELECT deposit_id, customer_id, portfolio_id, amount_usd, frequency, bank_account, status, next_charge_at, created_at
              FROM core_invest.recurring_deposits ORDER BY created_at DESC`
		rows, err = r.db.Query(ctx, query)
	} else {
		query := `SELECT deposit_id, customer_id, portfolio_id, amount_usd, frequency, bank_account, status, next_charge_at, created_at
              FROM core_invest.recurring_deposits WHERE customer_id = $1 ORDER BY created_at DESC`
		rows, err = r.db.Query(ctx, query, customerID)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to query recurring deposits: %w", err)
	}
	defer rows.Close()

	var list []*RecurringDeposit
	for rows.Next() {
		var d RecurringDeposit
		if err := rows.Scan(&d.DepositID, &d.CustomerID, &d.PortfolioID, &d.AmountUSD, &d.Frequency, &d.BankAccount, &d.Status, &d.NextChargeAt, &d.CreatedAt); err != nil {
			return nil, err
		}
		list = append(list, &d)
	}
	return list, nil
}

func (r *pgxRepository) GetRecurringDepositByID(ctx context.Context, id string) (*RecurringDeposit, error) {
	if r.db == nil {
		return nil, fmt.Errorf("database connection is nil")
	}
	query := `SELECT deposit_id, customer_id, portfolio_id, amount_usd, frequency, bank_account, status, next_charge_at, created_at
              FROM core_invest.recurring_deposits WHERE deposit_id = $1`
	var d RecurringDeposit
	err := r.db.QueryRow(ctx, query, id).Scan(&d.DepositID, &d.CustomerID, &d.PortfolioID, &d.AmountUSD, &d.Frequency, &d.BankAccount, &d.Status, &d.NextChargeAt, &d.CreatedAt)
	if err != nil {
		return nil, fmt.Errorf("failed to get recurring deposit: %w", err)
	}
	return &d, nil
}

func (r *pgxRepository) AdvanceRecurringDepositSchedule(ctx context.Context, id string, nextChargeAt time.Time) error {
	if r.db == nil {
		return fmt.Errorf("database connection is nil")
	}
	query := `UPDATE core_invest.recurring_deposits
              SET next_charge_at = $2
              WHERE deposit_id = $1`
	_, err := r.db.Exec(ctx, query, id, nextChargeAt)
	return err
}
