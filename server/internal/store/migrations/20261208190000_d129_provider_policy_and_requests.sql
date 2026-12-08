-- +goose Up
-- D-131 Phase 4 (PR 4.1 & PR 4.2):
-- 1. 平台级 D-129 个人订阅登录总闸门（默认全关，下限覆盖所有租户）。
ALTER TABLE platform_settings
    ADD COLUMN provider_policy jsonb NOT NULL DEFAULT '{}'::jsonb;

-- 2. 扩展出站规则来源枚举，支持个人订阅 Provider 审批通过后同步写入官方认证/API 域名预设。
ALTER TABLE egress_rules DROP CONSTRAINT egress_rules_source_check;
ALTER TABLE egress_rules ADD CONSTRAINT egress_rules_source_check
    CHECK (source IN ('manual', 'request', 'capability', 'provider_preset'));

-- 3. 租户级 Provider 启用申请审批队列（ID 前缀 pvq，强制开启 RLS）。
CREATE TABLE provider_enable_requests (
    id                      text PRIMARY KEY,
    tenant_id               text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    project_id              text NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    requested_by            text NOT NULL,
    driver                  text NOT NULL,
    acp_key                 text NOT NULL DEFAULT '',
    requested_mode          text NOT NULL CHECK (requested_mode IN ('gateway', 'personal_login')),
    reason                  text NOT NULL,
    status                  text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'rejected')),
    decided_by              text,
    decided_at              timestamptz,
    decision_reason         text NOT NULL DEFAULT '',
    applied_egress_rule_ids text[] NOT NULL DEFAULT '{}',
    created_at              timestamptz NOT NULL DEFAULT now(),
    updated_at              timestamptz NOT NULL DEFAULT now()
);

-- 同一 (tenant_id, driver, acp_key, requested_mode) 下仅允许一条 pending 申请（防刷单）。
CREATE UNIQUE INDEX provider_enable_requests_pending_uniq
    ON provider_enable_requests (tenant_id, driver, acp_key, requested_mode)
    WHERE status = 'pending';

CREATE INDEX provider_enable_requests_tenant_status
    ON provider_enable_requests (tenant_id, status, created_at DESC, id DESC);

CREATE INDEX provider_enable_requests_project_id
    ON provider_enable_requests (project_id);

ALTER TABLE provider_enable_requests ENABLE ROW LEVEL SECURITY;
ALTER TABLE provider_enable_requests FORCE ROW LEVEL SECURITY;
CREATE POLICY provider_enable_requests_scope ON provider_enable_requests
    USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- +goose Down
DROP TABLE provider_enable_requests;

UPDATE egress_rules SET source = 'manual' WHERE source = 'provider_preset';
ALTER TABLE egress_rules DROP CONSTRAINT egress_rules_source_check;
ALTER TABLE egress_rules ADD CONSTRAINT egress_rules_source_check
    CHECK (source IN ('manual', 'request', 'capability'));

ALTER TABLE platform_settings DROP COLUMN provider_policy;
