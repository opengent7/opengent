-- +goose Up
-- D-144 AgentEval: persist optional declarative trial task specification and River background
-- async drive state on eval_trials (purely additive, forward-compatible with previous releases).

ALTER TABLE eval_trials
    ADD COLUMN task_spec        jsonb   NOT NULL DEFAULT '{}'::jsonb,
    ADD COLUMN drive_state      text    NOT NULL DEFAULT ''
        CHECK (drive_state IN ('', 'queued', 'waiting_sandbox', 'running', 'completed', 'failed')),
    ADD COLUMN drive_attempts   integer NOT NULL DEFAULT 0
        CHECK (drive_attempts >= 0),
    ADD COLUMN drive_last_error text    NOT NULL DEFAULT '';

CREATE INDEX eval_trials_pending_drive_idx
    ON eval_trials (drive_state, updated_at)
    WHERE status IN ('queued', 'running') AND drive_state IN ('queued', 'waiting_sandbox', 'running');

-- +goose Down
DROP INDEX IF EXISTS eval_trials_pending_drive_idx;

ALTER TABLE eval_trials
    DROP COLUMN IF EXISTS drive_last_error,
    DROP COLUMN IF EXISTS drive_attempts,
    DROP COLUMN IF EXISTS drive_state,
    DROP COLUMN IF EXISTS task_spec;
