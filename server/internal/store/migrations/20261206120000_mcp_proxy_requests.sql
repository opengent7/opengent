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
    transport text NOT NULL CHECK (transport IN ('streamable_http', 'sse')),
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

-- 运行中实例的能力凭据变更（如从直连 MCP 切换为 Gateway 代理后需清理进程环境中的旧明文凭据）需要重启时记下时间，
-- 空闲时由平台自动重启清理并记录 capability_platform_restarted_at（24 小时至多一次防循环），忙碌时发出 capability_restart_required
-- 实例警告与站内通知；下一次启动类操作完成或热同步不再需要重启时清空 capability_restart_required_at（D-126）。
-- delivered_direct_mcp_ids 记录本次启动已向实例下发过直连密钥请求头的远程 MCP ID（不含任何密钥明文），
-- 用于旧版 Runtime（不支持 mcp_gateway / 未上报 restart_required）精确识别旧直连凭据残留，避免对从未下发过直连凭据的干净旧版实例误触发重启。
-- mcp_gateway_unsupported_servers 记录已向所有者提醒过的被跳过 Gateway MCP 名称，防止周期对账重复刷屏通知。
ALTER TABLE agent_instances ADD COLUMN capability_restart_required_at timestamptz;
ALTER TABLE agent_instances ADD COLUMN capability_platform_restarted_at timestamptz;
ALTER TABLE agent_instances ADD COLUMN delivered_direct_mcp_ids text[] NOT NULL DEFAULT '{}';
ALTER TABLE agent_instances ADD COLUMN mcp_gateway_unsupported_servers text[] NOT NULL DEFAULT '{}';

-- +goose Down
ALTER TABLE agent_instances DROP COLUMN mcp_gateway_unsupported_servers;
ALTER TABLE agent_instances DROP COLUMN delivered_direct_mcp_ids;
ALTER TABLE agent_instances DROP COLUMN capability_platform_restarted_at;
ALTER TABLE agent_instances DROP COLUMN capability_restart_required_at;
DROP TABLE mcp_proxy_requests;
