-- name: ListRuntimeCLIOverrides :many
-- scope: platform runtime_cli_overrides is a platform-wide CLI override catalog
SELECT * FROM runtime_cli_overrides ORDER BY driver ASC, created_at DESC, id DESC;

-- name: ListPublishedRuntimeCLIOverrides :many
-- scope: platform runtime_cli_overrides is a platform-wide CLI override catalog
SELECT * FROM runtime_cli_overrides WHERE status = 'published' ORDER BY driver ASC, created_at DESC, id DESC;

-- name: GetRuntimeCLIOverride :one
-- scope: platform runtime_cli_overrides is a platform-wide CLI override catalog
SELECT * FROM runtime_cli_overrides WHERE id = $1 FOR UPDATE;

-- name: CreateRuntimeCLIOverride :one
-- scope: platform runtime_cli_overrides is a platform-wide CLI override catalog
INSERT INTO runtime_cli_overrides (id, driver, version, packages, created_by)
VALUES ($1, $2, $3, $4, $5)
RETURNING *;

-- name: BlockRuntimeCLIOverride :one
-- scope: platform runtime_cli_overrides is a platform-wide CLI override catalog
UPDATE runtime_cli_overrides
SET status = 'blocked', blocked_reason = $2, updated_at = now()
WHERE id = $1
RETURNING *;

-- name: DeleteRuntimeCLIOverride :execrows
-- scope: platform runtime_cli_overrides is a platform-wide CLI override catalog
DELETE FROM runtime_cli_overrides WHERE id = $1;
