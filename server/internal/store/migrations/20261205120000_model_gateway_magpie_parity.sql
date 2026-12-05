-- +goose Up
-- 模型网关与 yetone/magpie 对齐（D-124）：
--   1. 自有供应商支持按协议分别配置上游地址（chat / responses / anthropic）、自定义模型列表地址、首选协议 tab、
--      Anthropic 认证头策略（含 both）以及是否拉取上游模型列表（fetch_models）。
--   2. 路由组支持 Magpie 完整路由模式（order / weighted / rotate / least_used / fastest / cheapest / free_first /
--      free_cheapest / small_context_first / drain / manual）、会话粘连模式（auto / session / turn / off / strict）、
--      限流处理模式（sink / keep）、首字内容超时（first_token_timeout_sec）、全员繁忙重试耐心（patience_sec）、
--      手动指定成员引用（manual_member_ref）以及已发布草稿版本追踪（published_draft_version）。
--   3. 路由组成员支持独立启停（enabled）与可选推理强度覆盖（reasoning_effort）。

ALTER TABLE model_gateway_providers
    ADD COLUMN base_api text NOT NULL DEFAULT ''
        CHECK (base_api IN ('', 'chat', 'responses', 'anthropic')),
    ADD COLUMN chat_base_url text NOT NULL DEFAULT '',
    ADD COLUMN responses_base_url text NOT NULL DEFAULT '',
    ADD COLUMN anthropic_base_url text NOT NULL DEFAULT '',
    ADD COLUMN models_url text NOT NULL DEFAULT '',
    ADD COLUMN auth_header text NOT NULL DEFAULT ''
        CHECK (auth_header IN ('', 'x-api-key', 'bearer', 'both')),
    ADD COLUMN fetch_models boolean NOT NULL DEFAULT true;

ALTER TABLE model_route_groups
    DROP CONSTRAINT model_route_groups_strategy_check;

ALTER TABLE model_route_groups
    ADD CONSTRAINT model_route_groups_strategy_check CHECK (strategy IN (
        'order', 'weighted', 'rotate', 'least_used', 'fastest',
        'cheapest', 'free_first', 'free_cheapest', 'small_context_first',
        'drain', 'manual'
    ));

ALTER TABLE model_route_groups
    ADD COLUMN affinity_mode text NOT NULL DEFAULT 'session'
        CHECK (affinity_mode IN ('auto', 'session', 'turn', 'off', 'strict')),
    ADD COLUMN sink_mode text NOT NULL DEFAULT 'sink'
        CHECK (sink_mode IN ('sink', 'keep')),
    ADD COLUMN first_token_timeout_sec integer NOT NULL DEFAULT 0
        CHECK (first_token_timeout_sec >= 0 AND first_token_timeout_sec <= 600),
    ADD COLUMN patience_sec integer NOT NULL DEFAULT 0
        CHECK (patience_sec >= 0 AND patience_sec <= 240),
    ADD COLUMN manual_member_ref text NOT NULL DEFAULT '',
    ADD COLUMN published_draft_version bigint
        CHECK (published_draft_version IS NULL OR published_draft_version > 0);

-- 仅对当前草稿策略与成员确实与已发布版本一致的路由组回填 published_draft_version，避免将已有未发布编辑的草稿误标为干净。
-- 在 FORCE ROW LEVEL SECURITY 下必须开启事务级 app.platform_scope 才能跨租户迁移。
SELECT set_config('app.platform_scope', 'on', true);

UPDATE model_route_groups g
SET published_draft_version = g.draft_version
FROM model_route_revisions r
WHERE g.published_revision_id IS NOT NULL
  AND r.tenant_id = g.tenant_id
  AND r.id = g.published_revision_id
  AND COALESCE(r.strategy_snapshot->>'strategy', 'order') = g.strategy
  AND COALESCE(NULLIF(r.strategy_snapshot->'content_routing', 'null'::jsonb), '{}'::jsonb)
    = COALESCE(NULLIF(g.content_routing, 'null'::jsonb), '{}'::jsonb)
  AND (
      SELECT COALESCE(jsonb_agg(jsonb_build_object(
          'provider_id', m.provider_id,
          'backend_model', m.backend_model,
          'backend_route_ref', m.backend_route_ref,
          'protocol', m.protocol,
          'priority', m.priority,
          'weight', m.weight
      ) ORDER BY m.priority), '[]'::jsonb)
      FROM model_route_members m
      WHERE m.tenant_id = g.tenant_id AND m.route_group_id = g.id
  ) = (
      SELECT COALESCE(jsonb_agg(jsonb_build_object(
          'provider_id', elem->>'provider_id',
          'backend_model', elem->>'backend_model',
          'backend_route_ref', COALESCE(elem->>'backend_route_ref', ''),
          'protocol', elem->>'protocol',
          'priority', COALESCE((elem->>'priority')::integer, ord::integer - 1),
          'weight', COALESCE((elem->>'weight')::integer, 1)
      ) ORDER BY ord), '[]'::jsonb)
      FROM jsonb_array_elements(r.members_snapshot) WITH ORDINALITY AS t(elem, ord)
  );

SELECT set_config('app.platform_scope', '', true);

ALTER TABLE model_route_members
    ADD COLUMN enabled boolean NOT NULL DEFAULT true,
    ADD COLUMN reasoning_effort text NOT NULL DEFAULT ''
        CHECK (reasoning_effort IN ('', 'low', 'medium', 'high', 'xhigh', 'max'));

-- 多副本共享的探测限流窗口（D-124）：按租户计数，避免多副本控制面放大探测配额。
CREATE TABLE model_gateway_probe_buckets (
    tenant_id    text PRIMARY KEY REFERENCES tenants (id) ON DELETE CASCADE,
    window_start timestamptz NOT NULL,
    used_count   integer NOT NULL CHECK (used_count >= 0),
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE model_gateway_probe_buckets ENABLE ROW LEVEL SECURITY;
ALTER TABLE model_gateway_probe_buckets FORCE ROW LEVEL SECURITY;
CREATE POLICY model_gateway_probe_buckets_scope ON model_gateway_probe_buckets
    USING (app_platform_scope() OR tenant_id = app_tenant_id());
GRANT SELECT, INSERT, UPDATE, DELETE ON model_gateway_probe_buckets TO opengent_app;

-- +goose Down
DROP TABLE model_gateway_probe_buckets;

ALTER TABLE model_route_members
    DROP COLUMN reasoning_effort,
    DROP COLUMN enabled;

ALTER TABLE model_route_groups
    DROP COLUMN published_draft_version,
    DROP COLUMN manual_member_ref,
    DROP COLUMN patience_sec,
    DROP COLUMN first_token_timeout_sec,
    DROP COLUMN sink_mode,
    DROP COLUMN affinity_mode;

SELECT set_config('app.platform_scope', 'on', true);

UPDATE model_route_groups
SET strategy = 'order'
WHERE strategy NOT IN ('order', 'weighted');

SELECT set_config('app.platform_scope', '', true);

ALTER TABLE model_route_groups
    DROP CONSTRAINT model_route_groups_strategy_check;

ALTER TABLE model_route_groups
    ADD CONSTRAINT model_route_groups_strategy_check CHECK (strategy IN ('order', 'weighted'));

ALTER TABLE model_gateway_providers
    DROP COLUMN fetch_models,
    DROP COLUMN auth_header,
    DROP COLUMN models_url,
    DROP COLUMN anthropic_base_url,
    DROP COLUMN responses_base_url,
    DROP COLUMN chat_base_url,
    DROP COLUMN base_api;
