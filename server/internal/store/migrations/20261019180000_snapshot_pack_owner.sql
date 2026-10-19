-- +goose Up
-- Repair packs retained under the previous owner by older instance transfers.
-- Include deleting packs: they remain billable until object deletion succeeds.
SELECT set_config('app.platform_scope', 'true', true);
UPDATE snapshot_packs p
SET owner_id = i.owner_id, updated_at = now()
FROM agent_instances i
WHERE p.tenant_id = i.tenant_id AND p.instance_id = i.id
  AND p.owner_id <> i.owner_id;

-- +goose Down
-- Data correction is intentionally irreversible: the old owner was incorrect.
SELECT 1;
