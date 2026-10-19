-- +goose Up
-- 个人 API Token（需求文档 §6.2，P1；M5 A1）：用户以本人身份调用平台 API。只保存哈希、开头与末 4 位；必须设置过期时间。
-- 与登录会话一样在认证阶段（尚未确定租户）读取，是用户级的身份表，不按租户启用 RLS。
CREATE TABLE api_tokens (
    id           text PRIMARY KEY,
    user_id      text NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    name         text NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
    token_hash   text NOT NULL UNIQUE,
    prefix       text NOT NULL,
    last4        text NOT NULL,
    scopes       text[] NOT NULL CHECK (cardinality(scopes) > 0 AND scopes <@ ARRAY['read', 'write']),
    expires_at   timestamptz NOT NULL,
    last_used_at timestamptz,
    revoked_at   timestamptz,
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX api_tokens_user ON api_tokens (user_id, created_at DESC);

-- +goose Down
DROP TABLE api_tokens;
