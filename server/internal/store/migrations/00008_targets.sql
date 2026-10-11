-- +goose Up
-- 执行目标与节点（M1a 任务 B2，需求文档 §6.8.7、§8）。M1a 只接入 Docker 目标；K8s / SSH 在后续阶段。

CREATE TABLE execution_targets (
    id                text PRIMARY KEY,
    tenant_id         text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    name              text NOT NULL,
    type              text NOT NULL CHECK (type IN ('docker', 'kubernetes', 'ssh')),
    visibility        text NOT NULL DEFAULT 'tenant' CHECK (visibility IN ('tenant', 'projects')),
    min_sandbox_level text NOT NULL DEFAULT 'standard' CHECK (min_sandbox_level IN ('standard', 'gvisor', 'kata')),
    labels            jsonb NOT NULL DEFAULT '{}',
    config            jsonb NOT NULL DEFAULT '{}',
    created_by        text REFERENCES users (id) ON DELETE SET NULL,
    created_at        timestamptz NOT NULL DEFAULT now(),
    updated_at        timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, name)
);
CREATE INDEX execution_targets_created_by ON execution_targets (created_by);

-- visibility = projects 时生效：只有列出的项目可以使用该目标（需求文档 §6.8.7）。
CREATE TABLE target_project_assignments (
    target_id  text NOT NULL REFERENCES execution_targets (id) ON DELETE CASCADE,
    project_id text NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    tenant_id  text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (target_id, project_id)
);
CREATE INDEX target_project_assignments_project ON target_project_assignments (tenant_id, project_id);

CREATE TABLE target_nodes (
    id                text PRIMARY KEY,
    tenant_id         text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    target_id         text NOT NULL REFERENCES execution_targets (id) ON DELETE CASCADE,
    hostname          text NOT NULL DEFAULT '',
    agent_version     text NOT NULL DEFAULT '',
    os                text NOT NULL DEFAULT '',
    arch              text NOT NULL DEFAULT '',
    kernel            text NOT NULL DEFAULT '',
    -- 部署形态：bare-metal / kvm-vm / container-vps（需求文档 §8.7）。
    form_factor       text NOT NULL DEFAULT '',
    kvm               boolean NOT NULL DEFAULT false,
    sandbox_runtimes  text[] NOT NULL DEFAULT '{}',
    cgroup_version    text NOT NULL DEFAULT '',
    capacity          jsonb NOT NULL DEFAULT '{}',
    used              jsonb NOT NULL DEFAULT '{}',
    running_instances integer NOT NULL DEFAULT 0,
    cordoned          boolean NOT NULL DEFAULT false,
    draining          boolean NOT NULL DEFAULT false,
    -- 节点状态按心跳时间计算（超过离线宽限即 NotReady），不单独存储。
    last_heartbeat_at timestamptz,
    connected_at      timestamptz,
    created_at        timestamptz NOT NULL DEFAULT now(),
    updated_at        timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX target_nodes_tenant_target ON target_nodes (tenant_id, target_id);
CREATE INDEX target_nodes_target_id ON target_nodes (target_id);

CREATE TABLE registration_tokens (
    id         text PRIMARY KEY,
    tenant_id  text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    target_id  text NOT NULL REFERENCES execution_targets (id) ON DELETE CASCADE,
    token_hash text NOT NULL UNIQUE,
    expires_at timestamptz NOT NULL,
    used_at    timestamptz,
    node_id    text REFERENCES target_nodes (id) ON DELETE SET NULL,
    created_by text REFERENCES users (id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX registration_tokens_tenant_target ON registration_tokens (tenant_id, target_id);
CREATE INDEX registration_tokens_target_id ON registration_tokens (target_id);
CREATE INDEX registration_tokens_node_id ON registration_tokens (node_id);
CREATE INDEX registration_tokens_created_by ON registration_tokens (created_by);

ALTER TABLE execution_targets ENABLE ROW LEVEL SECURITY;
ALTER TABLE execution_targets FORCE ROW LEVEL SECURITY;
CREATE POLICY execution_targets_scope ON execution_targets USING (app_platform_scope() OR tenant_id = app_tenant_id());
ALTER TABLE target_project_assignments ENABLE ROW LEVEL SECURITY;
ALTER TABLE target_project_assignments FORCE ROW LEVEL SECURITY;
CREATE POLICY target_project_assignments_scope ON target_project_assignments USING (app_platform_scope() OR tenant_id = app_tenant_id());
ALTER TABLE target_nodes ENABLE ROW LEVEL SECURITY;
ALTER TABLE target_nodes FORCE ROW LEVEL SECURITY;
CREATE POLICY target_nodes_scope ON target_nodes USING (app_platform_scope() OR tenant_id = app_tenant_id());
ALTER TABLE registration_tokens ENABLE ROW LEVEL SECURITY;
ALTER TABLE registration_tokens FORCE ROW LEVEL SECURITY;
CREATE POLICY registration_tokens_scope ON registration_tokens USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- +goose Down
DROP TABLE registration_tokens;
DROP TABLE target_nodes;
DROP TABLE target_project_assignments;
DROP TABLE execution_targets;
