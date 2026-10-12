-- +goose Up
-- 实例与异步操作（M1a 任务 B5，需求文档 §5.2、§6.4）。状态取值见 internal/domain/instance.go。

CREATE TABLE agent_instances (
    id                 text PRIMARY KEY,
    tenant_id          text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    project_id         text NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    owner_id           text NOT NULL REFERENCES users (id),
    name               text NOT NULL,
    state              text NOT NULL CHECK (state IN (
        'pending', 'provisioning', 'starting', 'running', 'hibernating', 'hibernated', 'waking', 'restarting',
        'stopping', 'stopped', 'reclaiming', 'archived', 'purged', 'failed', 'unavailable', 'snapshotting',
        'rebuilding', 'delete_pending', 'deleting')),
    -- 期望状态：停用租户、归档项目、移出成员时置为 stopped，进行中的操作完成后由控制器补做停止。
    desired_state      text NOT NULL DEFAULT 'running' CHECK (desired_state IN ('running', 'stopped')),
    target_id          text REFERENCES execution_targets (id) ON DELETE SET NULL,
    node_id            text REFERENCES target_nodes (id) ON DELETE SET NULL,
    instance_class     text NOT NULL,
    cpu_millis         bigint NOT NULL CHECK (cpu_millis > 0),
    memory_bytes       bigint NOT NULL CHECK (memory_bytes > 0),
    disk_bytes         bigint NOT NULL CHECK (disk_bytes > 0),
    runtime_version_id text NOT NULL REFERENCES runtime_versions (id),
    image              text NOT NULL,
    sandbox_runtime    text NOT NULL DEFAULT '',
    -- 节点上报的实际状态（running / stopped / missing 等），由 NodeService 写入，控制器据此推进。
    actual_state       text NOT NULL DEFAULT '',
    actual_detail      text NOT NULL DEFAULT '',
    -- 最近一次失败的原因（错误码与说明），展示给用户。
    status_reason      text NOT NULL DEFAULT '',
    status_message     text NOT NULL DEFAULT '',
    delete_after       timestamptz,
    pinned             boolean NOT NULL DEFAULT false,
    last_active_at     timestamptz,
    state_changed_at   timestamptz NOT NULL DEFAULT now(),
    created_at         timestamptz NOT NULL DEFAULT now(),
    updated_at         timestamptz NOT NULL DEFAULT now()
);
-- 同一成员在同一项目中的实例名唯一（已清除的实例除外）。
CREATE UNIQUE INDEX agent_instances_name ON agent_instances (tenant_id, project_id, owner_id, name) WHERE state <> 'purged';
CREATE INDEX agent_instances_tenant_project ON agent_instances (tenant_id, project_id, created_at, id);
CREATE INDEX agent_instances_tenant_owner ON agent_instances (tenant_id, owner_id, created_at, id);
CREATE INDEX agent_instances_project_id ON agent_instances (project_id);
CREATE INDEX agent_instances_owner_id ON agent_instances (owner_id);
CREATE INDEX agent_instances_target_id ON agent_instances (target_id);
CREATE INDEX agent_instances_node_id ON agent_instances (node_id);
CREATE INDEX agent_instances_runtime_version_id ON agent_instances (runtime_version_id);

CREATE TABLE operations (
    id              text PRIMARY KEY,
    tenant_id       text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    project_id      text NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    instance_id     text NOT NULL REFERENCES agent_instances (id) ON DELETE CASCADE,
    type            text NOT NULL CHECK (type IN ('create', 'start', 'stop', 'delete', 'purge', 'undelete', 'retry')),
    status          text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'running', 'succeeded', 'failed')),
    -- 控制器内部的执行阶段（调度、等待节点、等待就绪等）。
    phase           text NOT NULL DEFAULT '',
    phase_started_at timestamptz NOT NULL DEFAULT now(),
    actor_type      text NOT NULL CHECK (actor_type IN ('user', 'system')),
    requested_by    text REFERENCES users (id) ON DELETE SET NULL,
    idempotency_key text,
    attempts        integer NOT NULL DEFAULT 0,
    -- 节点对本阶段指令的执行结果：'' 未返回、ok、error。
    node_result     text NOT NULL DEFAULT '' CHECK (node_result IN ('', 'ok', 'error')),
    node_error      text NOT NULL DEFAULT '',
    error_code      text NOT NULL DEFAULT '',
    error_message   text NOT NULL DEFAULT '',
    created_at      timestamptz NOT NULL DEFAULT now(),
    started_at      timestamptz,
    finished_at     timestamptz,
    updated_at      timestamptz NOT NULL DEFAULT now()
);
-- 同一实例同时只允许一个进行中的变更类操作（需求文档 §6.4）。
CREATE UNIQUE INDEX operations_one_active ON operations (instance_id) WHERE status IN ('pending', 'running');
CREATE INDEX operations_tenant_instance ON operations (tenant_id, instance_id, created_at);
CREATE INDEX operations_idempotency ON operations (tenant_id, requested_by, idempotency_key) WHERE idempotency_key IS NOT NULL;
CREATE INDEX operations_project_id ON operations (project_id);
CREATE INDEX operations_instance_id ON operations (instance_id);
CREATE INDEX operations_requested_by ON operations (requested_by);

ALTER TABLE agent_instances ENABLE ROW LEVEL SECURITY;
ALTER TABLE agent_instances FORCE ROW LEVEL SECURITY;
CREATE POLICY agent_instances_scope ON agent_instances USING (app_platform_scope() OR tenant_id = app_tenant_id());
ALTER TABLE operations ENABLE ROW LEVEL SECURITY;
ALTER TABLE operations FORCE ROW LEVEL SECURITY;
CREATE POLICY operations_scope ON operations USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- +goose Down
DROP TABLE operations;
DROP TABLE agent_instances;
