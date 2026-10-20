-- +goose Up
-- 定时任务唤醒（M6 J）：休眠前记下实例内 T3 定时任务的最早下次运行时间，平台在到期前唤醒实例，任务由 T3 自己执行。
ALTER TABLE agent_instances ADD COLUMN next_scheduled_run_at timestamptz;
CREATE INDEX agent_instances_scheduled_wake ON agent_instances (next_scheduled_run_at)
    WHERE state = 'hibernated' AND next_scheduled_run_at IS NOT NULL;

-- +goose Down
DROP INDEX agent_instances_scheduled_wake;
ALTER TABLE agent_instances DROP COLUMN next_scheduled_run_at;
