-- +goose Up
-- 热路径查询、清扫任务与缺失外键增量索引（10WH Round 2 PR-8，全量仅增不改）。
-- 1. PlatformImageBuildSummary：配合 custom_image_builds_in_progress 消除 custom_image_builds 全表扫描。
CREATE INDEX IF NOT EXISTS custom_image_builds_failed_finished
    ON custom_image_builds (finished_at)
    WHERE status IN ('failed', 'rejected');

-- 2. agent_instances 舰队清扫任务与配额/平台概览覆盖索引 + runtime_verifications 反连接索引。
CREATE INDEX IF NOT EXISTS agent_instances_deleting_state_changed
    ON agent_instances (state_changed_at, id)
    WHERE state = 'deleting';

CREATE INDEX IF NOT EXISTS agent_instances_archived_expiry
    ON agent_instances (archive_expires_at, id)
    WHERE state = 'archived' AND archive_expires_at IS NOT NULL;

CREATE INDEX IF NOT EXISTS agent_instances_purged_archive_snapshot
    ON agent_instances (id)
    WHERE state = 'purged' AND archive_snapshot_id IS NOT NULL;

CREATE INDEX IF NOT EXISTS agent_instances_idle_candidates
    ON agent_instances (state_changed_at, id)
    WHERE state = 'running' AND data_class = 'durable';

CREATE INDEX IF NOT EXISTS agent_instances_when_idle_image
    ON agent_instances (id)
    WHERE state = 'running'
      AND pending_image IS NOT NULL
      AND (pending_image ->> 'when_idle')::boolean IS TRUE;

CREATE INDEX IF NOT EXISTS agent_instances_tenant_active_usage
    ON agent_instances (tenant_id, state)
    INCLUDE (id, project_id, owner_id, cpu_millis, memory_bytes, disk_bytes)
    WHERE state <> 'purged';

CREATE INDEX IF NOT EXISTS runtime_verifications_tenant_instance
    ON runtime_verifications (tenant_id, instance_id)
    WHERE instance_id IS NOT NULL;

-- 3. 审计日志按 action / result 过滤的键集分页索引。
CREATE INDEX IF NOT EXISTS audit_logs_tenant_action_created
    ON audit_logs (tenant_id, action, created_at DESC, id DESC);

CREATE INDEX IF NOT EXISTS audit_logs_tenant_result_created
    ON audit_logs (tenant_id, result, created_at DESC, id DESC);

-- 4. 未读站内通知计数与分页（按 user_id 跨租户聚合，与 notifications.sql 一致）。
CREATE INDEX IF NOT EXISTS notifications_user_unread_created
    ON notifications (user_id, created_at DESC, id DESC)
    WHERE read_at IS NULL;

-- 5. 最新可用快照与定时快照保留裁剪。
CREATE INDEX IF NOT EXISTS snapshots_tenant_instance_available_completed
    ON snapshots (tenant_id, instance_id, completed_at DESC, id DESC)
    INCLUDE (format_version, type)
    WHERE status = 'available';

-- 6. 活跃未吊销会话认证热路径（每次 HTTP 请求）与活跃会话列表。
CREATE INDEX IF NOT EXISTS auth_sessions_active_family_user
    ON auth_sessions (family_id, user_id, expires_at)
    WHERE revoked_at IS NULL;

CREATE INDEX IF NOT EXISTS auth_sessions_active_user_created
    ON auth_sessions (user_id, created_at DESC)
    INCLUDE (expires_at)
    WHERE revoked_at IS NULL;

-- 7. 键集分页排序与跨租户平台概览索引。
CREATE INDEX IF NOT EXISTS memberships_tenant_created_user
    ON memberships (tenant_id, created_at, user_id);

CREATE INDEX IF NOT EXISTS projects_tenant_created_id
    ON projects (tenant_id, created_at, id)
    INCLUDE (status);

CREATE INDEX IF NOT EXISTS project_members_tenant_project_created_user
    ON project_members (tenant_id, project_id, created_at, user_id);

CREATE INDEX IF NOT EXISTS users_human_created_id
    ON users (created_at, id)
    INCLUDE (status)
    WHERE kind = 'human';

CREATE INDEX IF NOT EXISTS tenants_non_system_created_id
    ON tenants (created_at, id)
    INCLUDE (status)
    WHERE NOT system;

CREATE INDEX IF NOT EXISTS operations_platform_wake_daily
    ON operations (finished_at)
    INCLUDE (tenant_id, created_at, status, error_code)
    WHERE type = 'wake' AND status IN ('succeeded', 'failed');

-- 8. 清扫任务、幂等记录及缺失外键索引。
CREATE INDEX IF NOT EXISTS break_glass_grants_active_expires
    ON break_glass_grants (expires_at)
    WHERE status = 'active';

CREATE INDEX IF NOT EXISTS break_glass_grants_pending_deadline
    ON break_glass_grants (approval_deadline)
    WHERE status = 'pending';

CREATE INDEX IF NOT EXISTS mcp_proxy_requests_occurred_at
    ON mcp_proxy_requests (occurred_at);

CREATE INDEX IF NOT EXISTS alert_deliveries_created_at
    ON alert_deliveries (created_at);

CREATE INDEX IF NOT EXISTS http_idempotency_records_tenant_user_expires
    ON http_idempotency_records (tenant_id, user_id, expires_at);

CREATE INDEX IF NOT EXISTS eval_trials_target_tenant
    ON eval_trials (target_id, tenant_id);

CREATE INDEX IF NOT EXISTS target_pool_grants_target_id
    ON target_pool_grants (target_id);

CREATE INDEX IF NOT EXISTS target_project_assignments_project_id
    ON target_project_assignments (project_id);

CREATE INDEX IF NOT EXISTS capability_drain_holders_instance_id
    ON capability_drain_holders (instance_id);

-- +goose Down
DROP INDEX IF EXISTS capability_drain_holders_instance_id;
DROP INDEX IF EXISTS target_project_assignments_project_id;
DROP INDEX IF EXISTS target_pool_grants_target_id;
DROP INDEX IF EXISTS eval_trials_target_tenant;
DROP INDEX IF EXISTS http_idempotency_records_tenant_user_expires;
DROP INDEX IF EXISTS alert_deliveries_created_at;
DROP INDEX IF EXISTS mcp_proxy_requests_occurred_at;
DROP INDEX IF EXISTS break_glass_grants_pending_deadline;
DROP INDEX IF EXISTS break_glass_grants_active_expires;
DROP INDEX IF EXISTS operations_platform_wake_daily;
DROP INDEX IF EXISTS tenants_non_system_created_id;
DROP INDEX IF EXISTS users_human_created_id;
DROP INDEX IF EXISTS project_members_tenant_project_created_user;
DROP INDEX IF EXISTS projects_tenant_created_id;
DROP INDEX IF EXISTS memberships_tenant_created_user;
DROP INDEX IF EXISTS auth_sessions_active_user_created;
DROP INDEX IF EXISTS auth_sessions_active_family_user;
DROP INDEX IF EXISTS snapshots_tenant_instance_available_completed;
DROP INDEX IF EXISTS notifications_user_unread_created;
DROP INDEX IF EXISTS audit_logs_tenant_result_created;
DROP INDEX IF EXISTS audit_logs_tenant_action_created;
DROP INDEX IF EXISTS runtime_verifications_tenant_instance;
DROP INDEX IF EXISTS agent_instances_tenant_active_usage;
DROP INDEX IF EXISTS agent_instances_when_idle_image;
DROP INDEX IF EXISTS agent_instances_idle_candidates;
DROP INDEX IF EXISTS agent_instances_purged_archive_snapshot;
DROP INDEX IF EXISTS agent_instances_archived_expiry;
DROP INDEX IF EXISTS agent_instances_deleting_state_changed;
DROP INDEX IF EXISTS custom_image_builds_failed_finished;
