-- +goose Up
-- Skill、MCP 与 Agent 插件（M1b S1，需求文档 §9.8，D-033）：租户公用 / 项目自用条目（插件只有租户公用）、版本包、
-- 下发方式（租户层与项目层）与成员的实例开关。包内容存在 PostgreSQL（单个包 ≤ 10 MB，M2 迁移到对象存储）。
CREATE TABLE skills (
    id                 text PRIMARY KEY,
    tenant_id          text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    scope              text NOT NULL CHECK (scope IN ('tenant', 'project')),
    project_id         text NOT NULL DEFAULT '',
    name               text NOT NULL,
    description        text NOT NULL DEFAULT '',
    applicable_agents  text[] NOT NULL DEFAULT '{}',
    status             text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled', 'blocked')),
    current_version_id text,
    created_by         text REFERENCES users (id) ON DELETE SET NULL,
    created_at         timestamptz NOT NULL DEFAULT now(),
    updated_at         timestamptz NOT NULL DEFAULT now(),
    CHECK ((scope = 'project') = (project_id <> ''))
);
CREATE UNIQUE INDEX skills_name ON skills (tenant_id, scope, project_id, name);
CREATE INDEX skills_created_by ON skills (created_by);

CREATE TABLE skill_versions (
    id         text PRIMARY KEY,
    tenant_id  text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    skill_id   text NOT NULL REFERENCES skills (id) ON DELETE CASCADE,
    version    integer NOT NULL CHECK (version > 0),
    sha256     text NOT NULL,
    size_bytes bigint NOT NULL,
    source     jsonb NOT NULL,
    git_commit text NOT NULL DEFAULT '',
    content    bytea NOT NULL,
    created_by text REFERENCES users (id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (skill_id, version)
);
CREATE INDEX skill_versions_tenant ON skill_versions (tenant_id, skill_id);
CREATE INDEX skill_versions_created_by ON skill_versions (created_by);
ALTER TABLE skills ADD CONSTRAINT skills_current_version FOREIGN KEY (current_version_id) REFERENCES skill_versions (id) ON DELETE SET NULL;
CREATE INDEX skills_current_version_id ON skills (current_version_id);

CREATE TABLE mcp_servers (
    id                text PRIMARY KEY,
    tenant_id         text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    scope             text NOT NULL CHECK (scope IN ('tenant', 'project')),
    project_id        text NOT NULL DEFAULT '',
    name              text NOT NULL,
    description       text NOT NULL DEFAULT '',
    kind              text NOT NULL CHECK (kind IN ('stdio', 'remote')),
    -- stdio：{command, args, env, install}；remote：{url, transport, headers}。环境变量与请求头的值引用平台密钥（secret_ids）。
    config            jsonb NOT NULL,
    secret_ids        text[] NOT NULL DEFAULT '{}',
    applicable_agents text[] NOT NULL DEFAULT '{}',
    config_version    integer NOT NULL DEFAULT 1,
    status            text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled', 'blocked')),
    created_by        text REFERENCES users (id) ON DELETE SET NULL,
    created_at        timestamptz NOT NULL DEFAULT now(),
    updated_at        timestamptz NOT NULL DEFAULT now(),
    CHECK ((scope = 'project') = (project_id <> ''))
);
CREATE UNIQUE INDEX mcp_servers_name ON mcp_servers (tenant_id, scope, project_id, name);
CREATE INDEX mcp_servers_secret_ids ON mcp_servers USING gin (secret_ids);
CREATE INDEX mcp_servers_created_by ON mcp_servers (created_by);

-- Agent 插件只有租户公用一级（需求文档 §9.8、18.2 第 22 项）。
CREATE TABLE agent_plugins (
    id                 text PRIMARY KEY,
    tenant_id          text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    name               text NOT NULL,
    description        text NOT NULL DEFAULT '',
    agent              text NOT NULL CHECK (agent IN ('claude-code', 'codex')),
    status             text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled', 'blocked')),
    -- 已确认发布的版本；新上传的版本在确认前不下发。
    current_version_id text,
    -- 插件需要的环境变量 → 平台密钥：[{"env_name": "...", "secret_id": "sec_..."}]。
    secret_refs        jsonb NOT NULL DEFAULT '[]',
    secret_ids         text[] NOT NULL DEFAULT '{}',
    created_by         text REFERENCES users (id) ON DELETE SET NULL,
    created_at         timestamptz NOT NULL DEFAULT now(),
    updated_at         timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX agent_plugins_name ON agent_plugins (tenant_id, name);
CREATE INDEX agent_plugins_secret_ids ON agent_plugins USING gin (secret_ids);
CREATE INDEX agent_plugins_created_by ON agent_plugins (created_by);

CREATE TABLE agent_plugin_versions (
    id          text PRIMARY KEY,
    tenant_id   text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    plugin_id   text NOT NULL REFERENCES agent_plugins (id) ON DELETE CASCADE,
    version     integer NOT NULL CHECK (version > 0),
    sha256      text NOT NULL,
    size_bytes  bigint NOT NULL,
    source      jsonb NOT NULL,
    git_commit  text NOT NULL DEFAULT '',
    -- 审查摘要（命令、子 Agent、钩子、Skill、MCP Server、环境变量、域名）。
    manifest    jsonb NOT NULL,
    content     bytea NOT NULL,
    approved_by text REFERENCES users (id) ON DELETE SET NULL,
    approved_at timestamptz,
    created_by  text REFERENCES users (id) ON DELETE SET NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    UNIQUE (plugin_id, version)
);
CREATE INDEX agent_plugin_versions_tenant ON agent_plugin_versions (tenant_id, plugin_id);
CREATE INDEX agent_plugin_versions_created_by ON agent_plugin_versions (created_by);
CREATE INDEX agent_plugin_versions_approved_by ON agent_plugin_versions (approved_by);
ALTER TABLE agent_plugins ADD CONSTRAINT agent_plugins_current_version FOREIGN KEY (current_version_id) REFERENCES agent_plugin_versions (id) ON DELETE SET NULL;
CREATE INDEX agent_plugins_current_version_id ON agent_plugins (current_version_id);

-- 下发方式：project_id 为空是租户层（租户公用条目的默认下发方式），否则是项目层（项目自用条目的下发方式，或对租户公用条目的覆盖）。
-- 条目删除时由服务层一并删除（条目分在三张表中，不能用外键）。
CREATE TABLE capability_assignments (
    tenant_id       text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    project_id      text NOT NULL DEFAULT '',
    capability_type text NOT NULL CHECK (capability_type IN ('skill', 'mcp', 'plugin')),
    capability_id   text NOT NULL,
    mode            text NOT NULL CHECK (mode IN ('default', 'optional', 'disabled')),
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, project_id, capability_type, capability_id),
    CHECK (project_id <> '' OR mode <> 'disabled')
);
CREATE INDEX capability_assignments_capability ON capability_assignments (tenant_id, capability_type, capability_id);

-- 成员对实例的开关（没有记录时跟随下发方式）。
CREATE TABLE instance_capabilities (
    tenant_id       text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    instance_id     text NOT NULL REFERENCES agent_instances (id) ON DELETE CASCADE,
    capability_type text NOT NULL CHECK (capability_type IN ('skill', 'mcp', 'plugin')),
    capability_id   text NOT NULL,
    enabled         boolean NOT NULL,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (instance_id, capability_type, capability_id)
);
CREATE INDEX instance_capabilities_tenant ON instance_capabilities (tenant_id, instance_id);
CREATE INDEX instance_capabilities_capability ON instance_capabilities (tenant_id, capability_type, capability_id);

ALTER TABLE skills ENABLE ROW LEVEL SECURITY;
ALTER TABLE skills FORCE ROW LEVEL SECURITY;
CREATE POLICY skills_scope ON skills USING (app_platform_scope() OR tenant_id = app_tenant_id());
ALTER TABLE skill_versions ENABLE ROW LEVEL SECURITY;
ALTER TABLE skill_versions FORCE ROW LEVEL SECURITY;
CREATE POLICY skill_versions_scope ON skill_versions USING (app_platform_scope() OR tenant_id = app_tenant_id());
ALTER TABLE mcp_servers ENABLE ROW LEVEL SECURITY;
ALTER TABLE mcp_servers FORCE ROW LEVEL SECURITY;
CREATE POLICY mcp_servers_scope ON mcp_servers USING (app_platform_scope() OR tenant_id = app_tenant_id());
ALTER TABLE agent_plugins ENABLE ROW LEVEL SECURITY;
ALTER TABLE agent_plugins FORCE ROW LEVEL SECURITY;
CREATE POLICY agent_plugins_scope ON agent_plugins USING (app_platform_scope() OR tenant_id = app_tenant_id());
ALTER TABLE agent_plugin_versions ENABLE ROW LEVEL SECURITY;
ALTER TABLE agent_plugin_versions FORCE ROW LEVEL SECURITY;
CREATE POLICY agent_plugin_versions_scope ON agent_plugin_versions USING (app_platform_scope() OR tenant_id = app_tenant_id());
ALTER TABLE capability_assignments ENABLE ROW LEVEL SECURITY;
ALTER TABLE capability_assignments FORCE ROW LEVEL SECURITY;
CREATE POLICY capability_assignments_scope ON capability_assignments USING (app_platform_scope() OR tenant_id = app_tenant_id());
ALTER TABLE instance_capabilities ENABLE ROW LEVEL SECURITY;
ALTER TABLE instance_capabilities FORCE ROW LEVEL SECURITY;
CREATE POLICY instance_capabilities_scope ON instance_capabilities USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- +goose Down
DROP TABLE instance_capabilities;
DROP TABLE capability_assignments;
ALTER TABLE agent_plugins DROP CONSTRAINT agent_plugins_current_version;
DROP TABLE agent_plugin_versions;
DROP TABLE agent_plugins;
DROP TABLE mcp_servers;
ALTER TABLE skills DROP CONSTRAINT skills_current_version;
DROP TABLE skill_versions;
DROP TABLE skills;
