-- +goose Up
-- Allocate tenant event cursors under a transaction lock so commit order cannot overtake IDs.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION og_emit_event(p_tenant text, p_project text, p_instance text, p_owner text, p_type text, p_data jsonb)
RETURNS void LANGUAGE plpgsql AS $$
DECLARE
    s bigint;
BEGIN
    PERFORM pg_advisory_xact_lock(hashtext('opengent.events:' || p_tenant));
    INSERT INTO instance_events (tenant_id, project_id, instance_id, owner_id, type, data)
    VALUES (p_tenant, p_project, p_instance, p_owner, p_type, p_data)
    RETURNING seq INTO s;
    -- NOTIFY 的负载上限约 8000 字节；data 中的长文本已截断。
    PERFORM pg_notify('og_events', jsonb_build_object(
        'seq', s, 'tenant_id', p_tenant, 'project_id', p_project, 'instance_id', p_instance, 'owner_id', p_owner,
        'type', p_type, 'data', p_data)::text);
END
$$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION og_emit_event(p_tenant text, p_project text, p_instance text, p_owner text, p_type text, p_data jsonb)
RETURNS void LANGUAGE plpgsql AS $$
DECLARE
    s bigint;
BEGIN
    INSERT INTO instance_events (tenant_id, project_id, instance_id, owner_id, type, data)
    VALUES (p_tenant, p_project, p_instance, p_owner, p_type, p_data)
    RETURNING seq INTO s;
    -- NOTIFY 的负载上限约 8000 字节；data 中的长文本已截断。
    PERFORM pg_notify('og_events', jsonb_build_object(
        'seq', s, 'tenant_id', p_tenant, 'project_id', p_project, 'instance_id', p_instance, 'owner_id', p_owner,
        'type', p_type, 'data', p_data)::text);
END
$$;
-- +goose StatementEnd
