-- +goose Up
-- 租户 SSO 支持国内身份提供方（M5 T5）：protocol 区分 OIDC 与飞书 / 钉钉 / 企业微信。
-- 国内协议的 issuer 列保存由协议与应用 ID 组成的身份签发方（例如 feishu:cli_xxx），供身份绑定使用。
ALTER TABLE tenant_sso_providers
    ADD COLUMN protocol text NOT NULL DEFAULT 'oidc' CHECK (protocol IN ('oidc', 'feishu', 'dingtalk', 'wecom')),
    -- org_id 限制只允许该组织的用户登录：飞书 tenant_key、钉钉 corpId；为空表示不限制（企业微信固定为 client_id 即 corpid）。
    ADD COLUMN org_id text NOT NULL DEFAULT '',
    -- agent_id 是企业微信自建应用的 AgentId。
    ADD COLUMN agent_id text NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE tenant_sso_providers DROP COLUMN agent_id, DROP COLUMN org_id, DROP COLUMN protocol;
