-- +goose Up
-- 外部连接的管理级别与身份探测（plan-model-gateway-plugins.md §6.1.1，PR E.3）：
--
-- 1. model_gateway_providers.management_scope：连接的管理凭据被确认可用的级别。none（默认，只有 inference 级别）、self（后端只授予
--    一个后端用户的凭据，目前只有 New API 普通用户的 PAT）、dedicated（全局管理凭据，需要平台开关、租户确认与唯一性检查，PR E.5 之前
--    接口拒绝设置）。不加"有 self / dedicated 时必须有管理凭据"的约束：旧版本在滚动升级窗口内移除管理连接时不应失败，一致性由
--    领域校验与 Gateway（没有管理凭据时 management_not_configured）保证。
-- 2. management_identity：最近一次探测确认的后端身份（New API 用户 ID），非秘密；management_checked_at / management_result：最近一次
--    探测的时间与结果（domain.GatewayManagementProbe*：ok、pending、identity_mismatch、privileged_credential 或管理读取的失败分类）。
--    只有 result = ok 时连接具备 management_scope 对应的级别。
-- 3. llm_attempts.backend_trace_id：外部后端在响应头报告的请求 ID（New API X-Oneapi-Request-Id、Sub2API X-Client-Request-ID），用于
--    之后按请求对账（PR E.6）；不透明，最长 128 个字符，没有时为空。
ALTER TABLE model_gateway_providers
    ADD COLUMN management_scope text NOT NULL DEFAULT 'none' CHECK (management_scope IN ('none', 'self', 'dedicated')),
    ADD COLUMN management_identity text NOT NULL DEFAULT '' CHECK (length(management_identity) <= 128),
    ADD COLUMN management_checked_at timestamptz,
    ADD COLUMN management_result text NOT NULL DEFAULT '' CHECK (management_result ~ '^[a-z_]{0,64}$');

ALTER TABLE llm_attempts
    ADD COLUMN backend_trace_id text CHECK (backend_trace_id IS NULL OR length(backend_trace_id) BETWEEN 1 AND 128);
CREATE INDEX llm_attempts_backend_trace ON llm_attempts (tenant_id, backend_trace_id) WHERE backend_trace_id IS NOT NULL;

-- +goose Down
DROP INDEX llm_attempts_backend_trace;
ALTER TABLE llm_attempts DROP COLUMN backend_trace_id;
ALTER TABLE model_gateway_providers
    DROP COLUMN management_result,
    DROP COLUMN management_checked_at,
    DROP COLUMN management_identity,
    DROP COLUMN management_scope;
