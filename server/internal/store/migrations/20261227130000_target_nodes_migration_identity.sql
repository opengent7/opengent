-- +goose Up
ALTER TABLE target_nodes
    ADD COLUMN migration_protocol_version integer NOT NULL DEFAULT 0 CHECK (migration_protocol_version >= 0),
    ADD COLUMN linux_machine_id text NOT NULL DEFAULT '',
    ADD COLUMN storage_domain_id text NOT NULL DEFAULT '';

GRANT SELECT, INSERT, UPDATE, DELETE ON
    target_sandbox_credential_versions,
    instance_target_migrations,
    node_migration_leases,
    sandbox_creation_intents,
    sandbox_instance_placements,
    sandbox_orphan_cleanups,
    instance_placement_transitions
TO opengent_app;

-- Qualify CTE columns inside app_pool_node_claimed so PL/pgSQL OUT parameters (cpu_millis, memory_bytes)
-- never collide with CTE column names (SQLSTATE 42702).
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION app_pool_node_claimed(node text, running_states text[], OUT cpu_millis bigint, OUT memory_bytes bigint)
LANGUAGE plpgsql VOLATILE AS $$
DECLARE
    prev text := coalesce(current_setting('app.platform_scope', true), '');
BEGIN
    PERFORM set_config('app.platform_scope', 'on', true);
    WITH direct_claimed AS (
        SELECT i.id AS instance_id, i.cpu_millis AS item_cpu_millis, i.memory_bytes AS item_memory_bytes
        FROM agent_instances i
        JOIN target_nodes n ON n.id = i.node_id
        WHERE i.node_id = node
          AND n.tenant_id = app_pool_tenant()
          AND i.state = ANY(running_states)
          AND NOT EXISTS (
              SELECT 1 FROM operations o
              WHERE o.tenant_id = i.tenant_id AND o.instance_id = i.id
                AND o.status IN ('pending', 'running')
                AND o.type IN ('create', 'retry', 'start', 'wake')
                AND o.phase IN ('', 'schedule')
          )
    ),
    lease_claimed AS (
        SELECT DISTINCT ON (l.instance_id) i.id AS instance_id, i.cpu_millis AS item_cpu_millis, i.memory_bytes AS item_memory_bytes
        FROM node_migration_leases l
        JOIN target_nodes n ON n.id = l.node_id
        JOIN agent_instances i ON i.tenant_id = l.tenant_id AND i.id = l.instance_id
        WHERE l.node_id = node
          AND n.tenant_id = app_pool_tenant()
          AND l.finished_at IS NULL
          AND NOT l.compute_released
          AND NOT EXISTS (SELECT 1 FROM direct_claimed d WHERE d.instance_id = l.instance_id)
        ORDER BY l.instance_id, l.id
    ),
    combined AS (
        SELECT d.item_cpu_millis, d.item_memory_bytes FROM direct_claimed d
        UNION ALL
        SELECT lc.item_cpu_millis, lc.item_memory_bytes FROM lease_claimed lc
    )
    SELECT coalesce(sum(c.item_cpu_millis), 0)::bigint, coalesce(sum(c.item_memory_bytes), 0)::bigint
      INTO cpu_millis, memory_bytes
      FROM combined c;
    PERFORM set_config('app.platform_scope', prev, true);
END
$$;
-- +goose StatementEnd

-- +goose Down
ALTER TABLE target_nodes
    DROP COLUMN storage_domain_id,
    DROP COLUMN linux_machine_id,
    DROP COLUMN migration_protocol_version;
