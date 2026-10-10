-- name: GetSchemaInfo :one
SELECT value FROM schema_info WHERE key = $1;
