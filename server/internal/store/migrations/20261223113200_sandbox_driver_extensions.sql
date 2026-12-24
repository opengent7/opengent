-- +goose Up
ALTER TABLE platform_settings ADD COLUMN sandbox_drivers_revision bigint NOT NULL DEFAULT 0;
ALTER TABLE target_sandbox_configs
    DROP CONSTRAINT target_sandbox_configs_driver_check,
    DROP CONSTRAINT target_sandbox_configs_egress_policy,
    ADD CONSTRAINT target_sandbox_configs_driver_check CHECK (driver COLLATE "C" ~ '^[a-z][a-z0-9-]{0,31}$'),
    ADD CONSTRAINT target_sandbox_configs_egress_policy CHECK (egress_policy = 'sandbox' OR
        (hosting = 'self-hosted' AND driver NOT IN ('e2b', 'cubesandbox', 'space', 'vercel', 'daytona'))),
    ADD COLUMN extra_options jsonb NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(extra_options) = 'object'),
    ADD COLUMN configuration_revision bigint NOT NULL DEFAULT 0;

-- Include old writers, rotations and transitions back to the same destination.
-- +goose StatementBegin
CREATE FUNCTION bump_sandbox_configuration_revision() RETURNS trigger AS $$
BEGIN
    NEW.configuration_revision := OLD.configuration_revision + 1;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd
CREATE TRIGGER sandbox_configuration_revision
    BEFORE UPDATE OF driver, hosting, endpoint, sandbox_url, options, extra_options, settings,
        platform_entry, platform_entry_migration, egress_policy, egress_mode, credential_enc,
        max_concurrency, region, data_processor ON target_sandbox_configs
    FOR EACH ROW EXECUTE FUNCTION bump_sandbox_configuration_revision();

-- +goose Down
SELECT set_config('app.platform_scope', 'on', true);
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM target_sandbox_configs WHERE
          driver NOT IN ('opensandbox', 'e2b', 'cubesandbox', 'space', 'vercel', 'daytona')
          OR extra_options <> '{}'::jsonb OR (egress_policy <> 'sandbox' AND driver <> 'opensandbox'))
       OR EXISTS (SELECT 1 FROM platform_settings p,
            jsonb_array_elements_text(p.sandbox_drivers->'hidden_drivers') AS d(key)
            WHERE d.key NOT IN ('opensandbox', 'e2b', 'cubesandbox', 'space', 'vercel', 'daytona')) THEN
        RAISE EXCEPTION 'sandbox extensions still in use';
    END IF;
END $$;
-- +goose StatementEnd
DROP TRIGGER sandbox_configuration_revision ON target_sandbox_configs;
DROP FUNCTION bump_sandbox_configuration_revision();
ALTER TABLE target_sandbox_configs
    DROP CONSTRAINT target_sandbox_configs_driver_check,
    DROP CONSTRAINT target_sandbox_configs_egress_policy,
    ADD CONSTRAINT target_sandbox_configs_driver_check CHECK (driver IN ('opensandbox', 'e2b', 'cubesandbox', 'space', 'vercel', 'daytona')),
    ADD CONSTRAINT target_sandbox_configs_egress_policy CHECK (egress_policy = 'sandbox' OR driver = 'opensandbox'),
    DROP COLUMN extra_options, DROP COLUMN configuration_revision;
ALTER TABLE platform_settings DROP COLUMN sandbox_drivers_revision;
