-- Merchant webhook endpoints and a transactional outbox for payment events.
-- The trigger writes the event and its delivery rows in the same transaction
-- as the payment-intent insert/status change.
CREATE TABLE pgledger_webhook_endpoints (
    id TEXT PRIMARY KEY DEFAULT pgledger_generate_id('pgwh'),
    merchant_id TEXT NOT NULL REFERENCES pgledger_merchants (id),
    url TEXT NOT NULL,
    secret_ciphertext BYTEA NOT NULL,
    event_types TEXT[] NOT NULL DEFAULT ARRAY[
        'payment_intent.created',
        'payment_intent.succeeded',
        'payment_intent.failed',
        'payment_intent.cancelled'
    ],
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    revoked_at TIMESTAMPTZ,
    CHECK (cardinality(event_types) > 0)
);

CREATE INDEX pgledger_webhook_endpoints_active_merchant
    ON pgledger_webhook_endpoints (merchant_id, id) WHERE revoked_at IS NULL;

CREATE TABLE pgledger_webhook_events (
    id TEXT PRIMARY KEY DEFAULT pgledger_generate_id('pgwe'),
    merchant_id TEXT NOT NULL REFERENCES pgledger_merchants (id),
    payment_intent_id TEXT NOT NULL REFERENCES pgledger_payment_intents (id),
    event_type TEXT NOT NULL,
    payload JSONB NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX pgledger_webhook_events_merchant_created
    ON pgledger_webhook_events (merchant_id, created_at DESC, id DESC);

CREATE TABLE pgledger_webhook_deliveries (
    id TEXT PRIMARY KEY DEFAULT pgledger_generate_id('pgwd'),
    event_id TEXT NOT NULL REFERENCES pgledger_webhook_events (id),
    endpoint_id TEXT NOT NULL REFERENCES pgledger_webhook_endpoints (id),
    status TEXT NOT NULL DEFAULT 'pending'
        CHECK (status IN ('pending', 'processing', 'delivered', 'failed')),
    attempts INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    locked_at TIMESTAMPTZ,
    http_status INTEGER,
    last_error TEXT,
    delivered_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (event_id, endpoint_id)
);

CREATE INDEX pgledger_webhook_deliveries_ready
    ON pgledger_webhook_deliveries (next_attempt_at, created_at)
    WHERE status IN ('pending', 'processing');

CREATE FUNCTION pgledger_enqueue_payment_webhook() RETURNS TRIGGER
LANGUAGE plpgsql AS $$
DECLARE
    event_name TEXT;
    event_id TEXT;
BEGIN
    event_id := pgledger_generate_id('pgwe');
    IF TG_OP = 'INSERT' THEN
        event_name := 'payment_intent.created';
    ELSIF OLD.status IS DISTINCT FROM NEW.status THEN
        event_name := CASE NEW.status
            WHEN 'succeeded' THEN 'payment_intent.succeeded'
            WHEN 'failed' THEN 'payment_intent.failed'
            WHEN 'cancelled' THEN 'payment_intent.cancelled'
            ELSE NULL
        END;
    ELSE
        RETURN NEW;
    END IF;

    IF event_name IS NULL THEN
        RETURN NEW;
    END IF;

    INSERT INTO pgledger_webhook_events (id, merchant_id, payment_intent_id, event_type, payload)
    VALUES (
        event_id,
        NEW.merchant_id,
        NEW.id,
        event_name,
        jsonb_build_object(
            'id', event_id,
            'type', event_name,
            'created_at', now(),
            'data', jsonb_build_object(
                'payment_intent_id', NEW.id,
                'customer_id', NEW.customer_id,
                'from_account_id', NEW.from_account_id,
                'to_account_id', NEW.to_account_id,
                'amount', NEW.amount::text,
                'currency', NEW.currency,
                'status', NEW.status,
                'ledger_transfer_id', NEW.ledger_transfer_id,
                'failure_reason', NEW.failure_reason,
                'event_at', NEW.event_at,
                'metadata', NEW.metadata
            )
        )
    ) RETURNING id INTO event_id;

    INSERT INTO pgledger_webhook_deliveries (event_id, endpoint_id)
    SELECT event_id, endpoints.id
    FROM pgledger_webhook_endpoints AS endpoints
    WHERE endpoints.merchant_id = NEW.merchant_id
      AND endpoints.revoked_at IS NULL
      AND endpoints.event_types @> ARRAY[event_name];

    RETURN NEW;
END;
$$;

CREATE TRIGGER pgledger_payment_intent_webhook_outbox
AFTER INSERT OR UPDATE ON pgledger_payment_intents
FOR EACH ROW EXECUTE FUNCTION pgledger_enqueue_payment_webhook();
