-- +goose Up
-- 出站规则与内置预设（M1b N3，需求文档 §8.6.7）。project_id 为空表示租户级规则（对全部项目生效）。
CREATE TABLE egress_rules (
    id          text PRIMARY KEY,
    tenant_id   text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    project_id  text REFERENCES projects (id) ON DELETE CASCADE,
    domain      text NOT NULL DEFAULT '',
    cidr        text NOT NULL DEFAULT '',
    ports       integer[] NOT NULL DEFAULT '{}',
    action      text NOT NULL CHECK (action IN ('allow', 'deny')),
    expires_at  timestamptz,
    description text NOT NULL DEFAULT '',
    -- 来源：manual 为直接添加；request 为审批通过的申请（N4）。
    source      text NOT NULL DEFAULT 'manual' CHECK (source IN ('manual', 'request')),
    created_by  text NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    CHECK ((domain = '') <> (cidr = ''))
);
CREATE INDEX egress_rules_tenant_project ON egress_rules (tenant_id, project_id);
CREATE INDEX egress_rules_project_id ON egress_rules (project_id);

-- 内置预设的停用记录（没有记录表示启用，需求文档 §8.6.7"默认全部启用"）。
CREATE TABLE egress_preset_settings (
    tenant_id  text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    preset     text NOT NULL,
    enabled    boolean NOT NULL,
    updated_by text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, preset)
);

-- 每个节点最近一次下发的出站策略摘要，避免重复下发（N2 / N3）。
ALTER TABLE target_nodes ADD COLUMN egress_policy_hash text NOT NULL DEFAULT '';

ALTER TABLE egress_rules ENABLE ROW LEVEL SECURITY;
ALTER TABLE egress_rules FORCE ROW LEVEL SECURITY;
CREATE POLICY egress_rules_scope ON egress_rules USING (app_platform_scope() OR tenant_id = app_tenant_id());
ALTER TABLE egress_preset_settings ENABLE ROW LEVEL SECURITY;
ALTER TABLE egress_preset_settings FORCE ROW LEVEL SECURITY;
CREATE POLICY egress_preset_settings_scope ON egress_preset_settings USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- +goose Down
ALTER TABLE target_nodes DROP COLUMN egress_policy_hash;
DROP TABLE egress_preset_settings;
DROP TABLE egress_rules;
