-- +goose Up
-- 受控访问（Break-glass，需求文档 §3.2、§7.3，P1；M5 B1）：管理员填写原因后限时只读进入他人实例。
CREATE TABLE break_glass_grants (
    id                 text PRIMARY KEY,
    tenant_id          text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    project_id         text NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    instance_id        text NOT NULL REFERENCES agent_instances (id) ON DELETE CASCADE,
    owner_id           text NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    requester_id       text NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    reason             text NOT NULL CHECK (length(reason) BETWEEN 10 AND 500),
    duration_minutes   integer NOT NULL CHECK (duration_minutes BETWEEN 15 AND 240),
    include_filesystem boolean NOT NULL DEFAULT false,
    approval_mode      text NOT NULL CHECK (approval_mode IN ('notify', 'owner_approval')),
    status             text NOT NULL CHECK (status IN ('pending', 'active', 'denied', 'expired', 'revoked')),
    -- approval_deadline 只在等待审批时有效；超时未批准自动拒绝（status = denied，decided_by 为空）。
    approval_deadline  timestamptz,
    activated_at       timestamptz,
    expires_at         timestamptz,
    decided_at         timestamptz,
    decided_by         text REFERENCES users (id) ON DELETE SET NULL,
    revoked_at         timestamptz,
    revoked_by         text REFERENCES users (id) ON DELETE SET NULL,
    -- sessions_revoked 表示已请求实例吊销受控访问会话（到期或吊销后由回收任务处理）。
    sessions_revoked   boolean NOT NULL DEFAULT false,
    created_at         timestamptz NOT NULL DEFAULT now(),
    updated_at         timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX break_glass_grants_tenant_instance ON break_glass_grants (tenant_id, instance_id, created_at DESC);
CREATE INDEX break_glass_grants_tenant_status ON break_glass_grants (tenant_id, status);
CREATE INDEX break_glass_grants_project ON break_glass_grants (project_id);
CREATE INDEX break_glass_grants_instance ON break_glass_grants (instance_id);
CREATE INDEX break_glass_grants_owner ON break_glass_grants (owner_id);
CREATE INDEX break_glass_grants_requester ON break_glass_grants (requester_id);
CREATE INDEX break_glass_grants_decided_by ON break_glass_grants (decided_by);
CREATE INDEX break_glass_grants_revoked_by ON break_glass_grants (revoked_by);
-- 同一申请人对同一实例同时只能有一个待审批或生效中的授权。
CREATE UNIQUE INDEX break_glass_grants_open ON break_glass_grants (instance_id, requester_id) WHERE status IN ('pending', 'active');
ALTER TABLE break_glass_grants ENABLE ROW LEVEL SECURITY;
ALTER TABLE break_glass_grants FORCE ROW LEVEL SECURITY;
CREATE POLICY break_glass_grants_scope ON break_glass_grants USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- +goose Down
DROP TABLE break_glass_grants;
