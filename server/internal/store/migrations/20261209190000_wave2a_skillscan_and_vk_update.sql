-- +goose Up
-- Wave 2A (D-133):
-- 1. skill_versions 新增静态安全扫描状态与报告（只存规则/路径/行号/固定文案，不含密钥明文）。
-- 2. model_virtual_key_events 扩展 action 约束以记录虚拟 Key 编辑事件（'update'）。
ALTER TABLE skill_versions
    ADD COLUMN scan_status text NOT NULL DEFAULT 'pending' CHECK (scan_status IN ('pending', 'clean', 'warn', 'high')),
    ADD COLUMN scan_report jsonb NOT NULL DEFAULT '{}'::jsonb;

ALTER TABLE model_virtual_key_events
    DROP CONSTRAINT model_virtual_key_events_action_check,
    ADD CONSTRAINT model_virtual_key_events_action_check
        CHECK (action IN ('issue', 'rotate', 'revoke', 'deny', 'update'));

-- +goose Down
SELECT set_config('app.platform_scope', 'on', true);
DELETE FROM model_virtual_key_events WHERE action = 'update';
SELECT set_config('app.platform_scope', '', true);

ALTER TABLE model_virtual_key_events
    DROP CONSTRAINT model_virtual_key_events_action_check,
    ADD CONSTRAINT model_virtual_key_events_action_check
        CHECK (action IN ('issue', 'rotate', 'revoke', 'deny'));

ALTER TABLE skill_versions
    DROP COLUMN scan_report,
    DROP COLUMN scan_status;
