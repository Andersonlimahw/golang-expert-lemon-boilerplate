CREATE TABLE outbox_events (
    id UUID PRIMARY KEY,
    aggregate_type VARCHAR(100) NOT NULL,
    aggregate_id UUID NOT NULL,
    event_type VARCHAR(150) NOT NULL,
    payload JSONB NOT NULL,
    headers JSONB NOT NULL DEFAULT '{}'::jsonb,
    occurred_at TIMESTAMPTZ NOT NULL,
    published_at TIMESTAMPTZ,
    attempts INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    last_error TEXT,
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    lease_owner VARCHAR(120),
    lease_until TIMESTAMPTZ
);

CREATE INDEX idx_outbox_pending
    ON outbox_events (next_attempt_at, occurred_at, id)
    WHERE published_at IS NULL;
CREATE INDEX idx_outbox_published_at
    ON outbox_events (published_at)
    WHERE published_at IS NOT NULL;

CREATE TABLE processed_events (
    consumer VARCHAR(150) NOT NULL,
    event_id UUID NOT NULL,
    processed_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (consumer, event_id)
);
CREATE INDEX idx_processed_events_processed_at ON processed_events (processed_at);

CREATE TABLE idempotency_keys (
    actor_id UUID NOT NULL,
    operation VARCHAR(80) NOT NULL,
    key VARCHAR(120) NOT NULL,
    request_hash VARCHAR(64) NOT NULL,
    status VARCHAR(30) NOT NULL,
    response_code INTEGER,
    response_body JSONB,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    expires_at TIMESTAMPTZ NOT NULL,
    lease_id UUID,
    lease_until TIMESTAMPTZ,
    PRIMARY KEY (actor_id, operation, key)
);
CREATE INDEX idx_idempotency_expires ON idempotency_keys (expires_at);

CREATE TABLE event_store (
    global_position BIGSERIAL PRIMARY KEY,
    stream_type VARCHAR(100) NOT NULL,
    stream_id UUID NOT NULL,
    stream_version BIGINT NOT NULL CHECK (stream_version > 0),
    event_id UUID NOT NULL UNIQUE,
    event_type VARCHAR(150) NOT NULL,
    schema_version INTEGER NOT NULL CHECK (schema_version > 0),
    payload JSONB NOT NULL,
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    occurred_at TIMESTAMPTZ NOT NULL,
    recorded_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    transaction_id XID8 NOT NULL DEFAULT pg_current_xact_id(),
    UNIQUE (stream_type, stream_id, stream_version)
);
CREATE INDEX idx_event_store_stream_pos ON event_store (stream_type, global_position);

CREATE TABLE snapshots (
    stream_type VARCHAR(100) NOT NULL,
    stream_id UUID NOT NULL,
    stream_version BIGINT NOT NULL CHECK (stream_version > 0),
    schema_version INTEGER NOT NULL CHECK (schema_version > 0),
    state JSONB NOT NULL,
    taken_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (stream_type, stream_id)
);

CREATE TABLE projection_checkpoints (
    projection VARCHAR(100) PRIMARY KEY,
    last_position BIGINT NOT NULL DEFAULT 0 CHECK (last_position >= 0),
    last_transaction_id XID8,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE FUNCTION reject_event_store_mutation() RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    RAISE EXCEPTION 'event_store rows are immutable' USING ERRCODE = '55000';
END;
$$;
CREATE TRIGGER event_store_immutable
    BEFORE UPDATE OR DELETE ON event_store
    FOR EACH ROW EXECUTE FUNCTION reject_event_store_mutation();

CREATE TABLE users (
    id UUID PRIMARY KEY,
    email VARCHAR(255) NOT NULL,
    email_normalized VARCHAR(255) NOT NULL UNIQUE,
    password_hash VARCHAR(255),
    display_name VARCHAR(120) NOT NULL,
    roles VARCHAR(100) NOT NULL,
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    version BIGINT NOT NULL DEFAULT 0
);

CREATE TABLE user_credentials (
    user_id UUID PRIMARY KEY,
    password_hash VARCHAR(255) NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Synchronous projection of the RefreshTokenFamily stream. Not a foreign key
-- of users: rebuilding the user projection must never drop live token state.
CREATE TABLE refresh_token_families (
    id UUID PRIMARY KEY,
    user_id UUID NOT NULL,
    revoked BOOLEAN NOT NULL DEFAULT FALSE,
    revoked_reason VARCHAR(60),
    version BIGINT NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX idx_refresh_token_families_user ON refresh_token_families (user_id);

CREATE TABLE refresh_tokens (
    id UUID PRIMARY KEY,
    user_id UUID NOT NULL,
    token_hash VARCHAR(64) NOT NULL UNIQUE,
    family_id UUID NOT NULL,
    is_revoked BOOLEAN NOT NULL DEFAULT FALSE,
    expires_at TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX idx_refresh_tokens_family ON refresh_tokens (family_id);
CREATE INDEX idx_refresh_tokens_hash ON refresh_tokens (token_hash);
CREATE INDEX idx_refresh_tokens_expires_at ON refresh_tokens (expires_at);

CREATE TABLE user_crypto_keys (
    user_id UUID PRIMARY KEY,
    encrypted_data_key BYTEA NOT NULL,
    kek_id VARCHAR(64) NOT NULL,
    algorithm VARCHAR(32) NOT NULL DEFAULT 'AES-256-GCM',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    destroyed_at TIMESTAMPTZ,
    CONSTRAINT ck_user_crypto_keys_destroyed
        CHECK ((destroyed_at IS NULL) = (octet_length(encrypted_data_key) > 0))
);

CREATE TABLE payments (
    id UUID PRIMARY KEY,
    user_id UUID NOT NULL,
    amount NUMERIC(19, 2) NOT NULL CHECK (amount >= 0.01),
    currency VARCHAR(3) NOT NULL,
    description VARCHAR(255),
    status VARCHAR(30) NOT NULL CHECK (status IN ('PENDING', 'UNDER_REVIEW', 'COMPLETED', 'CANCELLED')),
    created_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL,
    version BIGINT NOT NULL DEFAULT 0,
    screening_reason VARCHAR(500),
    held_reason VARCHAR(500),
    reviewer_id UUID,
    reviewed_at TIMESTAMPTZ,
    provider VARCHAR(30),
    provider_reference VARCHAR(120)
);
CREATE INDEX idx_payments_user_created_at_id ON payments (user_id, created_at DESC, id DESC);
CREATE UNIQUE INDEX uq_payments_provider_reference
    ON payments (provider, provider_reference)
    WHERE provider_reference IS NOT NULL;

CREATE TABLE payment_history (
    payment_id UUID NOT NULL,
    stream_version BIGINT NOT NULL,
    event_type VARCHAR(150) NOT NULL,
    status_after VARCHAR(30) NOT NULL,
    actor_id VARCHAR(120),
    reason VARCHAR(500),
    occurred_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (payment_id, stream_version)
);

CREATE TABLE notifications (
    id UUID PRIMARY KEY,
    user_id UUID NOT NULL,
    payment_id UUID NOT NULL,
    type VARCHAR(50) NOT NULL,
    title VARCHAR(150) NOT NULL,
    message TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX idx_notifications_user_id ON notifications (user_id, created_at DESC);

CREATE TABLE payment_provider_events (
    provider VARCHAR(30) NOT NULL,
    event_id VARCHAR(120) NOT NULL,
    event_type VARCHAR(120) NOT NULL,
    payment_id UUID,
    outcome VARCHAR(30) NOT NULL,
    received_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (provider, event_id)
);
CREATE INDEX idx_payment_provider_events_received_at ON payment_provider_events (received_at);

CREATE TABLE lgpd_tombstones (
    user_id UUID PRIMARY KEY,
    requested_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    requested_by UUID NOT NULL
);
