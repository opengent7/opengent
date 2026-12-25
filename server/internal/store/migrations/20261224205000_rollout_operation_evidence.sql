-- +goose Up
ALTER TABLE operations
    ADD COLUMN applied_rollout_id text,
    ADD COLUMN applied_rollout_seq bigint,
    ADD CONSTRAINT operations_rollout_evidence CHECK (
        (applied_rollout_id IS NULL AND applied_rollout_seq IS NULL)
        OR (applied_rollout_id IS NOT NULL AND applied_rollout_id <> '' AND applied_rollout_seq IS NOT NULL AND applied_rollout_seq > 0)
    );

-- +goose Down
ALTER TABLE operations
    DROP CONSTRAINT operations_rollout_evidence,
    DROP COLUMN applied_rollout_seq,
    DROP COLUMN applied_rollout_id;
