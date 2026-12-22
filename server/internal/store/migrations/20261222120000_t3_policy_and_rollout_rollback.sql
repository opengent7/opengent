-- +goose Up
-- T3-First 策略治理、灰度逐实例回滚、T3 V2 SQLite 迁移兼容校验与多沙箱临时实例租约强化。

ALTER TABLE platform_settings
    ADD COLUMN t3_policy jsonb NOT NULL DEFAULT '{}'::jsonb,
    ADD COLUMN default_runtime_revision bigint NOT NULL DEFAULT 0;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION bump_default_runtime_revision() RETURNS trigger AS $$
BEGIN
    UPDATE platform_settings
    SET default_runtime_revision = default_runtime_revision + 1
    WHERE id = 'default';
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

CREATE TRIGGER runtime_versions_bump_default_revision_ins
    AFTER INSERT ON runtime_versions
    FOR EACH ROW
    WHEN (NEW.is_default IS TRUE)
    EXECUTE FUNCTION bump_default_runtime_revision();

CREATE TRIGGER runtime_versions_bump_default_revision_upd
    AFTER UPDATE OF is_default ON runtime_versions
    FOR EACH ROW
    WHEN (NEW.is_default IS TRUE AND OLD.is_default IS DISTINCT FROM TRUE)
    EXECUTE FUNCTION bump_default_runtime_revision();

ALTER TABLE tenants
    ADD COLUMN t3_policy jsonb NOT NULL DEFAULT '{}'::jsonb;

ALTER TABLE agent_instances
    ADD COLUMN desired_managed_policy_digest text NOT NULL DEFAULT '',
    ADD COLUMN applied_managed_policy_digest text NOT NULL DEFAULT '',
    ADD COLUMN policy_restart_required_at timestamptz,
    ADD COLUMN policy_platform_restarted_at timestamptz,
    ADD COLUMN last_runtime_rollout_id text NOT NULL DEFAULT '',
    ADD COLUMN runtime_version_mutation_seq bigint NOT NULL DEFAULT 0,
    ADD COLUMN t3_migration_config_seq bigint NOT NULL DEFAULT 0,
    ADD COLUMN t3_migration_observed_run_op_id text NOT NULL DEFAULT '',
    ADD COLUMN t3_migration_boot_epoch text NOT NULL DEFAULT '',
    ADD COLUMN t3_migration_max_seen_boot_id bigint NOT NULL DEFAULT 0,
    ADD COLUMN t3_recorded_migrations jsonb,
    ADD COLUMN t3_migration_unverified_runtime_id text NOT NULL DEFAULT '';

ALTER TABLE operations
    ADD COLUMN node_storage_absent_verified boolean NOT NULL DEFAULT false;

ALTER TABLE ephemeral_instance_leases
    ADD COLUMN target_id text NOT NULL DEFAULT '',
    ADD COLUMN data_generation integer NOT NULL DEFAULT 0,
    ADD COLUMN current_delete_attempt_id text NOT NULL DEFAULT '',
    ADD COLUMN verified_delete_attempt_id text NOT NULL DEFAULT '';

ALTER TABLE break_glass_grants
    ADD COLUMN legacy_resweep_after timestamptz,
    ADD COLUMN revoke_next_attempt_at timestamptz,
    ADD COLUMN revoke_attempts integer NOT NULL DEFAULT 0;

CREATE INDEX break_glass_grants_revoke_due
    ON break_glass_grants (revoke_next_attempt_at, updated_at)
    WHERE (status IN ('expired', 'revoked') AND activated_at IS NOT NULL AND NOT sessions_revoked)
       OR (sessions_revoked AND legacy_resweep_after IS NOT NULL);

ALTER TABLE runtime_versions
    ADD COLUMN settings_defaults_digest text NOT NULL DEFAULT '',
    ADD COLUMN t3_v2_migrations jsonb,
    ADD COLUMN controlled_access_v2 boolean NOT NULL DEFAULT false;

ALTER TABLE runtime_rollouts
    ADD COLUMN rollback_status text NOT NULL DEFAULT ''
        CONSTRAINT runtime_rollouts_rollback_status_check CHECK (rollback_status IN ('', 'rolling_back', 'rolled_back')),
    ADD COLUMN rolled_back_at timestamptz,
    ADD COLUMN rolled_back_by text REFERENCES users (id),
    ADD COLUMN rollback_summary jsonb;

ALTER TABLE runtime_rollout_instances
    ADD COLUMN previous_runtime_version_id text,
    ADD COLUMN previous_image text NOT NULL DEFAULT '',
    ADD COLUMN previous_custom_image_id text,
    ADD COLUMN previous_custom_image_build_id text,
    ADD COLUMN applied_mutation_seq bigint NOT NULL DEFAULT 0,
    ADD COLUMN rollback_state text NOT NULL DEFAULT '',
    ADD COLUMN rollback_operation_id text REFERENCES operations (id) ON DELETE SET NULL,
    ADD COLUMN rollback_reason text NOT NULL DEFAULT '';

ALTER TABLE runtime_rollout_instances DROP CONSTRAINT runtime_rollout_instances_status_check;
ALTER TABLE runtime_rollout_instances ADD CONSTRAINT runtime_rollout_instances_status_check
    CHECK (status IN ('pending', 'waiting_image', 'upgrading', 'applied', 'failed', 'superseded'));

-- +goose Down
DELETE FROM runtime_rollout_instances WHERE status = 'superseded';
ALTER TABLE runtime_rollout_instances DROP CONSTRAINT runtime_rollout_instances_status_check;
ALTER TABLE runtime_rollout_instances ADD CONSTRAINT runtime_rollout_instances_status_check
    CHECK (status IN ('pending', 'waiting_image', 'upgrading', 'applied', 'failed'));

ALTER TABLE runtime_rollout_instances
    DROP COLUMN rollback_reason,
    DROP COLUMN rollback_operation_id,
    DROP COLUMN rollback_state,
    DROP COLUMN applied_mutation_seq,
    DROP COLUMN previous_custom_image_build_id,
    DROP COLUMN previous_custom_image_id,
    DROP COLUMN previous_image,
    DROP COLUMN previous_runtime_version_id;

ALTER TABLE runtime_rollouts
    DROP COLUMN rollback_summary,
    DROP COLUMN rolled_back_by,
    DROP COLUMN rolled_back_at,
    DROP COLUMN rollback_status;

ALTER TABLE runtime_versions
    DROP COLUMN controlled_access_v2,
    DROP COLUMN t3_v2_migrations,
    DROP COLUMN settings_defaults_digest;

DROP INDEX IF EXISTS break_glass_grants_revoke_due;
ALTER TABLE break_glass_grants
    DROP COLUMN revoke_attempts,
    DROP COLUMN revoke_next_attempt_at,
    DROP COLUMN legacy_resweep_after;

ALTER TABLE ephemeral_instance_leases
    DROP COLUMN verified_delete_attempt_id,
    DROP COLUMN current_delete_attempt_id,
    DROP COLUMN data_generation,
    DROP COLUMN target_id;

ALTER TABLE operations
    DROP COLUMN node_storage_absent_verified;

ALTER TABLE agent_instances
    DROP COLUMN t3_migration_unverified_runtime_id,
    DROP COLUMN t3_recorded_migrations,
    DROP COLUMN t3_migration_max_seen_boot_id,
    DROP COLUMN t3_migration_boot_epoch,
    DROP COLUMN t3_migration_observed_run_op_id,
    DROP COLUMN t3_migration_config_seq,
    DROP COLUMN runtime_version_mutation_seq,
    DROP COLUMN last_runtime_rollout_id,
    DROP COLUMN policy_platform_restarted_at,
    DROP COLUMN policy_restart_required_at,
    DROP COLUMN applied_managed_policy_digest,
    DROP COLUMN desired_managed_policy_digest;

ALTER TABLE tenants
    DROP COLUMN t3_policy;

DROP TRIGGER IF EXISTS runtime_versions_bump_default_revision_upd ON runtime_versions;
DROP TRIGGER IF EXISTS runtime_versions_bump_default_revision_ins ON runtime_versions;
DROP FUNCTION IF EXISTS bump_default_runtime_revision();

ALTER TABLE platform_settings
    DROP COLUMN default_runtime_revision,
    DROP COLUMN t3_policy;
