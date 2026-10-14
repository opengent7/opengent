-- +goose Up
-- 权限撤销与实例停止可能并发；持久标记保证离线实例在下次启动 T3 前清理旧会话。
ALTER TABLE agent_instances
    ADD COLUMN session_revoke_version bigint NOT NULL DEFAULT 0 CHECK (session_revoke_version >= 0);

-- +goose Down
ALTER TABLE agent_instances DROP COLUMN session_revoke_version;
