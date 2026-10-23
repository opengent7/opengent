-- +goose Up
-- 沙箱平台单次运行上限前的计划内重启（M7-5）：控制面周期任务从驱动读取运行中会话的硬上限（E2B Pro / Vercel 24 小时）并
-- 记录在实例上，实例接口据此给出 session_deadline 与 planned_restart_at，不必每次读平台。session_checked_at 是读取时间：
-- 早于 state_changed_at 的记录属于上一次运行（重启、休眠后已换了会话），不再使用。不是租户新表，沿用 agent_instances 的 RLS。
ALTER TABLE agent_instances ADD COLUMN session_deadline timestamptz;
ALTER TABLE agent_instances ADD COLUMN session_checked_at timestamptz;

-- +goose Down
ALTER TABLE agent_instances DROP COLUMN session_checked_at;
ALTER TABLE agent_instances DROP COLUMN session_deadline;
