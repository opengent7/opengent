-- +goose Up
-- 生命周期阶段内重试计数、最大已下发序号、worker 协议版本、撤回原因、调度已占容量与环境 ID / 实例转移事件同步。
-- 向前兼容：attempts 继续作为跨版本通用的命令序号（<op>.<attempts>），所有新列均带默认值，保留原有函数签名供上一版本副本读写。
ALTER TABLE operations
    ADD COLUMN phase_attempts integer NOT NULL DEFAULT 0,
    ADD COLUMN max_dispatched_attempt integer NOT NULL DEFAULT 0,
    ADD COLUMN ensure_dispatched boolean NOT NULL DEFAULT false,
    ADD COLUMN worker_version smallint NOT NULL DEFAULT 1,
    ADD COLUMN withdraw_reason text NOT NULL DEFAULT '',
    ADD COLUMN withdraw_message text NOT NULL DEFAULT '';

-- 无论上一版本副本在 restart / HOST_FIREWALL_UNHEALTHY 路径上如何把 attempts 重置为 0，
-- 数据库触发器始终保留该操作已下发过的最大命令序号，并独立锁存是否实际下发过 Ensure（与高水位解耦，保证首次重试建卷判定准确）。
-- +goose StatementBegin
CREATE FUNCTION og_operations_track_max_attempt() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    dispatched_now boolean;
BEGIN
    dispatched_now := NEW.phase IN ('await_ensure', 'await_snapshot_ensure', 'restore', 'await_restore')
        OR (NEW.phase IN ('revoke_sessions_before_configure', 'configure', 'await_ready') AND NEW.type NOT IN ('snapshot', 'reclaim'))
        OR (NEW.status = 'succeeded'
            AND (
                NEW.type IN ('create', 'retry', 'rebuild', 'restore')
                OR (NEW.type IN ('start', 'wake') AND NEW.phase NOT IN ('', 'schedule'))
                OR (NEW.type = 'restart' AND NEW.phase = 'await_ready')
            ));
    IF TG_OP = 'INSERT' THEN
        NEW.max_dispatched_attempt := GREATEST(NEW.max_dispatched_attempt, NEW.attempts);
        NEW.ensure_dispatched := NEW.ensure_dispatched OR dispatched_now;
    ELSE
        NEW.max_dispatched_attempt := GREATEST(OLD.max_dispatched_attempt, NEW.max_dispatched_attempt, NEW.attempts);
        NEW.ensure_dispatched := OLD.ensure_dispatched OR NEW.ensure_dispatched OR dispatched_now;
    END IF;
    RETURN NEW;
END
$$;
-- +goose StatementEnd

CREATE TRIGGER operations_track_max_attempt BEFORE INSERT OR UPDATE ON operations
    FOR EACH ROW EXECUTE FUNCTION og_operations_track_max_attempt();

-- 在事务内显式开启 app.platform_scope 执行跨租户回填（兼容 NOSUPERUSER NOBYPASSRLS 表所有者执行迁移）。
-- +goose StatementBegin
DO $$
DECLARE
    prev text := coalesce(current_setting('app.platform_scope', true), '');
BEGIN
    PERFORM set_config('app.platform_scope', 'on', true);

    -- 迁移前已开始执行的未完成操作将 max_dispatched_attempt 抬升至 >= 100000（保留当前 attempts 供已在途 await_* 回报匹配），
    -- 防止后续复用旧命令号；是否曾实际下发过 Ensure 由独立的 ensure_dispatched 记录，使仍在 schedule/未下发的 create 失败后首次 :retry 保留 AllowCreateData=true。
    UPDATE operations
    SET max_dispatched_attempt = CASE
            WHEN status IN ('pending', 'running') AND (phase <> '' OR started_at IS NOT NULL OR attempts > 0)
                THEN GREATEST(attempts, 100000)
            ELSE attempts
        END,
        phase_attempts = CASE
            WHEN status IN ('pending', 'running') THEN attempts
            ELSE phase_attempts
        END
    WHERE attempts > 0
       OR (status IN ('pending', 'running') AND (phase <> '' OR started_at IS NOT NULL));

    UPDATE operations o
    SET ensure_dispatched = true
    WHERE o.phase IN ('await_ensure', 'await_snapshot_ensure', 'restore', 'await_restore')
       OR (o.phase IN ('revoke_sessions_before_configure', 'configure', 'await_ready') AND o.type NOT IN ('snapshot', 'reclaim'))
       OR (o.phase IN ('ensure', 'snapshot_ensure') AND o.attempts > 0)
       OR (o.status = 'succeeded'
           AND (
               o.type IN ('create', 'retry', 'rebuild', 'restore')
               OR (o.type IN ('start', 'wake') AND o.phase NOT IN ('', 'schedule'))
               OR (o.type = 'restart' AND o.phase = 'await_ready')
           ))
       OR (o.type IN ('create', 'retry', 'start', 'wake', 'restore', 'rebuild')
           AND o.phase IN (
               'stop', 'await_stop',
               'revoke_sessions_before_stop',
               'stop_with_pending_session_revoke', 'await_stop_with_pending_session_revoke'
           )
           AND (o.type IN ('restore', 'rebuild') OR o.cancel_requested_at IS NOT NULL))
       OR (o.type IN ('snapshot', 'reclaim', 'rebuild')
           AND o.resume_state NOT IN ('', 'running', 'unavailable')
           AND (
               o.phase IN ('snapshot_upload', 'await_snapshot')
               OR (
                   o.phase IN (
                       'stop', 'await_stop',
                       'revoke_sessions_before_stop',
                       'stop_with_pending_session_revoke', 'await_stop_with_pending_session_revoke'
                   )
                   AND o.error_message NOT IN (
                       'the node holding this instance has been removed',
                       'NODE_UNAVAILABLE: the node is not connected'
                   )
                   AND NOT EXISTS (
                       SELECT 1 FROM snapshots s
                       WHERE s.tenant_id = o.tenant_id AND s.id = o.snapshot_id
                         AND s.status = 'failed'
                         AND s.error IN (
                             'the node holding this instance has been removed',
                             'NODE_UNAVAILABLE: the node is not connected'
                         )
                   )
               )
               OR (o.phase = 'snapshot_resume' AND o.attempts > 0)
               OR (o.type = 'snapshot' AND o.status = 'succeeded')
               OR (o.type = 'reclaim' AND o.status = 'succeeded' AND o.snapshot_id IS NOT NULL)
               OR (
                   o.error_code = 'SNAPSHOT_FAILED'
                   AND o.error_message <> ''
                   AND o.error_message NOT IN (
                       'the node holding this instance has been removed',
                       'NODE_UNAVAILABLE: the node is not connected',
                       'the reclaim did not complete'
                   )
               )
               OR EXISTS (
                   SELECT 1 FROM snapshots s
                   WHERE s.tenant_id = o.tenant_id
                     AND (s.id = o.snapshot_id OR s.operation_id = o.id)
                     AND (
                         s.status IN ('uploading', 'available')
                         OR s.wrapped_key IS NOT NULL
                         OR s.format_version = 2
                         OR (
                             o.type = 'rebuild'
                             AND o.snapshot_id IS NULL
                             AND o.restore_snapshot_id IS NOT NULL
                             AND s.operation_id = o.id
                             AND s.status = 'failed'
                             AND s.error <> ''
                             AND s.error NOT IN (
                                 'the node holding this instance has been removed',
                                 'NODE_UNAVAILABLE: the node is not connected'
                             )
                         )
                         OR (
                             o.type IN ('snapshot', 'reclaim')
                             AND s.id = o.snapshot_id
                             AND (
                                 (
                                     s.status = 'failed'
                                     AND s.error <> ''
                                     AND s.error NOT IN (
                                         'the node holding this instance has been removed',
                                         'NODE_UNAVAILABLE: the node is not connected'
                                     )
                                 )
                                 OR (
                                     o.phase = 'snapshot_resume'
                                     AND s.error NOT IN (
                                         'the node holding this instance has been removed',
                                         'NODE_UNAVAILABLE: the node is not connected'
                                     )
                                     AND EXISTS (
                                         SELECT 1 FROM agent_instances i
                                         WHERE i.tenant_id = o.tenant_id AND i.id = o.instance_id AND i.node_id IS NOT NULL
                                     )
                                 )
                             )
                         )
                     )
               )
           ));

    UPDATE operations o
    SET withdraw_reason = 'cancel'
    FROM agent_instances i
    WHERE o.instance_id = i.id AND o.tenant_id = i.tenant_id
      AND o.status IN ('pending', 'running')
      AND o.type IN ('create', 'retry', 'start', 'wake')
      AND o.cancel_requested_at IS NOT NULL
      AND o.phase IN (
          'stop', 'await_stop',
          'revoke_sessions_before_stop',
          'stop_with_pending_session_revoke', 'await_stop_with_pending_session_revoke'
      )
      AND i.desired_state = 'running';

    PERFORM set_config('app.platform_scope', prev, true);
END
$$;
-- +goose StatementEnd

ALTER TABLE platform_settings
    ADD COLUMN environment_id_resync_seq bigint NOT NULL DEFAULT 0;

ALTER TABLE instance_events
    ADD COLUMN previous_owner_id text;

ALTER TABLE agent_instances
    ADD COLUMN revision bigint NOT NULL DEFAULT 1;

-- 同一实例每次持久写入递增 revision，并在交错事务使用事务起始时间 now() 导致 updated_at 不增反退时推进到当前墙钟或上一提交值之后，
-- 为 REST 响应与 SSE 事件提供严格单调的新旧判断依据。
-- +goose StatementBegin
CREATE FUNCTION og_instance_bump_revision() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.revision := OLD.revision + 1;
    IF NEW.updated_at = now() AND NEW.updated_at <= OLD.updated_at THEN
        NEW.updated_at := GREATEST(clock_timestamp(), OLD.updated_at + interval '1 microsecond');
    END IF;
    RETURN NEW;
END
$$;
-- +goose StatementEnd

CREATE TRIGGER agent_instances_bump_revision BEFORE UPDATE ON agent_instances
    FOR EACH ROW EXECUTE FUNCTION og_instance_bump_revision();

-- app_pool_node_claimed：资源池节点上已取得节点容量的实例之和（只排除仍在启动前 schedule 阶段争取容量的创建/重试/启动/唤醒操作，
-- 正在运行并提交了 restart / stop / snapshot 等操作的实例仍持有节点容量，不排除）。
-- 保留 app_pool_node_allocated 不变，供滚动升级期间上一版本副本继续使用。
-- +goose StatementBegin
CREATE FUNCTION app_pool_node_claimed(node text, running_states text[], OUT cpu_millis bigint, OUT memory_bytes bigint)
LANGUAGE plpgsql VOLATILE AS $$
DECLARE
    prev text := coalesce(current_setting('app.platform_scope', true), '');
BEGIN
    PERFORM set_config('app.platform_scope', 'on', true);
    SELECT coalesce(sum(i.cpu_millis), 0)::bigint, coalesce(sum(i.memory_bytes), 0)::bigint INTO cpu_millis, memory_bytes
    FROM agent_instances i JOIN target_nodes n ON n.id = i.node_id
    WHERE i.node_id = node AND n.tenant_id = app_pool_tenant() AND i.state = ANY(running_states)
      AND NOT EXISTS (
          SELECT 1 FROM operations o
          WHERE o.tenant_id = i.tenant_id AND o.instance_id = i.id
            AND o.status IN ('pending', 'running')
            AND o.type IN ('create', 'retry', 'start', 'wake')
            AND o.phase IN ('', 'schedule')
      );
    PERFORM set_config('app.platform_scope', prev, true);
END
$$;
-- +goose StatementEnd

-- og_emit_event：对 instance.warning 先以 FOR NO KEY UPDATE 锁定实例行并读取当前所有者，再持租户事件锁。
-- 全库统一锁顺序为 platform_settings -> agent_instances (FOR NO KEY UPDATE / FOR UPDATE) -> events:tenant -> operations：
-- 即使滚动升级期间 N-1 副本先发警告再 UPDATE agent_instances，也已持有 FOR NO KEY UPDATE，既不会锁升级死锁，也不会与并发重命名/转移形成锁环，
-- 同时避免把警告路由给转移前的旧所有者。
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION og_emit_event(p_tenant text, p_project text, p_instance text, p_owner text, p_type text, p_data jsonb)
RETURNS void LANGUAGE plpgsql AS $$
DECLARE
    s bigint;
    resolved_owner text := p_owner;
    locked_owner text;
BEGIN
    IF p_type = 'instance.warning' THEN
        SELECT owner_id INTO locked_owner
        FROM agent_instances
        WHERE tenant_id = p_tenant AND id = p_instance
        FOR NO KEY UPDATE;
        IF FOUND THEN
            resolved_owner := locked_owner;
        END IF;
    END IF;
    PERFORM pg_advisory_xact_lock(hashtext('opengent.events:' || p_tenant));
    INSERT INTO instance_events (tenant_id, project_id, instance_id, owner_id, type, data)
    VALUES (p_tenant, p_project, p_instance, resolved_owner, p_type, p_data)
    RETURNING seq INTO s;
    -- NOTIFY 的负载上限约 8000 字节；data 中的长文本已截断。
    PERFORM pg_notify('og_events', jsonb_build_object(
        'seq', s, 'tenant_id', p_tenant, 'project_id', p_project, 'instance_id', p_instance, 'owner_id', resolved_owner,
        'type', p_type, 'data', p_data)::text);
END
$$;
-- +goose StatementEnd

-- og_emit_instance_event：与 og_emit_event 持同一锁顺序写入 instance_events，并在实例所有权转移时记录原所有者与发送定向目录失效通知。
-- +goose StatementBegin
CREATE FUNCTION og_emit_instance_event(p_tenant text, p_project text, p_instance text, p_owner text, p_previous_owner text, p_type text, p_data jsonb)
RETURNS void LANGUAGE plpgsql AS $$
DECLARE
    s bigint;
    resolved_owner text := p_owner;
    locked_owner text;
BEGIN
    IF p_type = 'instance.warning' THEN
        SELECT owner_id INTO locked_owner
        FROM agent_instances
        WHERE tenant_id = p_tenant AND id = p_instance
        FOR NO KEY UPDATE;
        IF FOUND THEN
            resolved_owner := locked_owner;
        END IF;
    END IF;
    PERFORM pg_advisory_xact_lock(hashtext('opengent.events:' || p_tenant));
    INSERT INTO instance_events (tenant_id, project_id, instance_id, owner_id, previous_owner_id, type, data)
    VALUES (p_tenant, p_project, p_instance, resolved_owner, p_previous_owner, p_type, p_data)
    RETURNING seq INTO s;
    PERFORM pg_notify('og_events', jsonb_build_object(
        'seq', s, 'tenant_id', p_tenant, 'project_id', p_project, 'instance_id', p_instance, 'owner_id', resolved_owner,
        'type', p_type, 'data', p_data)::text);
    IF p_previous_owner IS NOT NULL AND p_previous_owner IS DISTINCT FROM resolved_owner THEN
        PERFORM pg_notify('og_events', jsonb_build_object(
            'type', 'directory.resync', 'tenant_id', p_tenant, 'project_id', p_project,
            'instance_id', p_instance, 'owner_id', resolved_owner, 'user_id', p_previous_owner)::text);
    END IF;
END
$$;
-- +goose StatementEnd

-- 环境 ID 采用状态变化与所有权转移也写入 instance.updated；发布闸门非 complete 时一律输出 confirming / pending=true；
-- 发布命令批量重置时通过事务级 app.suppress_environment_events 抑制逐行事件，统一以 environment.resync 通知客户端重新拉取。
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION og_instance_changed() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    env_status text;
    prev_owner text;
BEGIN
    IF current_setting('app.suppress_environment_events', true) = 'on' THEN
        RETURN NEW;
    END IF;
    IF TG_OP = 'UPDATE'
       AND NEW.state IS NOT DISTINCT FROM OLD.state
       AND NEW.desired_state IS NOT DISTINCT FROM OLD.desired_state
       AND NEW.status_reason IS NOT DISTINCT FROM OLD.status_reason
       AND NEW.name IS NOT DISTINCT FROM OLD.name
       AND NEW.owner_id IS NOT DISTINCT FROM OLD.owner_id
       AND NEW.node_id IS NOT DISTINCT FROM OLD.node_id
       AND NEW.pinned IS NOT DISTINCT FROM OLD.pinned
       AND NEW.keep_awake_until IS NOT DISTINCT FROM OLD.keep_awake_until
       AND NEW.delete_after IS NOT DISTINCT FROM OLD.delete_after
       AND NEW.environment_id_status IS NOT DISTINCT FROM OLD.environment_id_status THEN
        RETURN NEW;
    END IF;
    env_status := CASE
        WHEN (SELECT environment_id_rollout FROM platform_settings WHERE id = 'default') = 'complete'
        THEN NEW.environment_id_status
        ELSE 'confirming'
    END;
    prev_owner := CASE
        WHEN TG_OP = 'UPDATE' AND NEW.owner_id IS DISTINCT FROM OLD.owner_id THEN OLD.owner_id
    END;
    -- 可空字段（node_id、keep_awake_until、delete_after）清除时保留显式 JSON null，使展开合并（{...prev, ...data}）的客户端能清除旧值。
    PERFORM og_emit_instance_event(NEW.tenant_id, NEW.project_id, NEW.id, NEW.owner_id, prev_owner, 'instance.updated', jsonb_build_object(
        'id', NEW.id, 'project_id', NEW.project_id, 'owner_id', NEW.owner_id, 'name', NEW.name,
        'state', NEW.state, 'desired_state', NEW.desired_state, 'node_id', NEW.node_id,
        'status_reason', NEW.status_reason, 'status_message', left(NEW.status_message, 500),
        'pinned', NEW.pinned, 'keep_awake_until', og_rfc3339(NEW.keep_awake_until),
        'delete_after', CASE WHEN NEW.state = 'delete_pending' THEN og_rfc3339(NEW.delete_after) END,
        'environment_id_status', env_status, 'environment_id_pending', (env_status <> 'applied'),
        'revision', NEW.revision, 'updated_at', og_rfc3339(NEW.updated_at)));
    RETURN NEW;
END
$$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION og_instance_changed() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'UPDATE'
       AND NEW.state IS NOT DISTINCT FROM OLD.state
       AND NEW.desired_state IS NOT DISTINCT FROM OLD.desired_state
       AND NEW.status_reason IS NOT DISTINCT FROM OLD.status_reason
       AND NEW.name IS NOT DISTINCT FROM OLD.name
       AND NEW.node_id IS NOT DISTINCT FROM OLD.node_id
       AND NEW.pinned IS NOT DISTINCT FROM OLD.pinned
       AND NEW.keep_awake_until IS NOT DISTINCT FROM OLD.keep_awake_until
       AND NEW.delete_after IS NOT DISTINCT FROM OLD.delete_after THEN
        RETURN NEW;
    END IF;
    PERFORM og_emit_event(NEW.tenant_id, NEW.project_id, NEW.id, NEW.owner_id, 'instance.updated', jsonb_strip_nulls(jsonb_build_object(
        'id', NEW.id, 'project_id', NEW.project_id, 'owner_id', NEW.owner_id, 'name', NEW.name,
        'state', NEW.state, 'desired_state', NEW.desired_state, 'node_id', NEW.node_id,
        'status_reason', NEW.status_reason, 'status_message', left(NEW.status_message, 500),
        'pinned', NEW.pinned, 'keep_awake_until', og_rfc3339(NEW.keep_awake_until),
        'delete_after', CASE WHEN NEW.state = 'delete_pending' THEN og_rfc3339(NEW.delete_after) END,
        'updated_at', og_rfc3339(NEW.updated_at))));
    RETURN NEW;
END
$$;
-- +goose StatementEnd

DROP FUNCTION IF EXISTS og_emit_instance_event(text, text, text, text, text, text, jsonb);

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION og_emit_event(p_tenant text, p_project text, p_instance text, p_owner text, p_type text, p_data jsonb)
RETURNS void LANGUAGE plpgsql AS $$
DECLARE
    s bigint;
BEGIN
    PERFORM pg_advisory_xact_lock(hashtext('opengent.events:' || p_tenant));
    INSERT INTO instance_events (tenant_id, project_id, instance_id, owner_id, type, data)
    VALUES (p_tenant, p_project, p_instance, p_owner, p_type, p_data)
    RETURNING seq INTO s;
    -- NOTIFY 的负载上限约 8000 字节；data 中的长文本已截断。
    PERFORM pg_notify('og_events', jsonb_build_object(
        'seq', s, 'tenant_id', p_tenant, 'project_id', p_project, 'instance_id', p_instance, 'owner_id', p_owner,
        'type', p_type, 'data', p_data)::text);
END
$$;
-- +goose StatementEnd

DROP FUNCTION IF EXISTS app_pool_node_claimed(text, text[]);

DROP TRIGGER IF EXISTS agent_instances_bump_revision ON agent_instances;
DROP FUNCTION IF EXISTS og_instance_bump_revision();

ALTER TABLE agent_instances
    DROP COLUMN revision;

ALTER TABLE instance_events
    DROP COLUMN previous_owner_id;

ALTER TABLE platform_settings
    DROP COLUMN environment_id_resync_seq;

DROP TRIGGER IF EXISTS operations_track_max_attempt ON operations;
DROP FUNCTION IF EXISTS og_operations_track_max_attempt();

ALTER TABLE operations
    DROP COLUMN withdraw_message,
    DROP COLUMN withdraw_reason,
    DROP COLUMN worker_version,
    DROP COLUMN ensure_dispatched,
    DROP COLUMN max_dispatched_attempt,
    DROP COLUMN phase_attempts;
