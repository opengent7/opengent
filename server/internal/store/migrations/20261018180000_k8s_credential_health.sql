-- +goose Up
-- 模式 B 凭据健康检查（M2 B3）：控制面定期重新校验，healthy 为最近一次校验是否通过。不健康的集群不再调度新实例、停止调和，
-- 目标显示 NotReady；只有把 healthy 翻转的那次更新会通知租户管理员（多个控制面副本不重复通知）。
ALTER TABLE target_k8s_credentials ADD COLUMN healthy boolean NOT NULL DEFAULT false;
UPDATE target_k8s_credentials
SET healthy = coalesce((check_result->>'reachable')::boolean, false)
    AND coalesce(jsonb_array_length(check_result->'missing'), 0) = 0
    AND coalesce(check_result->>'error', '') = '';

-- +goose Down
ALTER TABLE target_k8s_credentials DROP COLUMN healthy;
