-- +goose Up
-- 三作用域密钥（M1b G4，需求文档 §6.5）：租户 / 项目 / 成员三个作用域，值信封加密（internal/secret，D-018），只写不读。
-- 实例绑定在启动时由控制面解密下发，Runtime Agent 写入实例内 tmpfs 与 T3 进程环境（D-032）。
CREATE TABLE secrets (
    id                  text PRIMARY KEY,
    tenant_id           text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    scope               text NOT NULL CHECK (scope IN ('tenant', 'project', 'user')),
    -- 项目级密钥所属项目；成员级密钥的所有者。其他作用域为空串，便于唯一约束。
    project_id          text NOT NULL DEFAULT '',
    owner_id            text NOT NULL DEFAULT '',
    name                text NOT NULL,
    -- env：注入环境变量 env_name 并写入密钥文件；file：只写入 /run/opengent/secrets/{file_name}；
    -- api_key：模型供应商引用的租户级密钥，不能绑定到实例。
    type                text NOT NULL CHECK (type IN ('env', 'file', 'api_key')),
    env_name            text NOT NULL DEFAULT '',
    file_name           text NOT NULL DEFAULT '',
    description         text NOT NULL DEFAULT '',
    value_enc           bytea NOT NULL,
    last4               text NOT NULL,
    -- 租户级密钥可用的项目；空表示全部项目。
    allowed_project_ids text[] NOT NULL DEFAULT '{}',
    created_by          text REFERENCES users (id) ON DELETE SET NULL,
    created_at          timestamptz NOT NULL DEFAULT now(),
    updated_at          timestamptz NOT NULL DEFAULT now(),
    CHECK ((scope = 'project') = (project_id <> '')),
    CHECK ((scope = 'user') = (owner_id <> '')),
    CHECK (type <> 'api_key' OR scope = 'tenant'),
    CHECK (type <> 'env' OR env_name <> ''),
    CHECK (scope = 'tenant' OR cardinality(allowed_project_ids) = 0)
);
CREATE UNIQUE INDEX secrets_name ON secrets (tenant_id, scope, project_id, owner_id, name);
CREATE INDEX secrets_tenant_project ON secrets (tenant_id, project_id) WHERE scope = 'project';
CREATE INDEX secrets_tenant_owner ON secrets (tenant_id, owner_id) WHERE scope = 'user';
CREATE INDEX secrets_created_by ON secrets (created_by);

ALTER TABLE secrets ENABLE ROW LEVEL SECURITY;
ALTER TABLE secrets FORCE ROW LEVEL SECURITY;
CREATE POLICY secrets_scope ON secrets USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- 实例绑定的密钥（由实例所有者维护）。删除密钥或实例时解除绑定。
CREATE TABLE instance_secret_bindings (
    tenant_id   text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    instance_id text NOT NULL REFERENCES agent_instances (id) ON DELETE CASCADE,
    secret_id   text NOT NULL REFERENCES secrets (id) ON DELETE CASCADE,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (instance_id, secret_id)
);
CREATE INDEX instance_secret_bindings_tenant ON instance_secret_bindings (tenant_id, instance_id);
CREATE INDEX instance_secret_bindings_secret ON instance_secret_bindings (secret_id);

ALTER TABLE instance_secret_bindings ENABLE ROW LEVEL SECURITY;
ALTER TABLE instance_secret_bindings FORCE ROW LEVEL SECURITY;
CREATE POLICY instance_secret_bindings_scope ON instance_secret_bindings
    USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- 模型供应商改为引用租户级 api_key 密钥，并可限定项目。旧的 api_key_enc 在控制面启动时迁移为密钥（需要用应用的主密钥
-- 重新加密，不能在 SQL 中完成），之后的版本再删除该列（两步迁移，保持向前兼容一个版本）。
ALTER TABLE model_providers ADD COLUMN secret_id text REFERENCES secrets (id) ON DELETE RESTRICT;
ALTER TABLE model_providers ADD COLUMN allowed_project_ids text[] NOT NULL DEFAULT '{}';
ALTER TABLE model_providers ALTER COLUMN api_key_enc DROP NOT NULL;
ALTER TABLE model_providers ALTER COLUMN api_key_last4 SET DEFAULT '';
CREATE INDEX model_providers_secret_id ON model_providers (secret_id);

-- +goose Down
DROP INDEX model_providers_secret_id;
ALTER TABLE model_providers ALTER COLUMN api_key_last4 DROP DEFAULT;
ALTER TABLE model_providers ALTER COLUMN api_key_enc SET NOT NULL;
ALTER TABLE model_providers DROP COLUMN allowed_project_ids;
ALTER TABLE model_providers DROP COLUMN secret_id;
DROP TABLE instance_secret_bindings;
DROP TABLE secrets;
