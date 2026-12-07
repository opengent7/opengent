-- +goose Up
-- 远程 MCP Gateway 代理请求元数据审计表（D-126）：
-- 只记录归属（租户、项目、用户、实例、MCP Server）、传输方式、HTTP 方法、终态分类、状态码、耗时与收发字节数；
-- 绝不保存任何请求/响应正文、工具名或参数、提示词、URL 查询串或请求头/密钥明文（D-076）。
CREATE TABLE mcp_proxy_requests (
    id text PRIMARY KEY,
    tenant_id text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    project_id text NOT NULL,
    user_id text NOT NULL,
    instance_id text NOT NULL,
    mcp_server_id text NOT NULL,
    mcp_server_name text NOT NULL DEFAULT '',
    transport text NOT NULL CHECK (transport IN ('streamable_http', 'sse', 'unknown')),
    method text NOT NULL CHECK (method IN ('GET', 'POST', 'DELETE', 'OTHER')),
    status text NOT NULL CHECK (status IN ('ok', 'denied', 'upstream_error', 'failed', 'aborted')),
    error_class text NOT NULL DEFAULT '',
    status_code integer NOT NULL DEFAULT 0,
    latency_ms bigint NOT NULL DEFAULT 0,
    bytes_in bigint NOT NULL DEFAULT 0,
    bytes_out bigint NOT NULL DEFAULT 0,
    occurred_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX mcp_proxy_requests_tenant_time_idx ON mcp_proxy_requests (tenant_id, occurred_at DESC, id DESC);
CREATE INDEX mcp_proxy_requests_server_time_idx ON mcp_proxy_requests (tenant_id, mcp_server_id, occurred_at DESC, id DESC);
CREATE INDEX mcp_proxy_requests_project_time_idx ON mcp_proxy_requests (tenant_id, project_id, occurred_at DESC, id DESC);

ALTER TABLE mcp_proxy_requests ENABLE ROW LEVEL SECURITY;
ALTER TABLE mcp_proxy_requests FORCE ROW LEVEL SECURITY;
CREATE POLICY mcp_proxy_requests_scope ON mcp_proxy_requests USING (app_platform_scope() OR tenant_id = app_tenant_id());
REVOKE UPDATE ON mcp_proxy_requests FROM opengent_app;

-- 密钥值版本号：通过数据库触发器在所有写入方（含滚动升级期间的旧版副本）真正改变 value_enc 时自动递增；
-- 只修改描述、名称或允许项目范围不改变 value_version，避免触发误重启（D-126）。
ALTER TABLE secrets ADD COLUMN value_version bigint NOT NULL DEFAULT 1;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION og_secrets_bump_value_version() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.value_enc IS DISTINCT FROM OLD.value_enc THEN
        NEW.value_version := OLD.value_version + 1;
    ELSE
        NEW.value_version := OLD.value_version;
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER og_secrets_bump_value_version_trg
BEFORE UPDATE ON secrets
FOR EACH ROW EXECUTE FUNCTION og_secrets_bump_value_version();

-- 回滚冻结开关（D-126）：回滚至 N-1 前在 PostgreSQL 中置为 true，
-- 与 LOCK TABLE mcp_servers IN SHARE MODE 配合原子排空并阻断新的 Gateway MCP 创建与直连→Gateway 转换，
-- 同时允许管理员删除存量 Gateway MCP 或将其切回 delivery_mode=direct，彻底消除清零计数与切流之间的 TOCTOU 窗口。
ALTER TABLE platform_settings
    ADD COLUMN mcp_gateway_writes_frozen boolean NOT NULL DEFAULT false;

-- 防止滚动升级期间旧版控制面副本把已保存的 Gateway 代理配置（remote="gateway_v1"）静默覆盖回直连格式，
-- 并在回滚冻结窗口内（platform_settings.mcp_gateway_writes_frozen = true）拒绝新的 Gateway MCP 写入与转换；
-- 仅当新版控制面在事务内显式启用 app.allow_mcp_gateway_downgrade='on'（调用方显式提交 delivery_mode=direct）时放行切回直连（D-126）。
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION og_mcp_servers_guard_gateway_downgrade() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF (NEW.config->'remote' IS NOT DISTINCT FROM to_jsonb('gateway_v1'::text) OR NEW.config ? 'remote_gateway') THEN
        -- 在 platform_settings 默认行上加 FOR SHARE 锁：
        -- 1) READ COMMITTED 下与回滚冻结 UPDATE 严格串行，冻结提交后立刻看到 true；
        -- 2) REPEATABLE READ / SERIALIZABLE 事务若持有冻结前的旧快照，PostgreSQL 在 FOR SHARE 检测到并发更新后
        --    直接以 40001（could not serialize access due to concurrent update）中止，彻底杜绝旧快照绕过回滚冻结（D-126）。
        PERFORM 1 FROM platform_settings WHERE id = 'default' FOR SHARE;
        IF coalesce((SELECT mcp_gateway_writes_frozen FROM platform_settings WHERE id = 'default'), false) THEN
            RAISE EXCEPTION 'gateway-proxied mcp_server writes are frozen for rollback'
                USING ERRCODE = 'check_violation';
        END IF;
    END IF;
    IF TG_OP = 'UPDATE'
       AND OLD.config->'remote' IS NOT DISTINCT FROM to_jsonb('gateway_v1'::text)
       AND NEW.config->'remote' IS DISTINCT FROM to_jsonb('gateway_v1'::text)
       AND coalesce(current_setting('app.allow_mcp_gateway_downgrade', true), '') <> 'on'
    THEN
        RAISE EXCEPTION 'cannot overwrite gateway-proxied mcp_server config without explicit delivery_mode=direct'
            USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER og_mcp_servers_guard_gateway_downgrade_trg
BEFORE INSERT OR UPDATE OF config ON mcp_servers
FOR EACH ROW EXECUTE FUNCTION og_mcp_servers_guard_gateway_downgrade();

-- 运行中实例的能力凭据变更（如从直连 MCP 切换为 Gateway 代理后需清理进程环境中的旧明文凭据）需要重启时记下时间，
-- 空闲时由平台自动重启清理并记录 capability_platform_restarted_at（24 小时至多一次防循环），忙碌时发出 capability_restart_required
-- 实例警告与站内通知；下一次启动类操作完成或热同步不再需要重启时清空 capability_restart_required_at（D-126）。
-- delivered_direct_mcp_run_op_id 将交付快照绑定到具体启动轮次（须与 agent_instances.environment_id_run_op_id 一致）；
-- 升级前已运行（NULL）或回滚后由旧控制面重启（run_op_id 不匹配）的旧版实例视作交付历史未知，触发一次清理重启并重建快照。
-- delivered_direct_mcp_env_keys 记录本次启动已向实例下发过的直连远程 MCP 密钥请求头元数据键（MCP ID + 环境变量名 + secret_id@value_version，不含任何密钥明文）。
-- mcp_gateway_unsupported_servers 与 capability_sync_revision 在同一事务中按 caps.Revision 单调更新，防止乱序成功响应覆盖告警集合或操作重启标记。
ALTER TABLE agent_instances ADD COLUMN capability_restart_required_at timestamptz;
ALTER TABLE agent_instances ADD COLUMN capability_platform_restarted_at timestamptz;
ALTER TABLE agent_instances ADD COLUMN delivered_direct_mcp_run_op_id text;
ALTER TABLE agent_instances ADD COLUMN delivered_direct_mcp_env_keys text[] NOT NULL DEFAULT '{}';
ALTER TABLE agent_instances ADD COLUMN mcp_gateway_unsupported_servers text[] NOT NULL DEFAULT '{}';
ALTER TABLE agent_instances ADD COLUMN capability_sync_revision bigint NOT NULL DEFAULT 0;
-- runtime_run_op_id 绑定实际启动 T3 进程的操作 ID（op_*），不受 environment_id_rollout 重置为 erun_* 影响；
-- 无论是新版还是旧版控制面重启实例推进 environment_id_run_op_id 到新的 op_*，触发器都会同步更新 runtime_run_op_id（D-126）。
ALTER TABLE agent_instances ADD COLUMN runtime_run_op_id text;
-- last_ensure_op_id 仅记录最近一次派发 Ensure（创建或拉起容器/CR）的操作 ID（op_*），
-- 与仅在原容器内重新配置 T3 的快照恢复（OpSnapshot -> phaseConfigure）区分，供 Stop 跨操作围栏精确校验容器代次（D-126）。
ALTER TABLE agent_instances ADD COLUMN last_ensure_op_id text;
-- durable_stop_ack 标记节点是否已升级支持持久化停止确认回执（重放 OperationResult + [stopped_attempt=<op>.<n>] 标签 + 跨操作 Stop 围栏，D-126）。
-- durable_stop_ack_connected_at 记录声明该能力的会话连接时间，使 N-1 控制面重连刷新 connected_at 时由触发器自动复位 durable_stop_ack=false。
ALTER TABLE target_nodes ADD COLUMN durable_stop_ack boolean NOT NULL DEFAULT false;
ALTER TABLE target_nodes ADD COLUMN durable_stop_ack_connected_at timestamptz;
-- agent_instances 开启了 FORCE ROW LEVEL SECURITY：在非超级用户表所有者身份执行迁移时必须先在当前事务开启 platform_scope，
-- 才能回填存量运行实例的 runtime_run_op_id（D-126）。
-- +goose StatementBegin
DO $$
BEGIN
    PERFORM set_config('app.platform_scope', 'on', true);
    UPDATE agent_instances
    SET runtime_run_op_id = environment_id_run_op_id
    WHERE environment_id_run_op_id LIKE 'op_%'
      AND runtime_run_op_id IS NULL;
END;
$$;
-- +goose StatementEnd

-- 区分实际 T3 启动操作（op_*）与环境 ID 发布闸门重置（erun_*）：
-- SetEnvironmentIDRollout("complete") 只把 environment_id_run_op_id 改为 erun_*，不重启 T3，
-- 因此 runtime_run_op_id 与 delivered_direct_mcp_run_op_id 均保持实际启动操作 op_* 不变；
-- 若旧版控制面在混部/回滚期间重启实例（推进 environment_id_run_op_id 到新的 op_* 而未更新 delivered_direct_mcp_run_op_id），
-- 触发器立即把 runtime_run_op_id 推进到新 op_* 并清空 delivered_direct_mcp_run_op_id，确保既可按新 op_* 安全执行一次性清理重启，
-- 又绝不会把旧轮次或未跟踪的 erun_* 响应误认作当前 T3（D-126）。
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION og_agent_instances_sync_runtime_run_op() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.environment_id_run_op_id LIKE 'op_%' THEN
        IF TG_OP = 'INSERT' OR NEW.environment_id_run_op_id IS DISTINCT FROM OLD.environment_id_run_op_id THEN
            NEW.runtime_run_op_id := NEW.environment_id_run_op_id;
            IF TG_OP = 'UPDATE'
               AND NEW.delivered_direct_mcp_run_op_id IS NOT DISTINCT FROM OLD.delivered_direct_mcp_run_op_id
               AND NEW.delivered_direct_mcp_run_op_id IS DISTINCT FROM NEW.environment_id_run_op_id THEN
                NEW.delivered_direct_mcp_run_op_id := NULL;
            END IF;
        END IF;
    ELSIF NEW.runtime_run_op_id IS NULL AND NEW.delivered_direct_mcp_run_op_id LIKE 'op_%' THEN
        NEW.runtime_run_op_id := NEW.delivered_direct_mcp_run_op_id;
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER og_agent_instances_sync_runtime_run_op_trg
BEFORE INSERT OR UPDATE OF environment_id_run_op_id, delivered_direct_mcp_run_op_id ON agent_instances
FOR EACH ROW EXECUTE FUNCTION og_agent_instances_sync_runtime_run_op();

-- 无论由新版还是滚动升级期间的 N-1 旧版控制面执行 BeginOperationCommand / AdvanceOperationAwaitAttempt 派发节点指令，
-- 触发器均在同事务内触碰 agent_instances（由基线 agent_instances_bump_revision 严格单调递增不依赖墙钟、跨迁移回滚存续的 revision 作为围栏序号），
-- 并在进入 await_ensure / await_snapshot_ensure 时同步推进 last_ensure_op_id（D-126）。
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION og_operations_sync_last_ensure_op() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.phase IN (
           'await_ensure',
           'await_snapshot_ensure',
           'await_stop',
           'await_stop_with_pending_session_revoke',
           'await_delete',
           'await_rebuild_delete',
           'await_rebuild_keep_delete',
           'await_reclaim_delete'
       )
       AND (TG_OP = 'INSERT'
            OR OLD.phase IS DISTINCT FROM NEW.phase
            OR OLD.attempts IS DISTINCT FROM NEW.attempts) THEN
        UPDATE agent_instances
        SET last_ensure_op_id = CASE
                WHEN NEW.phase IN ('await_ensure', 'await_snapshot_ensure') THEN NEW.id
                ELSE last_ensure_op_id
            END
        WHERE tenant_id = NEW.tenant_id
          AND id = NEW.instance_id;
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER og_operations_sync_last_ensure_op_trg
AFTER INSERT OR UPDATE OF phase, attempts ON operations
FOR EACH ROW EXECUTE FUNCTION og_operations_sync_last_ensure_op();

-- 数据库层强制同一次操作尝试（同一 attempts / phase / status）的 node_result 一次性写入（D-126）：
-- 即使滚动升级期间 N-1 副本执行不含 WHERE o.node_result = '' 的旧版 RecordOperationNodeResult SQL，
-- 触发器也会静默跳过覆写（返回 NULL，表现为 0 行受影响），防止后续重放覆盖已写入的 STALE_STOP 或成功回执。
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION og_operations_guard_node_result_overwrite() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.node_result <> ''
       AND NEW.node_result <> ''
       AND NEW.attempts = OLD.attempts
       AND NEW.phase = OLD.phase
       AND NEW.status = OLD.status
    THEN
        RETURN NULL;
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER og_operations_guard_node_result_overwrite_trg
BEFORE UPDATE OF node_result, node_error ON operations
FOR EACH ROW EXECUTE FUNCTION og_operations_guard_node_result_overwrite();

-- 防御滚动降级期间 N-1 控制面执行旧版 UpdateNodeOnConnect 重连旧节点（更新了 connected_at 但不写 durable_stop_ack_connected_at）：
-- 自动将 durable_stop_ack 复位为 false，并在节点断开（connected_at 置空）时同步清除，绝不沿用上一代升级会话的 true（D-126）。
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION og_target_nodes_sync_durable_stop_ack() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'UPDATE' THEN
        IF OLD.connected_at IS NOT NULL AND NEW.connected_at IS NULL THEN
            NEW.durable_stop_ack := false;
            NEW.durable_stop_ack_connected_at := NULL;
        ELSIF NEW.connected_at IS NOT NULL
              AND NEW.connected_at IS DISTINCT FROM OLD.connected_at
              AND NEW.durable_stop_ack_connected_at IS DISTINCT FROM NEW.connected_at THEN
            NEW.durable_stop_ack := false;
            NEW.durable_stop_ack_connected_at := NULL;
        END IF;
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER og_target_nodes_sync_durable_stop_ack_trg
BEFORE UPDATE OF connected_at, durable_stop_ack, durable_stop_ack_connected_at ON target_nodes
FOR EACH ROW EXECUTE FUNCTION og_target_nodes_sync_durable_stop_ack();

-- 能力变更条件排空的预写持有者记录（D-126）：
-- 在向 Runtime 发出 POST /v1/drain?holder=... 前落库记录 (holder, run_op_id)，提交 OpRestart 时在同一事务中删除；
-- 决定放弃重启或提交结果未知时标记 release_requested_at（并保留 restart_op_id），仅在确认释放、确认重启提交或实例离开原启动轮次后删除。
-- 即使首次 DELETE /v1/drain 返回 503 且 River 补偿入队也同时失败，后续能力同步与周期对账也会扫描并重试释放原 holder，绝不泄漏门闸。
CREATE TABLE capability_drain_holders (
    holder text PRIMARY KEY,
    tenant_id text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    instance_id text NOT NULL REFERENCES agent_instances (id) ON DELETE CASCADE,
    run_op_id text NOT NULL,
    restart_op_id text NOT NULL DEFAULT '',
    release_token text NOT NULL DEFAULT '',
    unacked_stop_attempt integer NOT NULL DEFAULT 0,
    release_requested_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX capability_drain_holders_instance_idx ON capability_drain_holders (tenant_id, instance_id, created_at);

ALTER TABLE capability_drain_holders ENABLE ROW LEVEL SECURITY;
ALTER TABLE capability_drain_holders FORCE ROW LEVEL SECURITY;
CREATE POLICY capability_drain_holders_scope ON capability_drain_holders USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- +goose Down
-- +goose StatementBegin
DO $$
DECLARE
    gateway_count bigint;
    holder_count bigint;
BEGIN
    PERFORM set_config('app.platform_scope', 'on', true);
    LOCK TABLE mcp_servers IN SHARE MODE;
    SELECT count(*) INTO gateway_count
    FROM mcp_servers
    WHERE config->'remote' IS NOT DISTINCT FROM to_jsonb('gateway_v1'::text)
       OR config ? 'remote_gateway';
    IF gateway_count > 0 THEN
        RAISE EXCEPTION 'cannot roll back migration 20261206120000_mcp_proxy_requests while % gateway-proxied mcp_servers row(s) exist; delete them or explicitly switch delivery_mode=direct in the newer control plane first', gateway_count
            USING ERRCODE = 'check_violation';
    END IF;
    LOCK TABLE capability_drain_holders IN SHARE MODE;
    SELECT count(*) INTO holder_count
    FROM capability_drain_holders;
    IF holder_count > 0 THEN
        RAISE EXCEPTION 'cannot roll back migration 20261206120000_mcp_proxy_requests while % capability_drain_holders recovery record(s) still exist; wait for drain-holder release or clear them before rolling back', holder_count
            USING ERRCODE = 'check_violation';
    END IF;
END;
$$;
-- +goose StatementEnd

DROP TABLE capability_drain_holders;
DROP TRIGGER IF EXISTS og_target_nodes_sync_durable_stop_ack_trg ON target_nodes;
DROP FUNCTION IF EXISTS og_target_nodes_sync_durable_stop_ack();
ALTER TABLE target_nodes DROP COLUMN durable_stop_ack_connected_at;
ALTER TABLE target_nodes DROP COLUMN durable_stop_ack;
DROP TRIGGER IF EXISTS og_operations_guard_node_result_overwrite_trg ON operations;
DROP FUNCTION IF EXISTS og_operations_guard_node_result_overwrite();
DROP TRIGGER IF EXISTS og_operations_sync_last_ensure_op_trg ON operations;
DROP FUNCTION IF EXISTS og_operations_sync_last_ensure_op();
DROP TRIGGER IF EXISTS og_agent_instances_sync_runtime_run_op_trg ON agent_instances;
DROP FUNCTION IF EXISTS og_agent_instances_sync_runtime_run_op();
ALTER TABLE agent_instances DROP COLUMN last_ensure_op_id;
ALTER TABLE agent_instances DROP COLUMN runtime_run_op_id;
ALTER TABLE agent_instances DROP COLUMN capability_sync_revision;
ALTER TABLE agent_instances DROP COLUMN mcp_gateway_unsupported_servers;
ALTER TABLE agent_instances DROP COLUMN delivered_direct_mcp_env_keys;
ALTER TABLE agent_instances DROP COLUMN delivered_direct_mcp_run_op_id;
ALTER TABLE agent_instances DROP COLUMN capability_platform_restarted_at;
ALTER TABLE agent_instances DROP COLUMN capability_restart_required_at;
DROP TRIGGER IF EXISTS og_mcp_servers_guard_gateway_downgrade_trg ON mcp_servers;
DROP FUNCTION IF EXISTS og_mcp_servers_guard_gateway_downgrade();
ALTER TABLE platform_settings DROP COLUMN IF EXISTS mcp_gateway_writes_frozen;
DROP TRIGGER IF EXISTS og_secrets_bump_value_version_trg ON secrets;
DROP FUNCTION IF EXISTS og_secrets_bump_value_version();
ALTER TABLE secrets DROP COLUMN value_version;
DROP TABLE mcp_proxy_requests;
