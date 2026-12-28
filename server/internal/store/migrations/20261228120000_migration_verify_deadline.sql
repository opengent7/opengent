-- +goose Up
ALTER TABLE instance_target_migrations
    ADD COLUMN verify_deadline_at timestamptz;

-- +goose Down
ALTER TABLE instance_target_migrations
    DROP COLUMN IF EXISTS verify_deadline_at;
