-- +goose Up
-- 用量计量（M1b G7，需求文档 §6.9）：原始事件 usage_events（保留 30 天）按小时汇总到 usage_records（保留 13 个月）。
-- 运行区间与唤醒由触发器写入，保证任何改变实例状态的代码路径都会计量；卷用量由 Node Agent 定期上报。
-- 原始事件是触发器产生的流水，主键与 instance_events 一样用自增序号；汇总记录由控制面写入，用带前缀的 ID。
CREATE TABLE usage_events (
    id             bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id      text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    project_id     text NOT NULL,
    user_id        text NOT NULL,
    instance_id    text NOT NULL,
    target_id      text NOT NULL DEFAULT '',
    instance_class text NOT NULL DEFAULT '',
    sandbox_level  text NOT NULL DEFAULT '',
    -- running：一段运行区间（ended_at 为空表示仍在运行）；wake：一次成功的唤醒；storage：一次卷用量采样（value 为字节数）。
    kind           text NOT NULL CHECK (kind IN ('running', 'wake', 'storage')),
    started_at     timestamptz NOT NULL,
    ended_at       timestamptz,
    cpu_millis     bigint NOT NULL DEFAULT 0,
    memory_bytes   bigint NOT NULL DEFAULT 0,
    value          double precision NOT NULL DEFAULT 0,
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now(),
    CHECK (kind = 'running' OR ended_at IS NULL)
);
CREATE INDEX usage_events_tenant_started ON usage_events (tenant_id, started_at);
CREATE INDEX usage_events_started ON usage_events (started_at);
-- 汇总时找出与某小时重叠的运行区间（包括仍在运行的）。
CREATE INDEX usage_events_running_open ON usage_events (instance_id) WHERE kind = 'running' AND ended_at IS NULL;

ALTER TABLE usage_events ENABLE ROW LEVEL SECURITY;
ALTER TABLE usage_events FORCE ROW LEVEL SECURITY;
CREATE POLICY usage_events_scope ON usage_events USING (app_platform_scope() OR tenant_id = app_tenant_id());

CREATE TABLE usage_records (
    id             text PRIMARY KEY,
    tenant_id      text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    project_id     text NOT NULL,
    user_id        text NOT NULL,
    instance_id    text NOT NULL,
    target_id      text NOT NULL DEFAULT '',
    -- tenant：租户自己的机器；platform：平台资源池（P2），将来向租户计费的依据。
    target_scope   text NOT NULL DEFAULT 'tenant' CHECK (target_scope IN ('tenant', 'platform')),
    instance_class text NOT NULL DEFAULT '',
    sandbox_level  text NOT NULL DEFAULT '',
    metric         text NOT NULL CHECK (metric IN (
        'instance_running_seconds', 'vcpu_seconds', 'memory_gib_seconds', 'storage_gib_hours', 'wake_count')),
    value          double precision NOT NULL,
    period_start   timestamptz NOT NULL,
    period_end     timestamptz NOT NULL,
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now(),
    CHECK (period_end > period_start)
);
-- 汇总按 (实例, 指标, 小时) 幂等写入：重新汇总同一小时时覆盖。
CREATE UNIQUE INDEX usage_records_key ON usage_records (tenant_id, instance_id, metric, period_start);
CREATE INDEX usage_records_tenant_period ON usage_records (tenant_id, period_start);
CREATE INDEX usage_records_period ON usage_records (period_start);

ALTER TABLE usage_records ENABLE ROW LEVEL SECURITY;
ALTER TABLE usage_records FORCE ROW LEVEL SECURITY;
CREATE POLICY usage_records_scope ON usage_records USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- 汇总进度（平台级单行表，不含租户数据）：最近一次完整汇总的小时。
CREATE TABLE usage_rollup_state (
    id           integer PRIMARY KEY CHECK (id = 1),
    last_period  timestamptz NOT NULL,
    updated_at   timestamptz NOT NULL DEFAULT now()
);

-- +goose StatementBegin
CREATE FUNCTION og_usage_instance() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.state = 'running' AND OLD.state IS DISTINCT FROM 'running' THEN
        INSERT INTO usage_events (tenant_id, project_id, user_id, instance_id, target_id, instance_class, sandbox_level,
                                  kind, started_at, cpu_millis, memory_bytes)
        VALUES (NEW.tenant_id, NEW.project_id, NEW.owner_id, NEW.id, coalesce(NEW.target_id, ''), NEW.instance_class,
                NEW.sandbox_level, 'running', now(), NEW.cpu_millis, NEW.memory_bytes);
    ELSIF OLD.state = 'running' AND NEW.state IS DISTINCT FROM 'running' THEN
        UPDATE usage_events SET ended_at = now(), updated_at = now()
        WHERE tenant_id = NEW.tenant_id AND instance_id = NEW.id AND kind = 'running' AND ended_at IS NULL;
    END IF;
    RETURN NULL;
END
$$;
-- +goose StatementEnd
CREATE TRIGGER agent_instances_usage AFTER UPDATE OF state ON agent_instances
    FOR EACH ROW EXECUTE FUNCTION og_usage_instance();

-- +goose StatementBegin
CREATE FUNCTION og_usage_operation() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.type = 'wake' AND NEW.status = 'succeeded' AND OLD.status IS DISTINCT FROM 'succeeded' THEN
        INSERT INTO usage_events (tenant_id, project_id, user_id, instance_id, target_id, instance_class, sandbox_level,
                                  kind, started_at, value)
        SELECT i.tenant_id, i.project_id, i.owner_id, i.id, coalesce(i.target_id, ''), i.instance_class, i.sandbox_level,
               'wake', now(), 1
        FROM agent_instances i WHERE i.tenant_id = NEW.tenant_id AND i.id = NEW.instance_id;
    END IF;
    RETURN NULL;
END
$$;
-- +goose StatementEnd
CREATE TRIGGER operations_usage AFTER UPDATE OF status ON operations
    FOR EACH ROW EXECUTE FUNCTION og_usage_operation();

-- 迁移时已经在运行的实例从现在开始计量（表启用了 FORCE RLS，迁移在本事务内使用平台作用域）。
SELECT set_config('app.platform_scope', 'on', true);
INSERT INTO usage_events (tenant_id, project_id, user_id, instance_id, target_id, instance_class, sandbox_level,
                          kind, started_at, cpu_millis, memory_bytes)
SELECT tenant_id, project_id, owner_id, id, coalesce(target_id, ''), instance_class, sandbox_level, 'running', now(),
       cpu_millis, memory_bytes
FROM agent_instances WHERE state = 'running';

-- +goose Down
DROP TRIGGER operations_usage ON operations;
DROP FUNCTION og_usage_operation();
DROP TRIGGER agent_instances_usage ON agent_instances;
DROP FUNCTION og_usage_instance();
DROP TABLE usage_rollup_state;
DROP TABLE usage_records;
DROP TABLE usage_events;
