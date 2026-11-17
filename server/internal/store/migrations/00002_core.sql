-- +goose Up
-- 数据模型 v1：租户、套餐、用户、成员关系、项目、会话、邀请、审计、通知（M1a 任务 A2）。
-- 约定见 AGENTS.md §3.5、§3.8；字段设计见 docs/design/plan-api-and-data-model.md 第 4 节。

-- 应用运行时使用的角色。应用以此角色执行查询，使行级安全（RLS）生效；
-- 迁移以表所有者身份执行。超级用户会绕过 RLS，因此应用不能直接以超级用户身份查询。
-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'opengent_app') THEN
        CREATE ROLE opengent_app NOLOGIN;
    END IF;
END
$$;
-- +goose StatementEnd

GRANT USAGE ON SCHEMA public TO opengent_app;
ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO opengent_app;
-- 00001 中的表早于默认授权，需要显式授权。
GRANT SELECT, INSERT, UPDATE, DELETE ON schema_info TO opengent_app;

-- 作用域辅助函数：读取事务级设置，未设置时返回 NULL。
CREATE FUNCTION app_tenant_id() RETURNS text LANGUAGE sql STABLE
    AS $$ SELECT NULLIF(current_setting('app.tenant_id', true), '') $$;
CREATE FUNCTION app_user_id() RETURNS text LANGUAGE sql STABLE
    AS $$ SELECT NULLIF(current_setting('app.user_id', true), '') $$;
CREATE FUNCTION app_platform_scope() RETURNS boolean LANGUAGE sql STABLE
    AS $$ SELECT coalesce(current_setting('app.platform_scope', true), '') = 'on' $$;

CREATE TABLE plans (
    id             text PRIMARY KEY,
    key            text NOT NULL UNIQUE,
    name           text NOT NULL,
    default_quotas jsonb NOT NULL DEFAULT '{}',
    max_projects   integer,
    features       jsonb NOT NULL DEFAULT '{}',
    is_default     boolean NOT NULL DEFAULT false,
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX plans_single_default ON plans (is_default) WHERE is_default;

CREATE TABLE tenants (
    id               text PRIMARY KEY,
    name             text NOT NULL,
    slug             text NOT NULL UNIQUE CHECK (slug ~ '^[a-z0-9][a-z0-9-]{1,62}$'),
    status           text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'suspended', 'deleting')),
    plan_id          text NOT NULL REFERENCES plans (id),
    quota_overrides  jsonb NOT NULL DEFAULT '{}',
    branding         jsonb NOT NULL DEFAULT '{}',
    default_locale   text NOT NULL DEFAULT 'zh-CN',
    default_timezone text NOT NULL DEFAULT 'Asia/Shanghai',
    security_policy  jsonb NOT NULL DEFAULT '{}',
    settings         jsonb NOT NULL DEFAULT '{}',
    delete_after     timestamptz,
    created_at       timestamptz NOT NULL DEFAULT now(),
    updated_at       timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX tenants_plan_id ON tenants (plan_id);

CREATE TABLE users (
    id                   text PRIMARY KEY,
    email                text NOT NULL,
    name                 text NOT NULL,
    password_hash        text,
    status               text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled')),
    is_super_admin       boolean NOT NULL DEFAULT false,
    must_change_password boolean NOT NULL DEFAULT false,
    locale               text,
    timezone             text,
    preferences          jsonb NOT NULL DEFAULT '{}',
    last_tenant_id       text REFERENCES tenants (id) ON DELETE SET NULL,
    last_login_at        timestamptz,
    created_at           timestamptz NOT NULL DEFAULT now(),
    updated_at           timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX users_email_lower ON users (lower(email));
CREATE INDEX users_last_tenant_id ON users (last_tenant_id);

CREATE TABLE memberships (
    tenant_id      text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    user_id        text NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    role           text NOT NULL CHECK (role IN ('tenant_admin', 'member', 'auditor')),
    status         text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled')),
    last_active_at timestamptz,
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, user_id)
);
CREATE INDEX memberships_user_id ON memberships (user_id);

CREATE TABLE projects (
    id                       text PRIMARY KEY,
    tenant_id                text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    name                     text NOT NULL,
    slug                     text NOT NULL CHECK (slug ~ '^[a-z0-9][a-z0-9-]{0,62}$'),
    description              text NOT NULL DEFAULT '',
    status                   text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'archived')),
    quota_overrides          jsonb NOT NULL DEFAULT '{}',
    allowed_instance_classes text[],
    created_by               text REFERENCES users (id) ON DELETE SET NULL,
    created_at               timestamptz NOT NULL DEFAULT now(),
    updated_at               timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, slug)
);
CREATE INDEX projects_created_by ON projects (created_by);

CREATE TABLE project_members (
    project_id text NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    tenant_id  text NOT NULL,
    user_id    text NOT NULL,
    role       text NOT NULL CHECK (role IN ('project_admin', 'project_member')),
    added_by   text REFERENCES users (id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (project_id, user_id),
    FOREIGN KEY (tenant_id, user_id) REFERENCES memberships (tenant_id, user_id) ON DELETE CASCADE
);
CREATE INDEX project_members_tenant_user ON project_members (tenant_id, user_id);
CREATE INDEX project_members_added_by ON project_members (added_by);

CREATE TABLE auth_sessions (
    id                 text PRIMARY KEY,
    user_id            text NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    refresh_token_hash text NOT NULL UNIQUE,
    rotated_from       text REFERENCES auth_sessions (id) ON DELETE SET NULL,
    device             text NOT NULL DEFAULT '',
    ip                 text NOT NULL DEFAULT '',
    user_agent         text NOT NULL DEFAULT '',
    expires_at         timestamptz NOT NULL,
    revoked_at         timestamptz,
    created_at         timestamptz NOT NULL DEFAULT now(),
    updated_at         timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX auth_sessions_user_id ON auth_sessions (user_id);
CREATE INDEX auth_sessions_rotated_from ON auth_sessions (rotated_from);

CREATE TABLE tenant_invitations (
    id          text PRIMARY KEY,
    tenant_id   text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    email       text NOT NULL,
    role        text NOT NULL CHECK (role IN ('tenant_admin', 'member', 'auditor')),
    project_ids text[] NOT NULL DEFAULT '{}',
    token_hash  text NOT NULL UNIQUE,
    invited_by  text REFERENCES users (id) ON DELETE SET NULL,
    expires_at  timestamptz NOT NULL,
    accepted_at timestamptz,
    revoked_at  timestamptz,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX tenant_invitations_tenant_id ON tenant_invitations (tenant_id);
CREATE INDEX tenant_invitations_invited_by ON tenant_invitations (invited_by);

CREATE TABLE audit_logs (
    id            text PRIMARY KEY,
    tenant_id     text REFERENCES tenants (id) ON DELETE SET NULL,
    actor_type    text NOT NULL CHECK (actor_type IN ('user', 'service_account', 'system')),
    actor_id      text NOT NULL,
    actor_role    text NOT NULL DEFAULT '',
    ip            text NOT NULL DEFAULT '',
    user_agent    text NOT NULL DEFAULT '',
    action        text NOT NULL,
    resource_type text NOT NULL,
    resource_id   text NOT NULL DEFAULT '',
    params_digest jsonb NOT NULL DEFAULT '{}',
    result        text NOT NULL CHECK (result IN ('success', 'failure')),
    created_at    timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX audit_logs_tenant_created ON audit_logs (tenant_id, created_at DESC);

CREATE TABLE notifications (
    id         text PRIMARY KEY,
    user_id    text NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    tenant_id  text REFERENCES tenants (id) ON DELETE CASCADE,
    type       text NOT NULL,
    title      text NOT NULL,
    body       text NOT NULL DEFAULT '',
    data       jsonb NOT NULL DEFAULT '{}',
    read_at    timestamptz,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX notifications_user_created ON notifications (user_id, created_at DESC);
CREATE INDEX notifications_tenant_id ON notifications (tenant_id);

-- 审计日志只追加（AGENTS.md §3.8）。
REVOKE UPDATE, DELETE ON audit_logs FROM opengent_app;

-- 行级安全。FORCE 使表所有者同样受限；平台作用域（超级管理员跨租户操作）显式打开。
ALTER TABLE tenants ENABLE ROW LEVEL SECURITY;
ALTER TABLE tenants FORCE ROW LEVEL SECURITY;
CREATE POLICY tenants_scope ON tenants
    USING (app_platform_scope() OR id = app_tenant_id()
           OR EXISTS (SELECT 1 FROM memberships m WHERE m.tenant_id = tenants.id AND m.user_id = app_user_id()));

ALTER TABLE memberships ENABLE ROW LEVEL SECURITY;
ALTER TABLE memberships FORCE ROW LEVEL SECURITY;
CREATE POLICY memberships_scope ON memberships
    USING (app_platform_scope() OR tenant_id = app_tenant_id() OR user_id = app_user_id());

ALTER TABLE projects ENABLE ROW LEVEL SECURITY;
ALTER TABLE projects FORCE ROW LEVEL SECURITY;
CREATE POLICY projects_scope ON projects USING (app_platform_scope() OR tenant_id = app_tenant_id());

ALTER TABLE project_members ENABLE ROW LEVEL SECURITY;
ALTER TABLE project_members FORCE ROW LEVEL SECURITY;
CREATE POLICY project_members_scope ON project_members USING (app_platform_scope() OR tenant_id = app_tenant_id());

ALTER TABLE tenant_invitations ENABLE ROW LEVEL SECURITY;
ALTER TABLE tenant_invitations FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_invitations_scope ON tenant_invitations USING (app_platform_scope() OR tenant_id = app_tenant_id());

ALTER TABLE audit_logs ENABLE ROW LEVEL SECURITY;
ALTER TABLE audit_logs FORCE ROW LEVEL SECURITY;
CREATE POLICY audit_logs_read ON audit_logs FOR SELECT USING (app_platform_scope() OR tenant_id = app_tenant_id());
-- 写入审计时作用域可能尚未建立（例如登录失败），因此写入不受租户限制。
CREATE POLICY audit_logs_insert ON audit_logs FOR INSERT WITH CHECK (true);

ALTER TABLE notifications ENABLE ROW LEVEL SECURITY;
ALTER TABLE notifications FORCE ROW LEVEL SECURITY;
CREATE POLICY notifications_scope ON notifications USING (app_platform_scope() OR user_id = app_user_id());

-- 默认套餐：私有化部署内置不限额（需求文档 §6.8.4）。
INSERT INTO plans (id, key, name, default_quotas, is_default)
VALUES ('pln_default', 'default', 'Default', '{"member_instances": 3, "member_running_instances": 2}', true);

-- +goose Down
-- tenants_scope 引用 memberships，而 memberships 又有外键指向 tenants：先删策略，表才能按顺序删除。
DROP POLICY tenants_scope ON tenants;
DROP TABLE notifications;
DROP TABLE audit_logs;
DROP TABLE tenant_invitations;
DROP TABLE auth_sessions;
DROP TABLE project_members;
DROP TABLE projects;
DROP TABLE memberships;
DROP TABLE users;
DROP TABLE tenants;
DROP TABLE plans;
DROP FUNCTION app_platform_scope();
DROP FUNCTION app_user_id();
DROP FUNCTION app_tenant_id();
REVOKE ALL ON schema_info FROM opengent_app;
ALTER DEFAULT PRIVILEGES IN SCHEMA public REVOKE SELECT, INSERT, UPDATE, DELETE ON TABLES FROM opengent_app;
REVOKE USAGE ON SCHEMA public FROM opengent_app;
