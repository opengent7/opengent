-- +goose Up
CREATE SEQUENCE capability_sync_revisions;
ALTER TABLE operations ADD COLUMN stop_grace_seconds integer CHECK (stop_grace_seconds >= 0);

-- +goose Down
ALTER TABLE operations DROP COLUMN stop_grace_seconds;
DROP SEQUENCE capability_sync_revisions;
