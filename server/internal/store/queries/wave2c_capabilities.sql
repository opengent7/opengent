-- name: UpsertMCPOAuthToken :one
INSERT INTO mcp_oauth_tokens (
    tenant_id, mcp_server_id, user_id, access_token_enc, refresh_token_enc,
    token_type, scope, expires_at, updated_at
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, now()
)
ON CONFLICT (tenant_id, mcp_server_id, user_id) DO UPDATE SET
    access_token_enc = EXCLUDED.access_token_enc,
    refresh_token_enc = COALESCE(EXCLUDED.refresh_token_enc, mcp_oauth_tokens.refresh_token_enc),
    token_type = EXCLUDED.token_type,
    scope = EXCLUDED.scope,
    expires_at = EXCLUDED.expires_at,
    updated_at = now()
RETURNING *;

-- name: ReplaceMCPOAuthToken :one
INSERT INTO mcp_oauth_tokens (
    tenant_id, mcp_server_id, user_id, access_token_enc, refresh_token_enc,
    token_type, scope, expires_at, updated_at
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, now()
)
ON CONFLICT (tenant_id, mcp_server_id, user_id) DO UPDATE SET
    access_token_enc = EXCLUDED.access_token_enc,
    refresh_token_enc = EXCLUDED.refresh_token_enc,
    token_type = EXCLUDED.token_type,
    scope = EXCLUDED.scope,
    expires_at = EXCLUDED.expires_at,
    updated_at = now()
RETURNING *;

-- name: GetMCPOAuthToken :one
SELECT * FROM mcp_oauth_tokens
WHERE tenant_id = $1 AND mcp_server_id = $2 AND user_id = $3;

-- name: DeleteMCPOAuthToken :execrows
DELETE FROM mcp_oauth_tokens
WHERE tenant_id = $1 AND mcp_server_id = $2 AND user_id = $3;

-- name: DeleteAllMCPOAuthTokensForServer :exec
DELETE FROM mcp_oauth_tokens
WHERE tenant_id = $1 AND mcp_server_id = $2;

-- name: CreateMCPOAuthState :exec
INSERT INTO mcp_oauth_states (
    state, tenant_id, mcp_server_id, user_id, token_scope, code_verifier_enc, redirect_uri, expires_at
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8
);

-- name: ConsumeMCPOAuthState :one
-- scope: identity OAuth 回调凭高熵 state 查找对应租户与 MCP 服务器，消费后立即删除。
DELETE FROM mcp_oauth_states
WHERE state = $1 AND expires_at > now()
RETURNING *;

-- name: PruneExpiredMCPOAuthStates :exec
-- scope: platform 清理已过期的 OAuth PKCE 状态记录。
DELETE FROM mcp_oauth_states WHERE expires_at <= now();

-- name: CreateInstruction :one
INSERT INTO instructions (
    id, tenant_id, scope, project_id, name, description, content, applicable_agents, status, version, created_by
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, 'active', 1, $9
)
RETURNING *;

-- name: ListInstructions :many
SELECT * FROM instructions
WHERE tenant_id = $1
ORDER BY created_at DESC, id DESC;

-- name: GetInstruction :one
SELECT * FROM instructions
WHERE tenant_id = $1 AND id = $2;

-- name: UpdateInstruction :one
UPDATE instructions
SET
    name = $3,
    description = $4,
    content = $5,
    applicable_agents = $6,
    status = $7,
    version = version + 1,
    updated_at = now()
WHERE tenant_id = $1 AND id = $2
RETURNING *;

-- name: DeleteInstruction :execrows
DELETE FROM instructions
WHERE tenant_id = $1 AND id = $2;

-- name: CreateSubagent :one
INSERT INTO subagents (
    id, tenant_id, scope, project_id, name, description, model, effort, tools, prompt, applicable_agents, status, version, created_by
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, 'active', 1, $12
)
RETURNING *;

-- name: ListSubagents :many
SELECT * FROM subagents
WHERE tenant_id = $1
ORDER BY created_at DESC, id DESC;

-- name: GetSubagent :one
SELECT * FROM subagents
WHERE tenant_id = $1 AND id = $2;

-- name: UpdateSubagent :one
UPDATE subagents
SET
    name = $3,
    description = $4,
    model = $5,
    effort = $6,
    tools = $7,
    prompt = $8,
    applicable_agents = $9,
    status = $10,
    version = version + 1,
    updated_at = now()
WHERE tenant_id = $1 AND id = $2
RETURNING *;

-- name: DeleteSubagent :execrows
DELETE FROM subagents
WHERE tenant_id = $1 AND id = $2;
