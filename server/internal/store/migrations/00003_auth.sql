-- +goose Up
-- 认证（M1a 任务 A3）：登录失败锁定与登录会话族。
-- 每次刷新令牌都会轮换出一行新的 auth_sessions，同一次登录产生的各行共享 family_id
-- （等于首行 id）。已轮换的令牌被再次使用时，按 family_id 吊销整次登录。

ALTER TABLE users
    ADD COLUMN failed_login_count  integer NOT NULL DEFAULT 0,
    ADD COLUMN locked_until        timestamptz,
    ADD COLUMN password_changed_at timestamptz;

ALTER TABLE auth_sessions ADD COLUMN family_id text;
UPDATE auth_sessions SET family_id = id WHERE family_id IS NULL;
ALTER TABLE auth_sessions ALTER COLUMN family_id SET NOT NULL;
CREATE INDEX auth_sessions_family_id ON auth_sessions (family_id);

-- +goose Down
DROP INDEX auth_sessions_family_id;
ALTER TABLE auth_sessions DROP COLUMN family_id;
ALTER TABLE users
    DROP COLUMN password_changed_at,
    DROP COLUMN locked_until,
    DROP COLUMN failed_login_count;
