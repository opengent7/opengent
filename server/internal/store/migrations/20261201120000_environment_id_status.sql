-- +goose Up
-- 平台分配的 T3 环境 ID 的采用确认（plan-client-instance-environment §6.2）：实例每次进入 running 时置回 confirming，
-- 并记下本次运行标识（就绪操作的 ID），控制面读取 T3 描述符后只在运行标识未变时写回 applied / outdated。
-- platform_settings.environment_id_rollout 是一次性发布闸门：为 pending 时接口一律返回 confirming、写回丢弃。
-- 向前兼容：新列都有默认值，上一版本按列名读写不受影响。
ALTER TABLE agent_instances
    ADD COLUMN environment_id_status text NOT NULL DEFAULT 'confirming'
        CHECK (environment_id_status IN ('confirming', 'outdated', 'applied')),
    ADD COLUMN environment_id_run_op_id text;
ALTER TABLE platform_settings
    ADD COLUMN environment_id_rollout text NOT NULL DEFAULT 'pending'
        CHECK (environment_id_rollout IN ('pending', 'complete'));

-- +goose Down
ALTER TABLE platform_settings DROP COLUMN environment_id_rollout;
ALTER TABLE agent_instances
    DROP COLUMN environment_id_run_op_id,
    DROP COLUMN environment_id_status;
