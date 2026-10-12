-- +goose Up
-- 项目的出站放行申请（M1b N4，需求文档 §8.6.7"项目级规则与审批"）：项目管理员提交，租户管理员批准（可收窄或升级为
-- 租户级）或拒绝（必须填写原因）。批准时创建规则（egress_rules.source = 'request'）。
CREATE TABLE egress_rule_requests (
    id              text PRIMARY KEY,
    tenant_id       text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    project_id      text NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    requested_by    text NOT NULL,
    domain          text NOT NULL DEFAULT '',
    cidr            text NOT NULL DEFAULT '',
    ports           integer[] NOT NULL DEFAULT '{}',
    expires_at      timestamptz,
    reason          text NOT NULL,
    status          text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'rejected')),
    decided_by      text,
    decided_at      timestamptz,
    decision_reason text NOT NULL DEFAULT '',
    rule_id         text REFERENCES egress_rules (id) ON DELETE SET NULL,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    CHECK ((domain = '') <> (cidr = ''))
);
CREATE INDEX egress_rule_requests_tenant_status ON egress_rule_requests (tenant_id, status, created_at);
CREATE INDEX egress_rule_requests_project_id ON egress_rule_requests (project_id);
CREATE INDEX egress_rule_requests_rule_id ON egress_rule_requests (rule_id);

ALTER TABLE egress_rule_requests ENABLE ROW LEVEL SECURITY;
ALTER TABLE egress_rule_requests FORCE ROW LEVEL SECURITY;
CREATE POLICY egress_rule_requests_scope ON egress_rule_requests USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- +goose Down
DROP TABLE egress_rule_requests;
