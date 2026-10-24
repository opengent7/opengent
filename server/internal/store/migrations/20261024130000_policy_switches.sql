-- +goose Up
-- 已确认的默认做法改为管理员开关（产品负责人 2026-10-24）。租户侧的开关在 tenants.security_policy（JSONB，缺省取默认值），
-- 这里只有两处需要独立的列：
-- 1. 重建操作在发起时固定"重建前快照做不出来时能否回退到历史快照"（待确认第 30 项）：租户策略为 auto_restore_latest 或请求带了
--    confirm_snapshot_fallback 时为 true。默认 true，旧版控制面创建的操作保持原有的自动回退。
ALTER TABLE operations ADD COLUMN rebuild_fallback_allowed boolean NOT NULL DEFAULT true;
-- 2. 平台放行的 T3CODE_ 密钥变量名（待确认第 46 项，domain.SecretEnvSettings）；默认不放行。
ALTER TABLE platform_settings ADD COLUMN secret_env jsonb NOT NULL DEFAULT '{}'::jsonb;

-- +goose Down
ALTER TABLE platform_settings DROP COLUMN secret_env;
ALTER TABLE operations DROP COLUMN rebuild_fallback_allowed;
