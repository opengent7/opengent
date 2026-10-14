-- +goose Up
-- 桌面端登录（OAuth 2.0 原生应用授权码 + PKCE）的一次性授权码。平台级（不属于租户），与 auth_sessions 一样不启用 RLS。
-- 只保存授权码的哈希；session_family_id 记录兑换时开始的登录会话，授权码被重放时据此吊销。
CREATE TABLE native_auth_codes (
    code_hash         text PRIMARY KEY,
    user_id           text NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    code_challenge    text NOT NULL,
    redirect_uri      text NOT NULL,
    expires_at        timestamptz NOT NULL,
    used_at           timestamptz,
    session_family_id text,
    created_at        timestamptz NOT NULL DEFAULT now(),
    updated_at        timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX native_auth_codes_user_id ON native_auth_codes (user_id);
CREATE INDEX native_auth_codes_expires_at ON native_auth_codes (expires_at);

-- +goose Down
DROP TABLE native_auth_codes;
