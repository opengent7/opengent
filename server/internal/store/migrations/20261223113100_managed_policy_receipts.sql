-- +goose Up
-- Remote access requires an acknowledged reload after a restrictive change.
ALTER TABLE agent_instances
    ADD COLUMN policy_generation bigint NOT NULL DEFAULT 0,
    ADD COLUMN policy_remote_pending boolean NOT NULL DEFAULT false,
    ADD COLUMN policy_receipt jsonb,
    ADD COLUMN policy_receipt_seq bigint NOT NULL DEFAULT 0,
    ADD COLUMN capability_desired_revision bigint NOT NULL DEFAULT 0,
    ADD COLUMN capability_desired_digest bytea NOT NULL DEFAULT ''::bytea,
    ADD COLUMN capability_desired_grants text[],
    ADD COLUMN capability_applied_grants text[],
    ADD COLUMN capability_revocation_pending boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT capability_revocation_gate CHECK (NOT capability_revocation_pending OR policy_remote_pending),
    ADD CONSTRAINT capability_desired_state CHECK (
        (capability_desired_revision = 0 AND octet_length(capability_desired_digest) = 0) OR
        (capability_desired_revision > 0 AND octet_length(capability_desired_digest) = 32)
    ),
    ADD CONSTRAINT policy_receipt_object CHECK (jsonb_typeof(policy_receipt) = 'object');

-- +goose Down
SELECT set_config('app.platform_scope', 'on', true);
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM agent_instances WHERE policy_remote_pending AND state <> 'purged') THEN
        RAISE EXCEPTION 'cannot remove pending remote policy protection';
    END IF;
END $$;
-- +goose StatementEnd
ALTER TABLE agent_instances DROP COLUMN capability_desired_grants, DROP COLUMN capability_applied_grants,
    DROP COLUMN capability_revocation_pending, DROP COLUMN capability_desired_revision, DROP COLUMN capability_desired_digest,
    DROP COLUMN policy_receipt_seq, DROP COLUMN policy_receipt,
    DROP COLUMN policy_remote_pending, DROP COLUMN policy_generation;
