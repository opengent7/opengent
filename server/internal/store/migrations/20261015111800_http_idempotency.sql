-- +goose Up
CREATE TABLE http_idempotency_records (
    tenant_id            text NOT NULL,
    user_id              text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    idempotency_key      text NOT NULL,
    request_fingerprint  text NOT NULL,
    authorization_fingerprint text NOT NULL,
    status               text NOT NULL CHECK (status IN ('pending', 'completed')),
    response_ciphertext  bytea,
    expires_at           timestamptz NOT NULL,
    created_at           timestamptz NOT NULL DEFAULT now(),
    updated_at           timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, user_id, idempotency_key)
);
CREATE INDEX http_idempotency_records_expiry ON http_idempotency_records(expires_at);
CREATE INDEX http_idempotency_records_user_id ON http_idempotency_records(user_id);
ALTER TABLE http_idempotency_records ENABLE ROW LEVEL SECURITY;
ALTER TABLE http_idempotency_records FORCE ROW LEVEL SECURITY;
CREATE POLICY http_idempotency_records_scope ON http_idempotency_records
    USING (app_platform_scope()
        OR (tenant_id <> '' AND tenant_id = app_tenant_id())
        OR (tenant_id = '' AND user_id = app_user_id()));

-- +goose Down
DROP TABLE http_idempotency_records;
