-- name: ListDesktopReleases :many
SELECT * FROM desktop_releases
WHERE (sqlc.narg('channel')::text IS NULL OR channel = sqlc.narg('channel'))
  AND (sqlc.narg('after_created_at')::timestamptz IS NULL
       OR (created_at, id) < (sqlc.narg('after_created_at')::timestamptz, sqlc.narg('after_id')::text))
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg('page_limit');

-- name: CreateDesktopRelease :one
INSERT INTO desktop_releases (id, version, channel, platform, arch, files, sha256, staging_percentage, created_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
RETURNING *;

-- name: ListDesktopChannelPolicies :many
SELECT * FROM desktop_channel_policies ORDER BY channel DESC;

-- name: UpdateDesktopChannelPolicy :one
UPDATE desktop_channel_policies
SET recommended_version = $2, minimum_version = $3, updated_by = $4, updated_at = now()
WHERE channel = $1
RETURNING *;
