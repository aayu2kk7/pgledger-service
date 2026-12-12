-- Application-layer payment state; ledger tables and functions remain unchanged.
CREATE TABLE pgledger_payment_intents (
    id TEXT PRIMARY KEY DEFAULT pgledger_generate_id('pgpi'),
    idempotency_key TEXT NOT NULL UNIQUE,
    from_account_id TEXT NOT NULL REFERENCES pgledger_accounts (id),
    to_account_id TEXT NOT NULL REFERENCES pgledger_accounts (id),
    amount NUMERIC NOT NULL CHECK (amount > 0 AND amount < 'Infinity'::NUMERIC),
    currency TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'pending'
        CHECK (status IN ('pending', 'succeeded', 'failed', 'cancelled')),
    ledger_transfer_id TEXT UNIQUE REFERENCES pgledger_transfers (id),
    failure_reason TEXT,
    event_at TIMESTAMPTZ,
    metadata JSONB,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (from_account_id <> to_account_id),
    CHECK (
        (status = 'succeeded' AND ledger_transfer_id IS NOT NULL AND failure_reason IS NULL)
        OR (status = 'failed' AND ledger_transfer_id IS NULL AND failure_reason IS NOT NULL)
        OR (status IN ('pending', 'cancelled') AND ledger_transfer_id IS NULL AND failure_reason IS NULL)
    )
);

CREATE INDEX ON pgledger_payment_intents (created_at DESC);
