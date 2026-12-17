-- Orange Cat Investments (OCI) Platform Database Initialization Script
-- PostgreSQL 16 Architecture & Schema Layout

CREATE EXTENSION IF NOT EXISTS "uuid-ossp";
CREATE EXTENSION IF NOT EXISTS "pgcrypto";
CREATE EXTENSION IF NOT EXISTS "pg_stat_statements";

DO $$
BEGIN
  IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'oci_monitor') THEN
    CREATE ROLE oci_monitor WITH LOGIN PASSWORD 'oci_secure_pass';
  ELSE
    ALTER ROLE oci_monitor WITH PASSWORD 'oci_secure_pass';
  END IF;
END
$$;
GRANT pg_monitor TO oci_monitor;

-- Function to generate RFC 4122 compliant UUIDv7 in PostgreSQL 16
CREATE OR REPLACE FUNCTION gen_random_uuid_v7()
RETURNS uuid AS $$
DECLARE
    v_time timestamp with time zone := clock_timestamp();
    v_secs bigint := extract(epoch from v_time);
    v_msec bigint := (extract(milliseconds from v_time)::bigint) % 1000;
    v_timestamp bigint := (v_secs * 1000) + v_msec;
    v_timestamp_hex text := lpad(to_hex(v_timestamp), 12, '0');
    v_bytes bytea := decode(v_timestamp_hex || encode(gen_random_bytes(10), 'hex'), 'hex');
BEGIN
    -- Set version to 7 (bits 48-51 to 0111)
    v_bytes := set_byte(v_bytes, 6, (get_byte(v_bytes, 6) & 15) | 112);
    -- Set variant to RFC 4122 (bits 64-65 to 10)
    v_bytes := set_byte(v_bytes, 8, (get_byte(v_bytes, 8) & 63) | 128);
    RETURN encode(v_bytes, 'hex')::uuid;
END;
$$ LANGUAGE plpgsql VOLATILE;

-- Create Isolated Schemas
CREATE SCHEMA IF NOT EXISTS workforce;
CREATE SCHEMA IF NOT EXISTS facilities;
CREATE SCHEMA IF NOT EXISTS core_invest;
CREATE SCHEMA IF NOT EXISTS ops;

--------------------------------------------------------------------------------
-- WORKFORCE SCHEMA
--------------------------------------------------------------------------------

-- Employees Table (Human staff & Feline employees)
CREATE TABLE IF NOT EXISTS workforce.employees (
    employee_id UUID PRIMARY KEY DEFAULT gen_random_uuid_v7(),
    employee_type VARCHAR(20) NOT NULL CHECK (employee_type IN ('human', 'feline')),
    first_name VARCHAR(100) NOT NULL,
    last_name VARCHAR(100),
    email VARCHAR(255) UNIQUE,
    role_title VARCHAR(100) NOT NULL,
    department VARCHAR(100) NOT NULL,
    status VARCHAR(20) NOT NULL DEFAULT 'onboarding' CHECK (status IN ('onboarding', 'active', 'on_leave', 'separated', 'retired')),
    hired_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT chk_human_email CHECK (employee_type <> 'human' OR email IS NOT NULL)
);

-- Onboarding Checklists
CREATE TABLE IF NOT EXISTS workforce.onboarding_checklists (
    checklist_id UUID PRIMARY KEY DEFAULT gen_random_uuid_v7(),
    employee_id UUID NOT NULL REFERENCES workforce.employees(employee_id) ON DELETE CASCADE,
    task_name VARCHAR(255) NOT NULL,
    category VARCHAR(50) NOT NULL CHECK (category IN ('hardware', 'access', 'dietary', 'medical', 'training')),
    is_completed BOOLEAN NOT NULL DEFAULT FALSE,
    completed_at TIMESTAMPTZ,
    assigned_to UUID REFERENCES workforce.employees(employee_id),
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- Feline Care Schedules
CREATE TABLE IF NOT EXISTS workforce.care_schedules (
    schedule_id UUID PRIMARY KEY DEFAULT gen_random_uuid_v7(),
    feline_id UUID NOT NULL REFERENCES workforce.employees(employee_id) ON DELETE CASCADE,
    dietary_plan TEXT NOT NULL,
    feeding_times TEXT[] NOT NULL,
    special_medical_needs TEXT,
    preferred_perch_zone VARCHAR(100),
    emergency_medical_hold BOOLEAN NOT NULL DEFAULT FALSE,
    caretaker_id UUID REFERENCES workforce.employees(employee_id),
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT uq_workforce_care_schedules_feline_id UNIQUE (feline_id)
);

-- Review Cycles (Performance reviews for humans, Health/Care assessments for felines)
CREATE TABLE IF NOT EXISTS workforce.review_cycles (
    review_id UUID PRIMARY KEY DEFAULT gen_random_uuid_v7(),
    employee_id UUID NOT NULL REFERENCES workforce.employees(employee_id) ON DELETE CASCADE,
    review_type VARCHAR(30) NOT NULL CHECK (review_type IN ('performance', 'feline_health_assessment')),
    review_period VARCHAR(50) NOT NULL DEFAULT '2026-Q3',
    phase VARCHAR(30) NOT NULL DEFAULT 'self_appraisal' CHECK (phase IN ('self_appraisal', 'peer_feedback', 'manager_review', 'completed')),
    scheduled_for DATE NOT NULL,
    status VARCHAR(20) NOT NULL DEFAULT 'scheduled' CHECK (status IN ('scheduled', 'in_progress', 'completed', 'overdue')),
    reviewer_id UUID REFERENCES workforce.employees(employee_id),
    score DECIMAL(3, 2),
    notes TEXT,
    self_appraisal TEXT,
    self_score DECIMAL(3, 2),
    peer_feedback TEXT,
    peer_score DECIMAL(3, 2),
    peer_reviewer_id UUID REFERENCES workforce.employees(employee_id),
    manager_assessment TEXT,
    manager_score DECIMAL(3, 2),
    kpi_ratings JSONB,
    wellness_audit_score DECIMAL(3, 2),
    habitat_recommendations TEXT,
    clinical_auditor_id UUID REFERENCES workforce.employees(employee_id),
    vhr_record_id UUID,
    completed_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- Leave Requests
CREATE TABLE IF NOT EXISTS workforce.leave_requests (
    leave_id UUID PRIMARY KEY DEFAULT gen_random_uuid_v7(),
    employee_id UUID NOT NULL REFERENCES workforce.employees(employee_id) ON DELETE CASCADE,
    leave_type VARCHAR(30) NOT NULL CHECK (leave_type IN ('vacation', 'sick', 'catnip_break', 'sabbatical')),
    start_date DATE NOT NULL,
    end_date DATE NOT NULL,
    status VARCHAR(20) NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'rejected', 'cancelled')),
    reason TEXT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT chk_leave_dates CHECK (end_date >= start_date)
);

-- Electronic Veterinary Health Records (VHR)
CREATE TABLE IF NOT EXISTS workforce.vhr_records (
    record_id UUID PRIMARY KEY DEFAULT gen_random_uuid_v7(),
    feline_id UUID NOT NULL REFERENCES workforce.employees(employee_id) ON DELETE CASCADE,
    veterinarian_id UUID REFERENCES workforce.employees(employee_id),
    visit_date DATE NOT NULL,
    weight_kg DECIMAL(4, 2) NOT NULL,
    dental_score INT NOT NULL CHECK (dental_score BETWEEN 1 AND 5),
    vaccination_status VARCHAR(100) NOT NULL,
    prescriptions TEXT,
    clinical_notes TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- Cross-Species Workplace Incidents & Conflict Logging
CREATE TABLE IF NOT EXISTS workforce.incidents (
    incident_id UUID PRIMARY KEY DEFAULT gen_random_uuid_v7(),
    title VARCHAR(200) NOT NULL,
    category VARCHAR(50) NOT NULL CHECK (category IN ('perch_dispute', 'spillage', 'unauthorized_treat', 'habitat_disruption')),
    involved_feline_id UUID REFERENCES workforce.employees(employee_id),
    involved_human_id UUID REFERENCES workforce.employees(employee_id),
    severity VARCHAR(20) NOT NULL DEFAULT 'low' CHECK (severity IN ('low', 'medium', 'high', 'critical')),
    status VARCHAR(20) NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'under_review', 'resolved')),
    description TEXT NOT NULL,
    resolution_notes TEXT,
    reported_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    resolved_at TIMESTAMPTZ
);

-- Executive Management & BI Reports
CREATE TABLE IF NOT EXISTS workforce.executive_reports (
    report_id VARCHAR(64) PRIMARY KEY,
    period VARCHAR(16) NOT NULL,
    title VARCHAR(255) NOT NULL,
    status VARCHAR(32) NOT NULL DEFAULT 'archived',
    total_revenue NUMERIC(15, 2) NOT NULL DEFAULT 0.00,
    operating_expenses NUMERIC(15, 2) NOT NULL DEFAULT 0.00,
    payroll_expenses NUMERIC(15, 2) NOT NULL DEFAULT 0.00,
    net_profit NUMERIC(15, 2) NOT NULL DEFAULT 0.00,
    operational_burn NUMERIC(15, 2) NOT NULL DEFAULT 0.00,
    cash_reserves NUMERIC(15, 2) NOT NULL DEFAULT 0.00,
    runway_months NUMERIC(6, 2) NOT NULL DEFAULT 0.00,
    total_headcount INT NOT NULL DEFAULT 0,
    human_headcount INT NOT NULL DEFAULT 0,
    feline_headcount INT NOT NULL DEFAULT 0,
    attendance_rate NUMERIC(5, 2) NOT NULL DEFAULT 0.00,
    overtime_hours NUMERIC(8, 2) NOT NULL DEFAULT 0.00,
    timesheets_approved INT NOT NULL DEFAULT 0,
    webdav_path_pdf VARCHAR(512),
    webdav_path_csv VARCHAR(512),
    csv_content TEXT,
    pdf_content BYTEA,
    generated_by VARCHAR(64) NOT NULL DEFAULT 'system-reporting-worker',
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_workforce_executive_reports_period ON workforce.executive_reports(period);

--------------------------------------------------------------------------------
-- FACILITIES SCHEMA
--------------------------------------------------------------------------------

-- Location Zones
CREATE TABLE IF NOT EXISTS facilities.location_zones (
    zone_id UUID PRIMARY KEY DEFAULT gen_random_uuid_v7(),
    name VARCHAR(100) NOT NULL UNIQUE,
    building VARCHAR(100) NOT NULL,
    floor_level INT NOT NULL,
    description TEXT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- Hardware Assets (Edge cameras, Habitat gateways, Network switches, Laptops, Workstations, Pebble watches)
CREATE TABLE IF NOT EXISTS facilities.hardware_assets (
    asset_id UUID PRIMARY KEY DEFAULT gen_random_uuid_v7(),
    serial_number VARCHAR(100) NOT NULL UNIQUE,
    asset_type VARCHAR(50) NOT NULL CHECK (asset_type IN ('edge_camera', 'gateway', 'networking_switch', 'laptop', 'workstation', 'pebble_watch', 'smartphone')),
    model VARCHAR(100) NOT NULL,
    status VARCHAR(30) NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'maintenance_required', 'offline', 'pending_return', 'decommissioned')),
    zone_id UUID REFERENCES facilities.location_zones(zone_id),
    assigned_employee_id UUID REFERENCES workforce.employees(employee_id),
    last_ping_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_hardware_assets_created_at ON facilities.hardware_assets (created_at DESC);

-- Environmental Telemetry (HVAC, Lux, Decibels)
CREATE TABLE IF NOT EXISTS facilities.environmental_telemetry (
    telemetry_id UUID PRIMARY KEY DEFAULT gen_random_uuid_v7(),
    zone_id UUID NOT NULL REFERENCES facilities.location_zones(zone_id) ON DELETE CASCADE,
    temperature_c DECIMAL(4,2) NOT NULL,
    relative_humidity_pct DECIMAL(5,2) NOT NULL,
    light_intensity_lux DECIMAL(8,2) NOT NULL,
    noise_level_db DECIMAL(5,2) NOT NULL,
    recorded_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- ML Model Registry
CREATE TABLE IF NOT EXISTS core_invest.ml_models (
    model_id UUID PRIMARY KEY DEFAULT gen_random_uuid_v7(),
    model_name VARCHAR(100) NOT NULL UNIQUE,
    version VARCHAR(50) NOT NULL,
    accuracy DECIMAL(5,4) NOT NULL,
    status VARCHAR(20) NOT NULL DEFAULT 'active',
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- ML Model Drift Logs
CREATE TABLE IF NOT EXISTS core_invest.model_drift_logs (
    drift_id UUID PRIMARY KEY DEFAULT gen_random_uuid_v7(),
    model_id UUID NOT NULL REFERENCES core_invest.ml_models(model_id) ON DELETE CASCADE,
    confidence_drift DECIMAL(5,4) NOT NULL,
    lighting_condition VARCHAR(50) NOT NULL,
    evaluated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- Developer API Keys
CREATE TABLE IF NOT EXISTS core_invest.customer_api_keys (
    key_id UUID PRIMARY KEY DEFAULT gen_random_uuid_v7(),
    customer_id VARCHAR(100) NOT NULL,
    key_prefix VARCHAR(20) NOT NULL,
    key_hash VARCHAR(128) NOT NULL,
    name VARCHAR(100) NOT NULL,
    status VARCHAR(20) NOT NULL DEFAULT 'active',
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- Webhook Subscriptions
CREATE TABLE IF NOT EXISTS core_invest.webhook_subscriptions (
    subscription_id UUID PRIMARY KEY DEFAULT gen_random_uuid_v7(),
    customer_id VARCHAR(100) NOT NULL,
    target_url TEXT NOT NULL,
    events TEXT[] NOT NULL,
    secret VARCHAR(100) NOT NULL,
    status VARCHAR(20) NOT NULL DEFAULT 'active',
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- Maintenance Tickets
CREATE TABLE IF NOT EXISTS facilities.maintenance_tickets (
    ticket_id UUID PRIMARY KEY DEFAULT gen_random_uuid_v7(),
    asset_id UUID NOT NULL REFERENCES facilities.hardware_assets(asset_id) ON DELETE CASCADE,
    title VARCHAR(200) NOT NULL,
    description TEXT NOT NULL,
    priority VARCHAR(20) NOT NULL DEFAULT 'medium' CHECK (priority IN ('low', 'medium', 'high', 'critical')),
    status VARCHAR(20) NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'in_progress', 'resolved', 'closed')),
    assigned_technician_id UUID REFERENCES workforce.employees(employee_id),
    reported_by UUID REFERENCES workforce.employees(employee_id),
    resolved_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- Firmware Releases (OTA updates for edge devices)
CREATE TABLE IF NOT EXISTS facilities.firmware_releases (
    release_id UUID PRIMARY KEY DEFAULT gen_random_uuid_v7(),
    device_type VARCHAR(50) NOT NULL CHECK (device_type IN ('edge_camera', 'gateway', 'networking_switch', 'pebble_watch', 'workstation', 'smartphone')),
    version VARCHAR(50) NOT NULL,
    file_url TEXT NOT NULL,
    checksum VARCHAR(64) NOT NULL,
    min_hardware_version VARCHAR(50),
    cosign_signature TEXT NOT NULL DEFAULT '',
    status VARCHAR(20) NOT NULL DEFAULT 'draft' CHECK (status IN ('draft', 'published', 'deprecated')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT uq_device_version UNIQUE (device_type, version)
);
ALTER TABLE facilities.firmware_releases ADD COLUMN IF NOT EXISTS cosign_signature TEXT NOT NULL DEFAULT '';

-- Maintenance Logs (Offline field maintenance logs synced via mobile app)
CREATE TABLE IF NOT EXISTS facilities.maintenance_logs (
    log_id UUID PRIMARY KEY DEFAULT gen_random_uuid_v7(),
    ticket_id UUID REFERENCES facilities.maintenance_tickets(ticket_id) ON DELETE SET NULL,
    asset_id UUID NOT NULL REFERENCES facilities.hardware_assets(asset_id) ON DELETE CASCADE,
    technician_id UUID REFERENCES workforce.employees(employee_id),
    qr_code_scanned VARCHAR(255) NOT NULL,
    action_taken TEXT NOT NULL,
    notes TEXT,
    synced_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- Device OTA Jobs (Tracking OTA deployment pipeline status per asset)
CREATE TABLE IF NOT EXISTS facilities.device_ota_jobs (
    job_id UUID PRIMARY KEY DEFAULT gen_random_uuid_v7(),
    asset_id UUID NOT NULL REFERENCES facilities.hardware_assets(asset_id) ON DELETE CASCADE,
    release_id UUID NOT NULL REFERENCES facilities.firmware_releases(release_id) ON DELETE CASCADE,
    status VARCHAR(20) NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'downloading', 'applying', 'completed', 'failed')),
    error_message TEXT,
    scheduled_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    completed_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

--------------------------------------------------------------------------------
-- CORE_INVEST SCHEMA
--------------------------------------------------------------------------------

-- Cat Observation Events
CREATE TABLE IF NOT EXISTS core_invest.observation_events (
    event_id UUID PRIMARY KEY DEFAULT gen_random_uuid_v7(),
    camera_asset_id UUID NOT NULL REFERENCES facilities.hardware_assets(asset_id),
    feline_id UUID REFERENCES workforce.employees(employee_id),
    activity_type VARCHAR(50) NOT NULL CHECK (activity_type IN ('zooming', 'napping', 'perched', 'eating', 'grooming', 'playful_pounce')),
    confidence_score DECIMAL(5, 4) NOT NULL CHECK (confidence_score BETWEEN 0.0000 AND 1.0000),
    duration_seconds INT NOT NULL DEFAULT 0,
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    observed_at TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- Investment Allocation Strategies
CREATE TABLE IF NOT EXISTS core_invest.allocation_strategies (
    strategy_id UUID PRIMARY KEY DEFAULT gen_random_uuid_v7(),
    name VARCHAR(100) NOT NULL UNIQUE,
    trigger_activity VARCHAR(50) NOT NULL,
    action_type VARCHAR(20) NOT NULL CHECK (action_type IN ('buy', 'sell', 'rebalance', 'hold')),
    target_asset_symbol VARCHAR(20) NOT NULL,
    multiplier DECIMAL(6, 4) NOT NULL DEFAULT 1.0000,
    is_active BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- Investment Portfolios
CREATE TABLE IF NOT EXISTS core_invest.investment_portfolios (
    portfolio_id UUID PRIMARY KEY DEFAULT gen_random_uuid_v7(),
    customer_id UUID NOT NULL, -- ZITADEL Subject / External Customer ID
    account_name VARCHAR(100) NOT NULL,
    total_balance_usd DECIMAL(14, 2) NOT NULL DEFAULT 0.00,
    cash_balance_usd DECIMAL(14, 2) NOT NULL DEFAULT 0.00,
    status VARCHAR(20) NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'suspended', 'closed')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- Portfolio Snapshots
CREATE TABLE IF NOT EXISTS core_invest.portfolio_snapshots (
    snapshot_id UUID PRIMARY KEY DEFAULT gen_random_uuid_v7(),
    portfolio_id UUID NOT NULL REFERENCES core_invest.investment_portfolios(portfolio_id) ON DELETE CASCADE,
    valuation_usd DECIMAL(14, 2) NOT NULL,
    holdings_summary JSONB NOT NULL DEFAULT '{}'::jsonb,
    triggered_by_event_id UUID REFERENCES core_invest.observation_events(event_id),
    snapshot_type VARCHAR(20) NOT NULL DEFAULT 'observation' CHECK (snapshot_type IN ('observation', 'daily_eod')),
    snapshot_date DATE,
    cash_usd DECIMAL(14, 2) NOT NULL DEFAULT 0.00,
    equity_usd DECIMAL(14, 2) NOT NULL DEFAULT 0.00,
    daily_return_pct DECIMAL(8, 4) NOT NULL DEFAULT 0.0000,
    snapshot_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

ALTER TABLE core_invest.portfolio_snapshots
    ADD COLUMN IF NOT EXISTS snapshot_type VARCHAR(20) NOT NULL DEFAULT 'observation',
    ADD COLUMN IF NOT EXISTS snapshot_date DATE,
    ADD COLUMN IF NOT EXISTS cash_usd DECIMAL(14, 2) NOT NULL DEFAULT 0.00,
    ADD COLUMN IF NOT EXISTS equity_usd DECIMAL(14, 2) NOT NULL DEFAULT 0.00,
    ADD COLUMN IF NOT EXISTS daily_return_pct DECIMAL(8, 4) NOT NULL DEFAULT 0.0000;

CREATE UNIQUE INDEX IF NOT EXISTS uq_portfolio_daily_eod_snapshot
    ON core_invest.portfolio_snapshots (portfolio_id, snapshot_date)
    WHERE snapshot_type = 'daily_eod';

-- Portfolio Holdings (Granular Equity / Asset Positions per Portfolio)
CREATE TABLE IF NOT EXISTS core_invest.portfolio_holdings (
    holding_id UUID PRIMARY KEY DEFAULT gen_random_uuid_v7(),
    portfolio_id UUID NOT NULL REFERENCES core_invest.investment_portfolios(portfolio_id) ON DELETE CASCADE,
    symbol VARCHAR(20) NOT NULL,
    quantity DECIMAL(14, 4) NOT NULL DEFAULT 0.0000,
    cost_basis_usd DECIMAL(14, 2) NOT NULL DEFAULT 0.00,
    avg_price_usd DECIMAL(14, 2) NOT NULL DEFAULT 0.00,
    current_price_usd DECIMAL(14, 2) NOT NULL DEFAULT 0.00,
    market_value_usd DECIMAL(14, 2) NOT NULL DEFAULT 0.00,
    unrealized_gain_usd DECIMAL(14, 2) NOT NULL DEFAULT 0.00,
    unrealized_gain_pct DECIMAL(7, 4) NOT NULL DEFAULT 0.0000,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT uq_portfolio_symbol UNIQUE (portfolio_id, symbol)
);

-- Tax Lot Sales (Itemized Capital Dispositions for IRS Form 1099-B Tax Reporting)
CREATE TABLE IF NOT EXISTS core_invest.tax_lot_sales (
    lot_id UUID PRIMARY KEY DEFAULT gen_random_uuid_v7(),
    portfolio_id UUID NOT NULL REFERENCES core_invest.investment_portfolios(portfolio_id) ON DELETE CASCADE,
    symbol VARCHAR(20) NOT NULL,
    description VARCHAR(100) NOT NULL,
    quantity DECIMAL(14, 4) NOT NULL DEFAULT 0.0000,
    date_acquired DATE NOT NULL,
    date_sold DATE NOT NULL,
    gross_proceeds_usd DECIMAL(14, 2) NOT NULL DEFAULT 0.00,
    cost_basis_usd DECIMAL(14, 2) NOT NULL DEFAULT 0.00,
    wash_sale_loss_disallowed DECIMAL(14, 2) NOT NULL DEFAULT 0.00,
    realized_gain_loss_usd DECIMAL(14, 2) NOT NULL DEFAULT 0.00,
    is_short_term BOOLEAN NOT NULL DEFAULT TRUE,
    tax_year INT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- Camera Streams (Real-time WebRTC/RTSP Computer Vision Stream Ingestion)
CREATE TABLE IF NOT EXISTS core_invest.camera_streams (
    stream_id UUID PRIMARY KEY DEFAULT gen_random_uuid_v7(),
    camera_asset_id UUID NOT NULL REFERENCES facilities.hardware_assets(asset_id) ON DELETE CASCADE,
    stream_url VARCHAR(500) NOT NULL,
    protocol VARCHAR(20) NOT NULL CHECK (protocol IN ('rtsp', 'webrtc')),
    status VARCHAR(20) NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'idle', 'error')),
    ingest_settings JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- Brokerage Orders (Automated Brokerage Execution)
CREATE TABLE IF NOT EXISTS core_invest.brokerage_orders (
    order_id UUID PRIMARY KEY DEFAULT gen_random_uuid_v7(),
    portfolio_id UUID NOT NULL REFERENCES core_invest.investment_portfolios(portfolio_id) ON DELETE CASCADE,
    strategy_id UUID REFERENCES core_invest.allocation_strategies(strategy_id),
    event_id UUID REFERENCES core_invest.observation_events(event_id),
    broker_name VARCHAR(100) NOT NULL,
    symbol VARCHAR(20) NOT NULL,
    side VARCHAR(10) NOT NULL CHECK (side IN ('buy', 'sell')),
    quantity DECIMAL(14, 4) NOT NULL,
    price DECIMAL(14, 4) NOT NULL,
    status VARCHAR(20) NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'executed', 'failed', 'cancelled')),
    executed_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- Recurring ACH Deposits
CREATE TABLE IF NOT EXISTS core_invest.recurring_deposits (
    deposit_id UUID PRIMARY KEY DEFAULT gen_random_uuid_v7(),
    customer_id VARCHAR(100) NOT NULL,
    portfolio_id UUID NOT NULL REFERENCES core_invest.investment_portfolios(portfolio_id) ON DELETE CASCADE,
    amount_usd DECIMAL(14,2) NOT NULL,
    frequency VARCHAR(20) NOT NULL CHECK (frequency IN ('weekly', 'biweekly', 'monthly')),
    bank_account VARCHAR(100) NOT NULL,
    status VARCHAR(20) NOT NULL DEFAULT 'active',
    next_charge_at TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- Linked Bank Accounts (customer-authorized external bank account links; Phase 18 / 7.70)
CREATE TABLE IF NOT EXISTS core_invest.linked_bank_accounts (
    link_id UUID PRIMARY KEY DEFAULT gen_random_uuid_v7(),
    customer_id VARCHAR(100) NOT NULL,
    external_account_id VARCHAR(100) NOT NULL,
    institution_name VARCHAR(100) NOT NULL DEFAULT '',
    account_mask VARCHAR(16) NOT NULL DEFAULT '',
    status VARCHAR(20) NOT NULL DEFAULT 'active',
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE (customer_id, external_account_id)
);

CREATE INDEX IF NOT EXISTS idx_linked_bank_accounts_customer
    ON core_invest.linked_bank_accounts (customer_id);

-- Backtest Runs (Dynamic Backtesting Workbench)
CREATE TABLE IF NOT EXISTS core_invest.backtest_runs (
    backtest_id UUID PRIMARY KEY DEFAULT gen_random_uuid_v7(),
    strategy_id UUID NOT NULL REFERENCES core_invest.allocation_strategies(strategy_id) ON DELETE CASCADE,
    start_date TIMESTAMPTZ NOT NULL,
    end_date TIMESTAMPTZ NOT NULL,
    parameters JSONB NOT NULL DEFAULT '{}'::jsonb,
    results JSONB NOT NULL DEFAULT '{}'::jsonb,
    status VARCHAR(20) NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'running', 'completed', 'failed')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- Investment Statements & Tax Documentation (Form 1099-B & Monthly Summaries)
CREATE TABLE IF NOT EXISTS core_invest.investment_statements (
    statement_id UUID PRIMARY KEY DEFAULT gen_random_uuid_v7(),
    portfolio_id UUID NOT NULL REFERENCES core_invest.investment_portfolios(portfolio_id) ON DELETE CASCADE,
    customer_id VARCHAR(100) NOT NULL,
    statement_type VARCHAR(50) NOT NULL CHECK (statement_type IN ('monthly_summary', 'form_1099b')),
    period VARCHAR(50) NOT NULL,
    tax_year INT NOT NULL,
    title VARCHAR(200) NOT NULL,
    file_name VARCHAR(200) NOT NULL,
    total_proceeds_usd DECIMAL(14,2) NOT NULL DEFAULT 0.00,
    net_gain_usd DECIMAL(14,2) NOT NULL DEFAULT 0.00,
    status VARCHAR(20) NOT NULL DEFAULT 'available' CHECK (status IN ('available', 'generating', 'archived')),
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- GDPR Right to be Forgotten Erasure Certificates (Article 17 Audit Trail)
CREATE TABLE IF NOT EXISTS core_invest.gdpr_erasure_certificates (
    certificate_id UUID PRIMARY KEY DEFAULT gen_random_uuid_v7(),
    customer_id_hash VARCHAR(128) NOT NULL,
    customer_email_hash VARCHAR(128) NOT NULL,
    legal_basis VARCHAR(100) NOT NULL DEFAULT 'GDPR Article 17',
    supervisory_authority VARCHAR(100) NOT NULL DEFAULT 'Orange Cat Investments Data Protection Office',
    tables_scrubbed TEXT[] NOT NULL DEFAULT '{}',
    sessions_purged_count INT NOT NULL DEFAULT 0,
    records_scrubbed_count INT NOT NULL DEFAULT 0,
    digital_signature VARCHAR(128) NOT NULL,
    compliance_statement TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

--------------------------------------------------------------------------------
-- OPS SCHEMA
--------------------------------------------------------------------------------

-- IT Tickets & Helpdesk Issue Tracking (Ingested via Forgejo Webhooks & Portals)
CREATE TABLE IF NOT EXISTS ops.it_tickets (
    ticket_id UUID PRIMARY KEY DEFAULT gen_random_uuid_v7(),
    forgejo_issue_id BIGINT UNIQUE,
    forgejo_repo VARCHAR(200) NOT NULL DEFAULT 'oci-internal/helpdesk',
    title VARCHAR(255) NOT NULL,
    body TEXT,
    state VARCHAR(20) NOT NULL DEFAULT 'open' CHECK (state IN ('open', 'closed', 'acknowledged', 'in_progress', 'resolved')),
    severity VARCHAR(20) NOT NULL DEFAULT 'medium' CHECK (severity IN ('low', 'medium', 'high', 'urgent', 'critical')),
    category VARCHAR(50) NOT NULL DEFAULT 'software' CHECK (category IN ('hardware', 'software', 'habitat', 'trading', 'general')),
    source VARCHAR(20) NOT NULL DEFAULT 'internal' CHECK (source IN ('internal', 'customer', 'system')),
    customer_id VARCHAR(100),
    assignee_username VARCHAR(100),
    author_username VARCHAR(100) NOT NULL,
    resolution_notes TEXT,
    is_urgent BOOLEAN NOT NULL DEFAULT FALSE,
    acknowledged_at TIMESTAMPTZ,
    acknowledged_by VARCHAR(100),
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- Ticket Comments & Feedback (Supports Internal Scrubbing for Customer Tickets)
CREATE TABLE IF NOT EXISTS ops.ticket_comments (
    comment_id UUID PRIMARY KEY DEFAULT gen_random_uuid_v7(),
    ticket_id UUID NOT NULL REFERENCES ops.it_tickets(ticket_id) ON DELETE CASCADE,
    author_username VARCHAR(100) NOT NULL,
    comment TEXT NOT NULL,
    is_internal BOOLEAN NOT NULL DEFAULT FALSE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- Ops ticket/comment secondary indexes (Phase 18 / 7.69)
CREATE INDEX IF NOT EXISTS idx_it_tickets_created
    ON ops.it_tickets (created_at DESC, ticket_id DESC);

CREATE INDEX IF NOT EXISTS idx_it_tickets_state_created
    ON ops.it_tickets (state, created_at DESC);

CREATE INDEX IF NOT EXISTS idx_it_tickets_customer
    ON ops.it_tickets (customer_id) WHERE customer_id IS NOT NULL;

CREATE INDEX IF NOT EXISTS idx_ticket_comments_ticket_created
    ON ops.ticket_comments (ticket_id, created_at);

--------------------------------------------------------------------------------
-- TRANSACTIONAL SQL OUTBOX TABLES (Phase 10 / 7.40)
--------------------------------------------------------------------------------

CREATE TABLE IF NOT EXISTS workforce.outbox_events (
    id BIGSERIAL PRIMARY KEY,
    event_id UUID NOT NULL UNIQUE,
    topic VARCHAR(200) NOT NULL,
    aggregate_id VARCHAR(128) NOT NULL DEFAULT '',
    payload JSONB NOT NULL,
    status VARCHAR(20) NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'processing', 'published', 'failed')),
    attempts INT NOT NULL DEFAULT 0,
    last_error TEXT,
    locked_until TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    published_at TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_workforce_outbox_pending
    ON workforce.outbox_events (created_at ASC)
    WHERE published_at IS NULL;

CREATE TABLE IF NOT EXISTS facilities.outbox_events (
    id BIGSERIAL PRIMARY KEY,
    event_id UUID NOT NULL UNIQUE,
    topic VARCHAR(200) NOT NULL,
    aggregate_id VARCHAR(128) NOT NULL DEFAULT '',
    payload JSONB NOT NULL,
    status VARCHAR(20) NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'processing', 'published', 'failed')),
    attempts INT NOT NULL DEFAULT 0,
    last_error TEXT,
    locked_until TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    published_at TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_facilities_outbox_pending
    ON facilities.outbox_events (created_at ASC)
    WHERE published_at IS NULL;

CREATE TABLE IF NOT EXISTS core_invest.outbox_events (
    id BIGSERIAL PRIMARY KEY,
    event_id UUID NOT NULL UNIQUE,
    topic VARCHAR(200) NOT NULL,
    aggregate_id VARCHAR(128) NOT NULL DEFAULT '',
    payload JSONB NOT NULL,
    status VARCHAR(20) NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'processing', 'published', 'failed')),
    attempts INT NOT NULL DEFAULT 0,
    last_error TEXT,
    locked_until TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    published_at TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_core_invest_outbox_pending
    ON core_invest.outbox_events (created_at ASC)
    WHERE published_at IS NULL;

CREATE TABLE IF NOT EXISTS ops.outbox_events (
    id BIGSERIAL PRIMARY KEY,
    event_id UUID NOT NULL UNIQUE,
    topic VARCHAR(200) NOT NULL,
    aggregate_id VARCHAR(128) NOT NULL DEFAULT '',
    payload JSONB NOT NULL,
    status VARCHAR(20) NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'processing', 'published', 'failed')),
    attempts INT NOT NULL DEFAULT 0,
    last_error TEXT,
    locked_until TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    published_at TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_ops_outbox_pending
    ON ops.outbox_events (created_at ASC)
    WHERE published_at IS NULL;

CREATE SEQUENCE IF NOT EXISTS ops.audit_logs_id_seq;

CREATE TABLE IF NOT EXISTS ops.audit_logs (
    id BIGINT PRIMARY KEY,
    actor_id VARCHAR(128) NOT NULL,
    actor_role VARCHAR(64) NOT NULL DEFAULT '',
    action VARCHAR(128) NOT NULL,
    resource_type VARCHAR(64) NOT NULL DEFAULT '',
    resource_id VARCHAR(128) NOT NULL DEFAULT '',
    metadata_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    previous_hash VARCHAR(64) NOT NULL,
    record_hash VARCHAR(64) NOT NULL UNIQUE
);

CREATE INDEX IF NOT EXISTS idx_ops_audit_logs_actor_created
    ON ops.audit_logs (actor_id, created_at DESC);

CREATE INDEX IF NOT EXISTS idx_ops_audit_logs_action_created
    ON ops.audit_logs (action, created_at DESC);


-- Phase 10 (7.41) chain-lock fix: drop any pre-existing BIGSERIAL column
-- default so the id is drawn inside ops.compute_audit_log_hash() AFTER the
-- advisory chain lock is held. A plain default would draw the sequence
-- before the lock, letting concurrent inserts acquire the lock in reverse
-- id order and build a chain that ascending-id verification rejects.
ALTER TABLE ops.audit_logs ALTER COLUMN id DROP DEFAULT;

CREATE OR REPLACE FUNCTION ops.prevent_audit_log_mutation()
RETURNS TRIGGER AS $$
BEGIN
    RAISE EXCEPTION 'ops.audit_logs is append-only: % operations are strictly prohibited', TG_OP
        USING ERRCODE = '42501';
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS trg_ops_audit_logs_no_update_delete ON ops.audit_logs;
CREATE TRIGGER trg_ops_audit_logs_no_update_delete
    BEFORE UPDATE OR DELETE ON ops.audit_logs
    FOR EACH ROW EXECUTE FUNCTION ops.prevent_audit_log_mutation();

DROP TRIGGER IF EXISTS trg_ops_audit_logs_no_truncate ON ops.audit_logs;
CREATE TRIGGER trg_ops_audit_logs_no_truncate
    BEFORE TRUNCATE ON ops.audit_logs
    FOR EACH STATEMENT EXECUTE FUNCTION ops.prevent_audit_log_mutation();

CREATE OR REPLACE FUNCTION ops.compute_audit_log_hash()
RETURNS TRIGGER AS $$
DECLARE
    prev_hash TEXT;
    canonical_ts TEXT;
    payload TEXT;
BEGIN
    PERFORM pg_advisory_xact_lock(741001);

    -- Serialize ID allocation with the hash calculation: the id is drawn
    -- from the chain sequence only while the lock is held, so ascending id
    -- order always matches hash-chain order under concurrent appends.
    IF NEW.id IS NULL THEN
        NEW.id := nextval('ops.audit_logs_id_seq');
    END IF;

    IF NEW.created_at IS NULL THEN
        NEW.created_at := CURRENT_TIMESTAMP;
    END IF;
    IF NEW.metadata_json IS NULL THEN
        NEW.metadata_json := '{}'::jsonb;
    END IF;

    SELECT record_hash INTO prev_hash
    FROM ops.audit_logs
    ORDER BY id DESC
    LIMIT 1;

    IF prev_hash IS NULL THEN
        prev_hash := 'GENESIS';
    END IF;

    NEW.previous_hash := prev_hash;
    canonical_ts := to_char(NEW.created_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"');
    payload := NEW.previous_hash || '|' ||
               NEW.actor_id || '|' ||
               COALESCE(NEW.actor_role, '') || '|' ||
               NEW.action || '|' ||
               COALESCE(NEW.resource_type, '') || '|' ||
               COALESCE(NEW.resource_id, '') || '|' ||
               NEW.metadata_json::text || '|' ||
               canonical_ts;
    NEW.record_hash := encode(sha256(convert_to(payload, 'UTF8')), 'hex');
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS trg_ops_audit_logs_compute_hash ON ops.audit_logs;
CREATE TRIGGER trg_ops_audit_logs_compute_hash
    BEFORE INSERT ON ops.audit_logs
    FOR EACH ROW EXECUTE FUNCTION ops.compute_audit_log_hash();


--------------------------------------------------------------------------------
-- PRODUCTION BOOTSTRAP: STARTER PLATFORM ADMINISTRATOR
-- Production namespace (oci-core) is kept completely clean of mock seed fixtures.
-- Only this single starter admin account is provisioned to allow the first
-- employee to log in and begin onboarding the rest of the workforce.
--------------------------------------------------------------------------------

INSERT INTO workforce.employees (
    employee_id,
    employee_type,
    first_name,
    last_name,
    email,
    role_title,
    department,
    status
) VALUES (
    '018f0000-0000-7000-8000-000000000001',
    'human',
    'Admin',
    'Officer',
    'admin@oci.local',
    'Platform Administrator & HR Lead',
    'Executive Operations',
    'active'
) ON CONFLICT (email) DO NOTHING;

-- Default Feline Allocation Strategies (referenced by Employee Portal Backtesting Workbench)
INSERT INTO core_invest.allocation_strategies (strategy_id, name, trigger_activity, action_type, target_asset_symbol, multiplier, is_active)
VALUES
    ('018f3a9a-4444-7000-8000-000000000004', 'Garfield Zoomies Multiplier', 'zooming', 'buy', 'AAPL', 1.5000, true),
    ('018f3a9a-4444-7000-8000-000000000005', 'Nap-time Hedging Strategy', 'napping', 'sell', 'TSLA', 0.7500, true),
    ('018f3a9a-4444-7000-8000-000000000006', 'Tail Flick Volatility Scalper', 'playful_pounce', 'buy', 'AAPL', 1.2500, true)
ON CONFLICT (name) DO NOTHING;
