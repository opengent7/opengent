-- +goose Up
-- 模型网关原生订阅账户（ChatGPT / GitHub Copilot）与 Magpie 36f6f507 对齐：
-- 1. secrets.purpose 新增 'upstream_oauth'，专用于原生订阅 OAuth / Device-Code 令牌（信封加密、只写不读）。
-- 2. model_gateway_providers.upstream_provider 新增 'chatgpt'、'copilot'，并新增路由保护开关 use_first / no_stand_in。
-- 3. model_gateway_accounts 放宽订阅账户同时携带 secret_id 与非敏感 external_account_ref（如 chatgpt_account_id / GitHub handle），
--    并新增 plan_type / token_expires_at / token_version / last_error_code / tos_accepted_by / tos_accepted_at。
-- 4. 新增租户隔离表 model_gateway_subscription_signins（FORCE RLS），持久化设备码与 PKCE 回调登录状态，
--    供控制面与 River 后台多副本安全轮询与撤销。
-- 5. model_route_groups.strategy 扩展 Magpie 额度感知策略：smart / pace / pace_drain / free_expiring。
-- 6. llm_usage_events / llm_usage_hourly / llm_attempt_usage_events 的 cost_status 扩展 'subscription'（订阅内，不估算费用）。

ALTER TABLE secrets
    DROP CONSTRAINT secrets_purpose_check,
    ADD CONSTRAINT secrets_purpose_check
        CHECK (purpose IN ('general', 'upstream_credential', 'upstream_oauth', 'backend_inference', 'backend_management'));

ALTER TABLE model_gateway_providers
    DROP CONSTRAINT model_gateway_providers_upstream_provider_check,
    ADD CONSTRAINT model_gateway_providers_upstream_provider_check
        CHECK (upstream_provider IN (
            '', 'anthropic', 'openai', 'gemini', 'openai_compatible',
            'bedrock', 'vertex', 'azure', 'magpie_plugin', 'chatgpt', 'copilot'
        )),
    ADD COLUMN use_first boolean NOT NULL DEFAULT false,
    ADD COLUMN no_stand_in boolean NOT NULL DEFAULT false;

ALTER TABLE model_gateway_accounts
    DROP CONSTRAINT model_gateway_accounts_check,
    ADD CONSTRAINT model_gateway_accounts_check
        CHECK (auth_kind IN ('device_code', 'oauth_subscription') OR secret_id IS NULL OR external_account_ref = ''),
    ADD CONSTRAINT model_gateway_accounts_tenant_id_unique UNIQUE (tenant_id, id),
    ADD COLUMN plan_type text NOT NULL DEFAULT '',
    ADD COLUMN token_expires_at timestamptz,
    ADD COLUMN token_version bigint NOT NULL DEFAULT 1 CHECK (token_version > 0),
    ADD COLUMN last_error_code text NOT NULL DEFAULT '',
    ADD COLUMN tos_accepted_by text REFERENCES users (id) ON DELETE SET NULL,
    ADD COLUMN tos_accepted_at timestamptz;

CREATE INDEX model_gateway_accounts_tos_accepted_by
    ON model_gateway_accounts (tos_accepted_by);

CREATE INDEX model_gateway_accounts_oauth_refresh
    ON model_gateway_accounts (status, token_expires_at)
    WHERE auth_kind IN ('device_code', 'oauth_subscription') AND token_expires_at IS NOT NULL;

CREATE TABLE model_gateway_subscription_signins (
    id                text PRIMARY KEY,
    tenant_id         text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    provider_id       text NOT NULL,
    account_id        text,
    upstream_provider text NOT NULL CHECK (upstream_provider IN ('chatgpt', 'copilot')),
    flow_kind         text NOT NULL DEFAULT 'device_code' CHECK (flow_kind IN ('device_code', 'oauth_pkce')),
    enterprise_host   text NOT NULL DEFAULT '',
    account_label     text NOT NULL DEFAULT '',
    user_code         text NOT NULL DEFAULT '',
    verification_uri  text NOT NULL DEFAULT '',
    authorize_url     text NOT NULL DEFAULT '',
    state_enc         bytea,
    poll_interval_sec integer NOT NULL DEFAULT 5 CHECK (poll_interval_sec >= 1 AND poll_interval_sec <= 60),
    miss_count        integer NOT NULL DEFAULT 0 CHECK (miss_count >= 0),
    status            text NOT NULL DEFAULT 'waiting'
                          CHECK (status IN ('waiting', 'completed', 'expired', 'failed', 'cancelled')),
    error_code        text NOT NULL DEFAULT '',
    tos_accepted_by   text REFERENCES users (id) ON DELETE SET NULL,
    tos_accepted_at   timestamptz NOT NULL DEFAULT now(),
    expires_at        timestamptz NOT NULL,
    created_by        text REFERENCES users (id) ON DELETE SET NULL,
    created_at        timestamptz NOT NULL DEFAULT now(),
    updated_at        timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (tenant_id, provider_id) REFERENCES model_gateway_providers (tenant_id, id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, account_id) REFERENCES model_gateway_accounts (tenant_id, id) ON DELETE SET NULL
);

CREATE INDEX model_gateway_subscription_signins_tenant_provider
    ON model_gateway_subscription_signins (tenant_id, provider_id, created_at DESC);
CREATE INDEX model_gateway_subscription_signins_waiting
    ON model_gateway_subscription_signins (status, expires_at)
    WHERE status = 'waiting';
CREATE INDEX model_gateway_subscription_signins_account
    ON model_gateway_subscription_signins (tenant_id, account_id);
CREATE INDEX model_gateway_subscription_signins_created_by
    ON model_gateway_subscription_signins (created_by);
CREATE INDEX model_gateway_subscription_signins_tos_accepted_by
    ON model_gateway_subscription_signins (tos_accepted_by);

ALTER TABLE model_gateway_subscription_signins ENABLE ROW LEVEL SECURITY;
ALTER TABLE model_gateway_subscription_signins FORCE ROW LEVEL SECURITY;
CREATE POLICY model_gateway_subscription_signins_scope ON model_gateway_subscription_signins
    USING (app_platform_scope() OR tenant_id = app_tenant_id());
GRANT SELECT, INSERT, UPDATE, DELETE ON model_gateway_subscription_signins TO opengent_app;

ALTER TABLE model_route_groups
    DROP CONSTRAINT model_route_groups_strategy_check,
    ADD CONSTRAINT model_route_groups_strategy_check CHECK (strategy IN (
        'order', 'smart', 'weighted', 'rotate', 'least_used', 'pace', 'pace_drain',
        'fastest', 'cheapest', 'free_first', 'free_expiring', 'free_cheapest',
        'small_context_first', 'drain', 'manual'
    ));

ALTER TABLE llm_usage_events
    DROP CONSTRAINT llm_usage_events_cost_status_check,
    ADD CONSTRAINT llm_usage_events_cost_status_check
        CHECK (cost_status IN ('priced', 'unpriced', 'quota', 'estimated', 'subscription'));

ALTER TABLE llm_usage_hourly
    DROP CONSTRAINT llm_usage_hourly_cost_status_check,
    ADD CONSTRAINT llm_usage_hourly_cost_status_check
        CHECK (cost_status IN ('priced', 'unpriced', 'quota', 'estimated', 'subscription'));

ALTER TABLE llm_attempt_usage_events
    DROP CONSTRAINT llm_attempt_usage_events_cost_status_check,
    ADD CONSTRAINT llm_attempt_usage_events_cost_status_check
        CHECK (cost_status IN ('priced', 'unpriced', 'quota', 'estimated', 'subscription'));

-- +goose Down
SELECT set_config('app.platform_scope', 'on', true);

UPDATE llm_attempt_usage_events SET cost_status = 'unpriced' WHERE cost_status = 'subscription';
UPDATE llm_usage_hourly SET cost_status = 'unpriced' WHERE cost_status = 'subscription';
UPDATE llm_usage_events SET cost_status = 'unpriced' WHERE cost_status = 'subscription';

UPDATE model_route_groups
SET strategy = 'order'
WHERE strategy IN ('smart', 'pace', 'pace_drain', 'free_expiring');

DROP TABLE model_gateway_subscription_signins;

UPDATE model_gateway_accounts
SET external_account_ref = ''
WHERE secret_id IS NOT NULL AND external_account_ref <> '';

UPDATE model_gateway_providers
SET upstream_provider = 'openai_compatible', status = 'disabled'
WHERE upstream_provider IN ('chatgpt', 'copilot');

UPDATE secrets SET purpose = 'upstream_credential' WHERE purpose = 'upstream_oauth';

SELECT set_config('app.platform_scope', '', true);

ALTER TABLE llm_attempt_usage_events
    DROP CONSTRAINT llm_attempt_usage_events_cost_status_check,
    ADD CONSTRAINT llm_attempt_usage_events_cost_status_check
        CHECK (cost_status IN ('priced', 'unpriced', 'quota', 'estimated'));

ALTER TABLE llm_usage_hourly
    DROP CONSTRAINT llm_usage_hourly_cost_status_check,
    ADD CONSTRAINT llm_usage_hourly_cost_status_check
        CHECK (cost_status IN ('priced', 'unpriced', 'quota', 'estimated'));

ALTER TABLE llm_usage_events
    DROP CONSTRAINT llm_usage_events_cost_status_check,
    ADD CONSTRAINT llm_usage_events_cost_status_check
        CHECK (cost_status IN ('priced', 'unpriced', 'quota', 'estimated'));

ALTER TABLE model_route_groups
    DROP CONSTRAINT model_route_groups_strategy_check,
    ADD CONSTRAINT model_route_groups_strategy_check CHECK (strategy IN (
        'order', 'weighted', 'rotate', 'least_used', 'fastest',
        'cheapest', 'free_first', 'free_cheapest', 'small_context_first',
        'drain', 'manual'
    ));

DROP INDEX model_gateway_accounts_oauth_refresh;
DROP INDEX model_gateway_accounts_tos_accepted_by;

ALTER TABLE model_gateway_accounts
    DROP COLUMN tos_accepted_at,
    DROP COLUMN tos_accepted_by,
    DROP COLUMN last_error_code,
    DROP COLUMN token_version,
    DROP COLUMN token_expires_at,
    DROP COLUMN plan_type,
    DROP CONSTRAINT model_gateway_accounts_tenant_id_unique,
    DROP CONSTRAINT model_gateway_accounts_check,
    ADD CONSTRAINT model_gateway_accounts_check
        CHECK (secret_id IS NULL OR external_account_ref = '');

ALTER TABLE model_gateway_providers
    DROP COLUMN no_stand_in,
    DROP COLUMN use_first,
    DROP CONSTRAINT model_gateway_providers_upstream_provider_check,
    ADD CONSTRAINT model_gateway_providers_upstream_provider_check
        CHECK (upstream_provider IN (
            '', 'anthropic', 'openai', 'gemini', 'openai_compatible',
            'bedrock', 'vertex', 'azure', 'magpie_plugin'
        ));

ALTER TABLE secrets
    DROP CONSTRAINT secrets_purpose_check,
    ADD CONSTRAINT secrets_purpose_check
        CHECK (purpose IN ('general', 'upstream_credential', 'backend_inference', 'backend_management'));
