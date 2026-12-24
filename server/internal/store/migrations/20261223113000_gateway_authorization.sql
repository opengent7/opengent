-- +goose Up
-- Preserve old rows as unbound tickets. Only the issuing service can supply the binding.
ALTER TABLE gateway_tickets
    ADD COLUMN access_kind text,
    ADD COLUMN grant_id text,
    ADD COLUMN access_scopes text[],
    ADD COLUMN client_version_state text,
    ADD COLUMN client_version_parts jsonb,
    ADD COLUMN run_op_id text,
    ADD COLUMN runtime_id text,
    ADD COLUMN mutation_seq bigint,
    ADD COLUMN policy_generation bigint,
    ADD CONSTRAINT gateway_ticket_authorization CHECK ((
        (access_kind IS NULL AND grant_id IS NULL AND access_scopes IS NULL
            AND client_version_state IS NULL AND client_version_parts IS NULL
            AND run_op_id IS NULL AND runtime_id IS NULL AND mutation_seq IS NULL AND policy_generation IS NULL)
        OR (
            run_op_id IS NOT NULL AND runtime_id <> '' AND mutation_seq >= 0 AND policy_generation >= 0
            AND
            ((access_kind = 'owner' AND grant_id IS NULL)
             OR (access_kind IN ('share', 'break_glass') AND grant_id ~ '^bkg_[0-9a-hjkmnp-tv-z]{26}$'))
            AND cardinality(access_scopes) BETWEEN 1 AND 12
            AND array_position(access_scopes, NULL) IS NULL
            AND (purpose = 'instance' OR (purpose = 'preview' AND access_kind = 'owner'))
            AND (
                (client_version_state IN ('absent', 'invalid') AND client_version_parts IS NULL)
                OR (client_version_state = 'valid'
                    AND CASE WHEN jsonb_typeof(client_version_parts) = 'array' THEN
                        jsonb_array_length(client_version_parts) = 4
                        AND jsonb_typeof(client_version_parts->0) = 'string'
                        AND jsonb_typeof(client_version_parts->1) = 'string'
                        AND jsonb_typeof(client_version_parts->2) = 'string'
                        AND jsonb_typeof(client_version_parts->3) = 'string'
                    ELSE false END)
            )
        )
    ) IS TRUE);

CREATE INDEX break_glass_active_recheck ON break_glass_grants (id) WHERE status = 'active';

-- +goose Down
DROP INDEX break_glass_active_recheck;
ALTER TABLE gateway_tickets
    DROP CONSTRAINT gateway_ticket_authorization,
    DROP COLUMN policy_generation, DROP COLUMN mutation_seq, DROP COLUMN runtime_id, DROP COLUMN run_op_id,
    DROP COLUMN client_version_parts, DROP COLUMN client_version_state,
    DROP COLUMN access_scopes, DROP COLUMN grant_id, DROP COLUMN access_kind;
