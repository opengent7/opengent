-- +goose Up
-- D-144 M3/M4 follow-up: persist Arm requested_model and trial seed materialization state
-- on eval_trials (purely additive, forward-compatible with previous server releases).

ALTER TABLE eval_trials
    ADD COLUMN requested_model      text NOT NULL DEFAULT '',
    ADD COLUMN seed_status          text NOT NULL DEFAULT '' CHECK (seed_status IN ('', 'pending', 'ready', 'failed')),
    ADD COLUMN seed_digest_observed text NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE eval_trials
    DROP COLUMN IF EXISTS seed_digest_observed,
    DROP COLUMN IF EXISTS seed_status,
    DROP COLUMN IF EXISTS requested_model;
