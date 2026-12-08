-- +goose Up
ALTER TABLE llm_attempts
    ADD COLUMN matched_policy_ids text[] NOT NULL DEFAULT '{}',
    ADD COLUMN content_route_source text NOT NULL DEFAULT ''
        CHECK (content_route_source IN ('', 'rule', 'decision_model'));

-- +goose Down
ALTER TABLE llm_attempts
    DROP COLUMN IF EXISTS content_route_source,
    DROP COLUMN IF EXISTS matched_policy_ids;
