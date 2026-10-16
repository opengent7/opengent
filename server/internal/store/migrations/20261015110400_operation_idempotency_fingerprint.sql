-- +goose Up
ALTER TABLE operations ADD COLUMN idempotency_fingerprint text NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE operations DROP COLUMN idempotency_fingerprint;
