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

-- +goose Down
DROP TABLE mcp_proxy_requests;
