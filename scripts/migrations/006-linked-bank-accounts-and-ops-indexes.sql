-- 006-linked-bank-accounts-and-ops-indexes.sql
-- Idempotent migration (Phase 18 / 7.69-7.70): core_invest.linked_bank_accounts
-- plus secondary indexes for ops.it_tickets / ops.ticket_comments.

-- +goose Up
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

-- Ops ticket/comment secondary indexes (Phase 18 / 7.69)
CREATE INDEX IF NOT EXISTS idx_it_tickets_created
    ON ops.it_tickets (created_at DESC, ticket_id DESC);

CREATE INDEX IF NOT EXISTS idx_it_tickets_state_created
    ON ops.it_tickets (state, created_at DESC);

CREATE INDEX IF NOT EXISTS idx_it_tickets_customer
    ON ops.it_tickets (customer_id) WHERE customer_id IS NOT NULL;

CREATE INDEX IF NOT EXISTS idx_ticket_comments_ticket_created
    ON ops.ticket_comments (ticket_id, created_at);
