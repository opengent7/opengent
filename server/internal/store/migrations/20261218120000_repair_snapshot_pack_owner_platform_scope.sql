-- +goose Up
-- 20261019180000_snapshot_pack_owner.sql 误设 app.platform_scope='true'（app_platform_scope() 仅认 'on'），
-- 在 NOSUPERUSER NOBYPASSRLS 表所有者环境下其 UPDATE 受 FORCE RLS 屏蔽而静默不生效，旧转移遗留的分片
-- 仍按前属主计入成员配额。已合并迁移不可改写，此处以正确作用域幂等重放同一修复。
SELECT set_config('app.platform_scope', 'on', true);
UPDATE snapshot_packs p
SET owner_id = i.owner_id, updated_at = now()
FROM agent_instances i
WHERE p.tenant_id = i.tenant_id AND p.instance_id = i.id
  AND p.owner_id <> i.owner_id;

-- +goose Down
-- Data correction is intentionally irreversible: the old owner was incorrect.
SELECT 1;
