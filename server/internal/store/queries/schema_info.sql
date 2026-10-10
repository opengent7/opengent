-- name: GetSchemaInfo :one
SELECT value FROM schema_info WHERE key = $1;

-- name: UpsertSchemaInfo :exec
INSERT INTO schema_info (key, value) VALUES ($1, $2)
ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now();
