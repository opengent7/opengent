-- +goose Up
-- 服务账号（需求文档 §6.2、§10.2.16，P1；M5 A2）。每个服务账号对应一条 kind='service_account' 的 users 记录（ID 与
-- 服务账号相同，前缀 sa_），以该用户的租户成员关系与项目成员关系表达角色与项目范围，复用现有的授权、RLS 与外键。
-- API Key 保存在 api_tokens（user_id 为服务账号 ID）。
ALTER TABLE users ADD COLUMN kind text NOT NULL DEFAULT 'human' CHECK (kind IN ('human', 'service_account'));

CREATE TABLE service_accounts (
    id          text PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
    tenant_id   text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    name        text NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
    description text NOT NULL DEFAULT '' CHECK (length(description) <= 500),
    role        text NOT NULL CHECK (role IN ('tenant_admin', 'project_admin', 'project_member')),
    scopes      text[] NOT NULL CHECK (cardinality(scopes) > 0 AND scopes <@ ARRAY['read', 'write']),
    status      text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled')),
    created_by  text REFERENCES users (id) ON DELETE SET NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX service_accounts_tenant_name ON service_accounts (tenant_id, lower(name));
CREATE INDEX service_accounts_created_by ON service_accounts (created_by);
ALTER TABLE service_accounts ENABLE ROW LEVEL SECURITY;
ALTER TABLE service_accounts FORCE ROW LEVEL SECURITY;
CREATE POLICY service_accounts_scope ON service_accounts USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- +goose Down
DROP TABLE service_accounts;
DELETE FROM users WHERE kind = 'service_account';
ALTER TABLE users DROP COLUMN kind;
