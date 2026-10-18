-- +goose Up
-- 沙箱平台目标（需求文档 §8.8.3；M2 U5）：execution_targets.type 增加 sandbox。沙箱目标没有节点，实例经实例主动隧道访问；
-- 驱动、托管方式、Endpoint、地域、数据处理方与并发限额记录在 target_sandbox_configs，平台账号的 API Key 以主密钥信封加密、
-- 只写不读（只保存末 4 位与最近一次连通性校验的结果）。
ALTER TABLE execution_targets DROP CONSTRAINT execution_targets_type_check;
ALTER TABLE execution_targets ADD CONSTRAINT execution_targets_type_check CHECK (type IN ('docker', 'kubernetes', 'ssh', 'sandbox'));

CREATE TABLE target_sandbox_configs (
    target_id       text PRIMARY KEY REFERENCES execution_targets (id) ON DELETE CASCADE,
    tenant_id       text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    driver          text NOT NULL CHECK (driver IN ('opensandbox', 'e2b')),
    hosting         text NOT NULL CHECK (hosting IN ('self-hosted', 'saas')),
    endpoint        text NOT NULL,
    -- region 与 data_processor 是数据驻留地域与数据处理方（SaaS 必填，§8.8.4）。
    region          text NOT NULL DEFAULT '',
    data_processor  text NOT NULL DEFAULT '',
    -- max_concurrency 是平台账号的并发限额：同时占用计算资源的实例数上限（调度按它计算容量）。
    max_concurrency integer NOT NULL CHECK (max_concurrency BETWEEN 1 AND 10000),
    credential_enc  bytea,
    key_last4       text NOT NULL DEFAULT '',
    check_result    jsonb NOT NULL DEFAULT '{}',
    checked_at      timestamptz,
    healthy         boolean NOT NULL DEFAULT false,
    created_by      text REFERENCES users (id) ON DELETE SET NULL,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    -- OpenSandbox 只有自托管；SaaS 必须标注数据处理方与地域。
    CONSTRAINT target_sandbox_configs_hosting CHECK (driver <> 'opensandbox' OR hosting = 'self-hosted'),
    CONSTRAINT target_sandbox_configs_saas_labels CHECK (hosting <> 'saas' OR (region <> '' AND data_processor <> ''))
);
CREATE INDEX target_sandbox_configs_tenant ON target_sandbox_configs (tenant_id);
CREATE INDEX target_sandbox_configs_created_by ON target_sandbox_configs (created_by);
ALTER TABLE target_sandbox_configs ENABLE ROW LEVEL SECURITY;
ALTER TABLE target_sandbox_configs FORCE ROW LEVEL SECURITY;
CREATE POLICY target_sandbox_configs_scope ON target_sandbox_configs USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- SaaS 托管的沙箱平台默认关闭：超级管理员在套餐中开放（§8.8.4）。
ALTER TABLE plans ADD COLUMN allow_saas_sandbox boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE plans DROP COLUMN allow_saas_sandbox;
DROP TABLE target_sandbox_configs;
DELETE FROM execution_targets WHERE type = 'sandbox';
ALTER TABLE execution_targets DROP CONSTRAINT execution_targets_type_check;
ALTER TABLE execution_targets ADD CONSTRAINT execution_targets_type_check CHECK (type IN ('docker', 'kubernetes', 'ssh'));
