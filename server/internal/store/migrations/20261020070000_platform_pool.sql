-- +goose Up
-- 平台资源池（M6 R，需求文档 §6.8.7、§8.6.2、§10.2.17）：资源池机器由超级管理员接入，记在保留的系统租户名下，
-- 目标、节点、隧道、Provider 与 Node Agent 原样复用。系统租户不能有成员与项目，不出现在租户列表中。
ALTER TABLE tenants ADD COLUMN system boolean NOT NULL DEFAULT false;
INSERT INTO tenants (id, name, slug, plan_id, system)
VALUES ('tnt_0000000000000000000000000p', 'Platform resource pool', 'platform-pool', 'pln_default', true);

-- app_pool_tenant 是资源池系统租户的 ID（与 internal/pkg/ids.PoolTenant 一致）。
CREATE FUNCTION app_pool_tenant() RETURNS text LANGUAGE sql IMMUTABLE
    AS $$ SELECT 'tnt_0000000000000000000000000p'::text $$;

-- 资源池机器分配：直接分配给租户，或分配给套餐（该套餐下的全部租户可用）。
CREATE TABLE target_pool_grants (
    id         text PRIMARY KEY,
    target_id  text NOT NULL REFERENCES execution_targets (id) ON DELETE CASCADE,
    tenant_id  text REFERENCES tenants (id) ON DELETE CASCADE,
    plan_id    text REFERENCES plans (id) ON DELETE CASCADE,
    created_by text REFERENCES users (id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT target_pool_grants_grantee CHECK ((tenant_id IS NULL) <> (plan_id IS NULL))
);
CREATE UNIQUE INDEX target_pool_grants_target_tenant ON target_pool_grants (target_id, tenant_id) WHERE tenant_id IS NOT NULL;
CREATE UNIQUE INDEX target_pool_grants_target_plan ON target_pool_grants (target_id, plan_id) WHERE plan_id IS NOT NULL;
CREATE INDEX target_pool_grants_tenant ON target_pool_grants (tenant_id, target_id);
CREATE INDEX target_pool_grants_plan ON target_pool_grants (plan_id, target_id);
CREATE INDEX target_pool_grants_created_by ON target_pool_grants (created_by);
ALTER TABLE target_pool_grants ENABLE ROW LEVEL SECURITY;
ALTER TABLE target_pool_grants FORCE ROW LEVEL SECURITY;
-- 写入只在平台作用域；租户只读到适用于自己的分配（直接分配或当前套餐的分配）。
CREATE POLICY target_pool_grants_platform ON target_pool_grants USING (app_platform_scope());
CREATE POLICY target_pool_grants_read ON target_pool_grants FOR SELECT
    USING (tenant_id = app_tenant_id() OR plan_id = (SELECT t.plan_id FROM tenants t WHERE t.id = app_tenant_id()));

-- app_pool_target_readable：当前租户可以读取的资源池目标 = 分配给它的，或它仍有实例放置在上面的（撤销分配后已有实例仍要能
-- 休眠、删除）。在调用者的 RLS 下求值，只能看到本租户的分配与实例。
CREATE FUNCTION app_pool_target_readable(target text) RETURNS boolean LANGUAGE sql STABLE
    AS $$
        SELECT EXISTS (SELECT 1 FROM target_pool_grants g WHERE g.target_id = target)
            OR EXISTS (SELECT 1 FROM agent_instances i
                       WHERE i.tenant_id = app_tenant_id() AND i.target_id = target AND i.state <> 'purged')
    $$;

-- 资源池的目标与节点对使用它的租户只读。FOR UPDATE 策略只为 FOR SHARE 行锁（读取节点排空标记时与排空串行化）：
-- WITH CHECK (false) 使租户作用域的任何写入都被拒绝。
CREATE POLICY execution_targets_pool_read ON execution_targets FOR SELECT
    USING (tenant_id = app_pool_tenant() AND app_tenant_id() IS NOT NULL AND app_pool_target_readable(id));
CREATE POLICY target_nodes_pool_read ON target_nodes FOR SELECT
    USING (tenant_id = app_pool_tenant() AND app_tenant_id() IS NOT NULL AND app_pool_target_readable(target_id));
CREATE POLICY target_nodes_pool_lock ON target_nodes FOR UPDATE
    USING (tenant_id = app_pool_tenant() AND app_tenant_id() IS NOT NULL AND app_pool_target_readable(target_id))
    WITH CHECK (false);

-- app_pool_node_allocated：资源池节点上占用计算资源的实例之和（跨租户）。调度器在使用者租户的作用域内调用，
-- RLS 看不到其他租户的实例，因此在函数内临时打开平台作用域，只返回资源池节点的汇总数字，不返回实例数据。
-- 调用方先对资源池目标加事务级咨询锁，保证并发调度看到彼此已提交的放置。
-- +goose StatementBegin
CREATE FUNCTION app_pool_node_allocated(node text, running_states text[], OUT cpu_millis bigint, OUT memory_bytes bigint)
LANGUAGE plpgsql VOLATILE AS $$
DECLARE
    prev text := coalesce(current_setting('app.platform_scope', true), '');
BEGIN
    PERFORM set_config('app.platform_scope', 'on', true);
    SELECT coalesce(sum(i.cpu_millis), 0)::bigint, coalesce(sum(i.memory_bytes), 0)::bigint INTO cpu_millis, memory_bytes
    FROM agent_instances i JOIN target_nodes n ON n.id = i.node_id
    WHERE i.node_id = node AND n.tenant_id = app_pool_tenant() AND i.state = ANY(running_states);
    PERFORM set_config('app.platform_scope', prev, true);
END
$$;
-- +goose StatementEnd

-- +goose Down
DROP FUNCTION app_pool_node_allocated(text, text[]);
DROP POLICY target_nodes_pool_lock ON target_nodes;
DROP POLICY target_nodes_pool_read ON target_nodes;
DROP POLICY execution_targets_pool_read ON execution_targets;
DROP FUNCTION app_pool_target_readable(text);
DROP TABLE target_pool_grants;
DELETE FROM tenants WHERE id = 'tnt_0000000000000000000000000p';
DROP FUNCTION app_pool_tenant();
ALTER TABLE tenants DROP COLUMN system;
