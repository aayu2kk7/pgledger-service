-- Merchant identity and ownership for the HTTP application layer.
-- The underlying pgledger tables and functions remain unchanged.
CREATE TABLE pgledger_merchants (
    id TEXT PRIMARY KEY DEFAULT pgledger_generate_id('pgme'),
    name TEXT NOT NULL CHECK (length(btrim(name)) > 0),
    is_legacy BOOLEAN NOT NULL DEFAULT FALSE,
    status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'suspended')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX pgledger_merchants_one_legacy ON pgledger_merchants (is_legacy) WHERE is_legacy;

CREATE TABLE pgledger_customers (
    id TEXT PRIMARY KEY DEFAULT pgledger_generate_id('pgcu'),
    merchant_id TEXT NOT NULL REFERENCES pgledger_merchants (id),
    external_id TEXT NOT NULL,
    name TEXT NOT NULL CHECK (length(btrim(name)) > 0),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (merchant_id, external_id),
    UNIQUE (id, merchant_id)
);

CREATE TABLE pgledger_merchant_api_keys (
    key_id TEXT NOT NULL UNIQUE,
    key_hash BYTEA PRIMARY KEY,
    merchant_id TEXT NOT NULL REFERENCES pgledger_merchants (id),
    role TEXT NOT NULL CHECK (role IN ('merchant', 'viewer')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    revoked_at TIMESTAMPTZ
);

CREATE INDEX ON pgledger_merchant_api_keys (merchant_id) WHERE revoked_at IS NULL;

CREATE TABLE pgledger_account_owners (
    account_id TEXT PRIMARY KEY REFERENCES pgledger_accounts (id),
    merchant_id TEXT NOT NULL REFERENCES pgledger_merchants (id),
    customer_id TEXT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    FOREIGN KEY (customer_id, merchant_id) REFERENCES pgledger_customers (id, merchant_id)
);

CREATE INDEX ON pgledger_account_owners (merchant_id, account_id);
CREATE INDEX ON pgledger_account_owners (customer_id) WHERE customer_id IS NOT NULL;

-- Give existing accounts and intents a single legacy demo owner so the old
-- Basic Auth demo keeps working after the migration.
WITH legacy_merchant AS (
    INSERT INTO pgledger_merchants (name, is_legacy)
    VALUES ('Legacy demo merchant', TRUE)
    RETURNING id
)
INSERT INTO pgledger_account_owners (account_id, merchant_id)
SELECT accounts.id, legacy_merchant.id
FROM pgledger_accounts AS accounts
CROSS JOIN legacy_merchant;

ALTER TABLE pgledger_payment_intents ADD COLUMN merchant_id TEXT;
ALTER TABLE pgledger_payment_intents ADD COLUMN customer_id TEXT;

UPDATE pgledger_payment_intents AS intents
SET merchant_id = owners.merchant_id
FROM pgledger_account_owners AS owners
WHERE owners.account_id = intents.from_account_id;

ALTER TABLE pgledger_payment_intents ALTER COLUMN merchant_id SET NOT NULL;
ALTER TABLE pgledger_payment_intents
    ADD CONSTRAINT pgledger_payment_intents_merchant_fk
    FOREIGN KEY (merchant_id) REFERENCES pgledger_merchants (id);
ALTER TABLE pgledger_payment_intents
    ADD CONSTRAINT pgledger_payment_intents_customer_merchant_fk
    FOREIGN KEY (customer_id, merchant_id) REFERENCES pgledger_customers (id, merchant_id);

ALTER TABLE pgledger_payment_intents
    DROP CONSTRAINT pgledger_payment_intents_idempotency_key_key;
ALTER TABLE pgledger_payment_intents
    ADD CONSTRAINT pgledger_payment_intents_merchant_idempotency_key
    UNIQUE (merchant_id, idempotency_key);

CREATE INDEX ON pgledger_payment_intents (merchant_id, created_at DESC);
CREATE INDEX ON pgledger_payment_intents (customer_id, created_at DESC)
    WHERE customer_id IS NOT NULL;

-- Accounts created through the existing SQL API remain owned by the legacy
-- demo tenant unless the HTTP merchant API assigns them during the same tx.
CREATE FUNCTION pgledger_assign_legacy_account_owner() RETURNS TRIGGER
LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO pgledger_account_owners (account_id, merchant_id)
    SELECT NEW.id, id FROM pgledger_merchants WHERE is_legacy;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'legacy merchant is missing; cannot assign default account owner';
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER pgledger_accounts_legacy_owner
AFTER INSERT ON pgledger_accounts
FOR EACH ROW EXECUTE FUNCTION pgledger_assign_legacy_account_owner();
