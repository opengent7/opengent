-- +goose Up
-- 实例事件流（M1b K2，需求文档 §6.4、§7.4）：实例与操作的变化由触发器写入 instance_events 并在提交时
-- pg_notify('og_events')；控制面经 LISTEN 广播给 SSE 订阅者，断线后按 seq 续传。用触发器而不是在各处调用，
-- 保证任何改变状态的代码路径都会产生事件，且只有提交的变化才会推送。
-- 事件是只追加的流水：主键为单调递增的 seq（即 SSE 的事件 ID），不带 updated_at；保留 24 小时后由控制面删除。
CREATE TABLE instance_events (
    seq         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id   text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    project_id  text NOT NULL,
    instance_id text NOT NULL,
    owner_id    text NOT NULL,
    type        text NOT NULL CHECK (type IN ('instance.updated', 'operation.updated')),
    data        jsonb NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX instance_events_tenant_seq ON instance_events (tenant_id, seq);
CREATE INDEX instance_events_created_at ON instance_events (created_at);

ALTER TABLE instance_events ENABLE ROW LEVEL SECURITY;
ALTER TABLE instance_events FORCE ROW LEVEL SECURITY;
CREATE POLICY instance_events_read ON instance_events FOR SELECT USING (app_platform_scope() OR tenant_id = app_tenant_id());
CREATE POLICY instance_events_insert ON instance_events FOR INSERT WITH CHECK (app_platform_scope() OR tenant_id = app_tenant_id());
CREATE POLICY instance_events_prune ON instance_events FOR DELETE USING (app_platform_scope());
REVOKE UPDATE ON instance_events FROM opengent_app;

-- +goose StatementBegin
CREATE FUNCTION og_rfc3339(ts timestamptz) RETURNS text LANGUAGE sql IMMUTABLE AS $$
    SELECT to_char(ts AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION og_emit_event(p_tenant text, p_project text, p_instance text, p_owner text, p_type text, p_data jsonb)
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

-- +goose StatementBegin
CREATE FUNCTION og_instance_changed() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'UPDATE'
       AND NEW.state IS NOT DISTINCT FROM OLD.state
       AND NEW.desired_state IS NOT DISTINCT FROM OLD.desired_state
       AND NEW.status_reason IS NOT DISTINCT FROM OLD.status_reason
       AND NEW.name IS NOT DISTINCT FROM OLD.name
       AND NEW.node_id IS NOT DISTINCT FROM OLD.node_id
       AND NEW.pinned IS NOT DISTINCT FROM OLD.pinned
       AND NEW.keep_awake_until IS NOT DISTINCT FROM OLD.keep_awake_until
       AND NEW.delete_after IS NOT DISTINCT FROM OLD.delete_after THEN
        RETURN NEW;
    END IF;
    PERFORM og_emit_event(NEW.tenant_id, NEW.project_id, NEW.id, NEW.owner_id, 'instance.updated', jsonb_strip_nulls(jsonb_build_object(
        'id', NEW.id, 'project_id', NEW.project_id, 'owner_id', NEW.owner_id, 'name', NEW.name,
        'state', NEW.state, 'desired_state', NEW.desired_state, 'node_id', NEW.node_id,
        'status_reason', NEW.status_reason, 'status_message', left(NEW.status_message, 500),
        'pinned', NEW.pinned, 'keep_awake_until', og_rfc3339(NEW.keep_awake_until),
        'delete_after', CASE WHEN NEW.state = 'delete_pending' THEN og_rfc3339(NEW.delete_after) END,
        'updated_at', og_rfc3339(NEW.updated_at))));
    RETURN NEW;
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION og_operation_changed() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    owner text;
BEGIN
    IF TG_OP = 'UPDATE' AND NEW.status IS NOT DISTINCT FROM OLD.status AND NEW.phase IS NOT DISTINCT FROM OLD.phase THEN
        RETURN NEW;
    END IF;
    SELECT owner_id INTO owner FROM agent_instances WHERE tenant_id = NEW.tenant_id AND id = NEW.instance_id;
    IF owner IS NULL THEN
        RETURN NEW;
    END IF;
    PERFORM og_emit_event(NEW.tenant_id, NEW.project_id, NEW.instance_id, owner, 'operation.updated', jsonb_strip_nulls(jsonb_build_object(
        'id', NEW.id, 'instance_id', NEW.instance_id, 'type', NEW.type, 'status', NEW.status, 'phase', NEW.phase,
        'error_code', NEW.error_code, 'error_message', left(NEW.error_message, 500),
        'created_at', og_rfc3339(NEW.created_at), 'finished_at', og_rfc3339(NEW.finished_at))));
    RETURN NEW;
END
$$;
-- +goose StatementEnd

CREATE TRIGGER agent_instances_events AFTER INSERT OR UPDATE ON agent_instances
    FOR EACH ROW EXECUTE FUNCTION og_instance_changed();
CREATE TRIGGER operations_events AFTER INSERT OR UPDATE ON operations
    FOR EACH ROW EXECUTE FUNCTION og_operation_changed();

-- +goose Down
DROP TRIGGER operations_events ON operations;
DROP TRIGGER agent_instances_events ON agent_instances;
DROP FUNCTION og_operation_changed();
DROP FUNCTION og_instance_changed();
DROP FUNCTION og_emit_event(text, text, text, text, text, jsonb);
DROP FUNCTION og_rfc3339(timestamptz);
DROP TABLE instance_events;
