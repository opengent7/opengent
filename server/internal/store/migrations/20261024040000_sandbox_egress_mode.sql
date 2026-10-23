-- +goose Up
-- M7-6（plan-m7-sandbox-drivers.md 第五节）：沙箱目标的出站方式 egress_mode。tunnel（默认）经实例主动隧道交给 Gateway
-- 判定（D-061）；platform 把出站规则翻译为沙箱平台的原生策略，出站直连。只有驱动支持原生策略时才能选择 platform
-- （service 层校验）。向前兼容：加带默认值的列，上一版本不读写它（sqlc 生成的查询列出具体列以外的 SELECT * 只多读一列）。
ALTER TABLE target_sandbox_configs
    ADD COLUMN egress_mode text NOT NULL DEFAULT 'tunnel' CONSTRAINT target_sandbox_configs_egress_mode_check CHECK (egress_mode IN ('tunnel', 'platform'));

-- 实例上最近一次成功下发的原生出站策略与未完成的更新（M7-6 同步与失败收紧）。只有下发过原生策略的实例有记录：目标改回
-- tunnel 且最小策略下发成功后删除。applied_policy 是策略本身（域名与网段，不含密钥），用于判断一次变更是否收紧；
-- pending_since 是当前这次收紧第一次失败的时间（60 秒后回退到最小策略，仍失败则停止实例）。
CREATE TABLE instance_platform_egress (
    instance_id    text PRIMARY KEY REFERENCES agent_instances (id) ON DELETE CASCADE,
    tenant_id      text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    project_id     text NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    target_id      text NOT NULL REFERENCES execution_targets (id) ON DELETE CASCADE,
    applied_policy jsonb NOT NULL DEFAULT '{}' CONSTRAINT instance_platform_egress_policy_object CHECK (jsonb_typeof(applied_policy) = 'object'),
    applied_digest text NOT NULL DEFAULT '',
    applied_at     timestamptz,
    pending_digest text NOT NULL DEFAULT '',
    pending_since  timestamptz,
    attempts       integer NOT NULL DEFAULT 0,
    last_error     text NOT NULL DEFAULT '',
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX instance_platform_egress_tenant_target ON instance_platform_egress (tenant_id, target_id);
CREATE INDEX instance_platform_egress_project ON instance_platform_egress (project_id);
CREATE INDEX instance_platform_egress_target ON instance_platform_egress (target_id);
ALTER TABLE instance_platform_egress ENABLE ROW LEVEL SECURITY;
ALTER TABLE instance_platform_egress FORCE ROW LEVEL SECURITY;
CREATE POLICY instance_platform_egress_scope ON instance_platform_egress
    USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- +goose Down
-- 回退前把 platform 目标改回 tunnel 不可行（上一版本没有这一列，运行中实例的平台策略也不会被收回）：只删除列与表，
-- 运维文档要求回退前先把这些目标改回 tunnel 并等待同步完成。
DROP TABLE instance_platform_egress;
ALTER TABLE target_sandbox_configs DROP COLUMN egress_mode;
