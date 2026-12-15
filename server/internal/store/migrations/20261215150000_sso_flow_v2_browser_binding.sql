-- +goose Up
-- SSO v2 浏览器绑定与两段提交（plan-client-instance-environment.md §6.4）：
-- oidc_login_states 与 oidc_email_verifications 均为纯新增列与索引，保持滚动发布兼容。

ALTER TABLE oidc_login_states
    ADD COLUMN status               text     NOT NULL DEFAULT 'pending_callback'
        CHECK (status IN ('pending_callback', 'pending_completion')),
    ADD COLUMN flow_version         smallint NOT NULL DEFAULT 1
        CHECK (flow_version IN (1, 2)),
    ADD COLUMN browser_binding_hash text,
    ADD COLUMN initiator_nonce      text,
    ADD COLUMN completion_code_hash text,
    ADD COLUMN completion_user_id   text,
    ADD COLUMN completion_kind      text
        CHECK (completion_kind IS NULL OR completion_kind IN ('bound', 'auto_join')),
    ADD COLUMN completion_issuer    text,
    ADD COLUMN completion_subject   text,
    ADD COLUMN completion_email     text,
    ADD COLUMN completion_name      text,
    ADD COLUMN completion_domain    text,
    ADD COLUMN completion_groups    jsonb;

CREATE INDEX oidc_login_states_status_expires_at
    ON oidc_login_states (status, expires_at);

CREATE UNIQUE INDEX oidc_login_states_completion_code_unique
    ON oidc_login_states (tenant_id, completion_code_hash)
    WHERE status = 'pending_completion';

ALTER TABLE oidc_email_verifications
    ADD COLUMN flow_version         smallint NOT NULL DEFAULT 1
        CHECK (flow_version IN (1, 2)),
    ADD COLUMN browser_binding_hash text,
    ADD COLUMN initiator_nonce      text;

-- +goose Down
ALTER TABLE oidc_email_verifications
    DROP COLUMN initiator_nonce,
    DROP COLUMN browser_binding_hash,
    DROP COLUMN flow_version;

DROP INDEX oidc_login_states_completion_code_unique;
DROP INDEX oidc_login_states_status_expires_at;

ALTER TABLE oidc_login_states
    DROP COLUMN completion_groups,
    DROP COLUMN completion_domain,
    DROP COLUMN completion_name,
    DROP COLUMN completion_email,
    DROP COLUMN completion_subject,
    DROP COLUMN completion_issuer,
    DROP COLUMN completion_kind,
    DROP COLUMN completion_user_id,
    DROP COLUMN completion_code_hash,
    DROP COLUMN initiator_nonce,
    DROP COLUMN browser_binding_hash,
    DROP COLUMN flow_version,
    DROP COLUMN status;
