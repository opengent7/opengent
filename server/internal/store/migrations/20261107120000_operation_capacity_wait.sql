-- +goose Up
-- 容量等待与取消（D-115）：放置或 Pod 调度等待容量时，操作记录等待原因、说明与开始时间；用户可以取消仍在等待容量的
-- 创建、重试、启动与唤醒（cancel_requested_at，控制器下一步执行取消）。
-- 向前兼容：新列都有默认值，上一版本按列名读写不受影响。
ALTER TABLE operations
    ADD COLUMN waiting_reason text NOT NULL DEFAULT '' CHECK (waiting_reason IN ('', 'NO_CAPACITY', 'UNSCHEDULABLE')),
    ADD COLUMN waiting_message text NOT NULL DEFAULT '',
    ADD COLUMN waiting_since timestamptz,
    ADD COLUMN cancel_requested_at timestamptz;

-- 等待原因变化与取消请求也推送 operation.updated。
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION og_operation_changed() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    owner text;
BEGIN
    IF TG_OP = 'UPDATE' AND NEW.status IS NOT DISTINCT FROM OLD.status AND NEW.phase IS NOT DISTINCT FROM OLD.phase
       AND NEW.waiting_reason IS NOT DISTINCT FROM OLD.waiting_reason
       AND NEW.cancel_requested_at IS NOT DISTINCT FROM OLD.cancel_requested_at THEN
        RETURN NEW;
    END IF;
    SELECT owner_id INTO owner FROM agent_instances WHERE tenant_id = NEW.tenant_id AND id = NEW.instance_id;
    IF owner IS NULL THEN
        RETURN NEW;
    END IF;
    PERFORM og_emit_event(NEW.tenant_id, NEW.project_id, NEW.instance_id, owner, 'operation.updated', jsonb_strip_nulls(jsonb_build_object(
        'id', NEW.id, 'instance_id', NEW.instance_id, 'type', NEW.type, 'status', NEW.status, 'phase', NEW.phase,
        'error_code', NEW.error_code, 'error_message', left(NEW.error_message, 500),
        'waiting_reason', NULLIF(NEW.waiting_reason, ''), 'waiting_message', left(NULLIF(NEW.waiting_message, ''), 500),
        'waiting_since', og_rfc3339(NEW.waiting_since), 'cancel_requested_at', og_rfc3339(NEW.cancel_requested_at),
        'created_at', og_rfc3339(NEW.created_at), 'finished_at', og_rfc3339(NEW.finished_at))));
    RETURN NEW;
END
$$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION og_operation_changed() RETURNS trigger LANGUAGE plpgsql AS $$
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
ALTER TABLE operations
    DROP COLUMN cancel_requested_at,
    DROP COLUMN waiting_since,
    DROP COLUMN waiting_message,
    DROP COLUMN waiting_reason;
