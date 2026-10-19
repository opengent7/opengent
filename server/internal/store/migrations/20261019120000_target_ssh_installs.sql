-- +goose Up
-- 平台经 SSH 代为安装 Node Agent（需求文档 §8.5.2；M4 S4）。SSH 凭据（私钥或密码）以主密钥信封加密，只在安装期间保存，
-- 完成后删除（credential_enc 置空），除非管理员选择保留（重装 / 升级时使用）。host_key_fingerprint 是首次连接时记录或
-- 管理员提供的主机密钥指纹，之后的连接必须一致。output 只保存安装输出的末尾（不含引导令牌）。
CREATE TABLE target_ssh_installs (
    id                   text PRIMARY KEY,
    tenant_id            text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    target_id            text NOT NULL REFERENCES execution_targets (id) ON DELETE CASCADE,
    host                 text NOT NULL,
    port                 integer NOT NULL CHECK (port BETWEEN 1 AND 65535),
    username             text NOT NULL,
    auth_method          text NOT NULL CHECK (auth_method IN ('private_key', 'password')),
    credential_enc       bytea,
    keep_credential      boolean NOT NULL DEFAULT false,
    host_key_fingerprint text NOT NULL DEFAULT '',
    status               text NOT NULL CHECK (status IN ('pending', 'running', 'succeeded', 'failed')),
    error                text NOT NULL DEFAULT '',
    output               text NOT NULL DEFAULT '',
    created_by           text REFERENCES users (id) ON DELETE SET NULL,
    created_at           timestamptz NOT NULL DEFAULT now(),
    updated_at           timestamptz NOT NULL DEFAULT now(),
    finished_at          timestamptz
);
CREATE INDEX target_ssh_installs_tenant_target ON target_ssh_installs (tenant_id, target_id, created_at DESC);
CREATE INDEX target_ssh_installs_target ON target_ssh_installs (target_id);
CREATE INDEX target_ssh_installs_created_by ON target_ssh_installs (created_by);
ALTER TABLE target_ssh_installs ENABLE ROW LEVEL SECURITY;
ALTER TABLE target_ssh_installs FORCE ROW LEVEL SECURITY;
CREATE POLICY target_ssh_installs_scope ON target_ssh_installs USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- +goose Down
DROP TABLE target_ssh_installs;
