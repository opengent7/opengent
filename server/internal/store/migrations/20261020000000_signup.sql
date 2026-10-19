-- +goose Up
-- 自助注册（需求文档 §6.8.2，P1；M5 T4）：申请经邮箱验证后直接创建租户，或等待超级管理员审批。平台级记录，不按租户启用 RLS。
CREATE TABLE signup_requests (
    id              text PRIMARY KEY,
    email           text NOT NULL,
    name            text NOT NULL,
    password_hash   text NOT NULL,
    tenant_name     text NOT NULL,
    tenant_slug     text NOT NULL,
    locale          text NOT NULL DEFAULT 'zh-CN',
    token_hash      text NOT NULL UNIQUE,
    status          text NOT NULL CHECK (status IN ('pending_email', 'pending_approval', 'approved', 'rejected', 'expired')),
    expires_at      timestamptz NOT NULL,
    verified_at     timestamptz,
    decided_at      timestamptz,
    decided_by      text REFERENCES users (id) ON DELETE SET NULL,
    reject_reason   text NOT NULL DEFAULT '',
    tenant_id       text REFERENCES tenants (id) ON DELETE SET NULL,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX signup_requests_status ON signup_requests (status, created_at DESC);
CREATE INDEX signup_requests_email ON signup_requests (lower(email));
CREATE INDEX signup_requests_decided_by ON signup_requests (decided_by);
CREATE INDEX signup_requests_tenant ON signup_requests (tenant_id);

-- 自助套餐（M5 T4）：租户管理员可以在这些套餐之间切换，不涉及计费。
ALTER TABLE plans ADD COLUMN self_service boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE plans DROP COLUMN self_service;
DROP TABLE signup_requests;
