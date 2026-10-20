-- +goose Up
-- 企业微信客户端内网页授权（D-075）：记录登录是否从客户端内发起，回调取不到邮箱时据此给出不同的提示
-- （扫码登录提示改在企业微信中打开，客户端内授权仍取不到时提示联系管理员）。
ALTER TABLE oidc_login_states ADD COLUMN in_app boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE oidc_login_states DROP COLUMN in_app;
