-- +goose Up
-- The existing data_generation fences ownership across rebuilds.
ALTER TABLE agent_instances
    ADD COLUMN data_owner_op_id text NOT NULL DEFAULT '',
    ADD COLUMN data_dispatched boolean NOT NULL DEFAULT false,
    ADD COLUMN data_verified boolean NOT NULL DEFAULT false;
ALTER TABLE operations
    ADD COLUMN node_data_generation integer NOT NULL DEFAULT 0,
    ADD COLUMN node_data_owner_op_id text NOT NULL DEFAULT '',
    ADD COLUMN node_data_verified boolean NOT NULL DEFAULT false;

-- +goose Down
SELECT set_config('app.platform_scope', 'on', true);
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM agent_instances WHERE state <> 'purged'
        AND (data_owner_op_id <> '' OR data_dispatched OR data_verified)) THEN
        RAISE EXCEPTION 'protected instance data still in use';
    END IF;
END $$;
-- +goose StatementEnd
ALTER TABLE operations DROP COLUMN node_data_verified, DROP COLUMN node_data_owner_op_id,
    DROP COLUMN node_data_generation;
ALTER TABLE agent_instances DROP COLUMN data_verified, DROP COLUMN data_dispatched, DROP COLUMN data_owner_op_id;
