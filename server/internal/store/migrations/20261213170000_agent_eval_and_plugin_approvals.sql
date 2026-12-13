-- +goose Up
-- D-144 M3: AgentEval MVP tables (eval_suites, eval_runs, eval_trials) and append-only #31 plugin_eval_approvals.

CREATE TABLE plugin_eval_approvals (
    id               text PRIMARY KEY,
    tenant_id        text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    plugin_id        text NOT NULL CHECK (plugin_id <> ''),
    spec             text NOT NULL CHECK (spec <> ''),
    version          text NOT NULL DEFAULT '',
    integrity_digest text NOT NULL CHECK (integrity_digest <> ''),
    tos_ack_actor    text NOT NULL CHECK (tos_ack_actor <> ''),
    approved_by      text NOT NULL CHECK (approved_by <> ''),
    approved_at      timestamptz NOT NULL DEFAULT now(),
    revoked_at       timestamptz,
    revoked_by       text NOT NULL DEFAULT '',
    revoke_reason    text NOT NULL DEFAULT '',
    UNIQUE (tenant_id, id)
);

-- At most one active approval per (tenant, plugin, digest).
CREATE UNIQUE INDEX plugin_eval_approvals_active_uq
    ON plugin_eval_approvals (tenant_id, plugin_id, integrity_digest)
    WHERE revoked_at IS NULL;

CREATE INDEX plugin_eval_approvals_tenant_plugin
    ON plugin_eval_approvals (tenant_id, plugin_id, approved_at DESC);

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION plugin_eval_approvals_append_only_guard() RETURNS trigger AS $$
BEGIN
    IF NEW.id IS DISTINCT FROM OLD.id
        OR NEW.tenant_id IS DISTINCT FROM OLD.tenant_id
        OR NEW.plugin_id IS DISTINCT FROM OLD.plugin_id
        OR NEW.spec IS DISTINCT FROM OLD.spec
        OR NEW.version IS DISTINCT FROM OLD.version
        OR NEW.integrity_digest IS DISTINCT FROM OLD.integrity_digest
        OR NEW.tos_ack_actor IS DISTINCT FROM OLD.tos_ack_actor
        OR NEW.approved_by IS DISTINCT FROM OLD.approved_by
        OR NEW.approved_at IS DISTINCT FROM OLD.approved_at THEN
        RAISE EXCEPTION 'plugin_eval_approvals core fields are immutable (approval %)', OLD.id;
    END IF;
    IF OLD.revoked_at IS NOT NULL THEN
        RAISE EXCEPTION 'plugin_eval_approvals % is already revoked and cannot be mutated', OLD.id;
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

CREATE TRIGGER plugin_eval_approvals_append_only
    BEFORE UPDATE ON plugin_eval_approvals
    FOR EACH ROW
    EXECUTE FUNCTION plugin_eval_approvals_append_only_guard();

ALTER TABLE plugin_eval_approvals ENABLE ROW LEVEL SECURITY;
ALTER TABLE plugin_eval_approvals FORCE ROW LEVEL SECURITY;
CREATE POLICY plugin_eval_approvals_scope ON plugin_eval_approvals
    USING (app_platform_scope() OR tenant_id = app_tenant_id());
GRANT SELECT, INSERT, UPDATE, DELETE ON plugin_eval_approvals TO opengent_app;

CREATE TABLE eval_suites (
    id              text PRIMARY KEY,
    tenant_id       text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    project_id      text NOT NULL,
    name            text NOT NULL CHECK (name <> ''),
    description     text NOT NULL DEFAULT '',
    seed_kind       text NOT NULL DEFAULT 'git_ref' CHECK (seed_kind IN ('git_ref', 'fork_snapshot_ro')),
    seed_ref        text NOT NULL CHECK (seed_ref <> ''),
    seed_digest     text NOT NULL DEFAULT '',
    verify_recipe   jsonb NOT NULL DEFAULT '{}'::jsonb,
    capture_enabled boolean NOT NULL DEFAULT false,
    capture_epoch   bigint NOT NULL DEFAULT 1 CHECK (capture_epoch >= 1),
    created_by      text NOT NULL DEFAULT '',
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, id),
    UNIQUE (tenant_id, project_id, name),
    CONSTRAINT eval_suites_project_fk
        FOREIGN KEY (tenant_id, project_id) REFERENCES projects (tenant_id, id) ON DELETE CASCADE
);

CREATE INDEX eval_suites_tenant_project
    ON eval_suites (tenant_id, project_id, created_at DESC);

ALTER TABLE eval_suites ENABLE ROW LEVEL SECURITY;
ALTER TABLE eval_suites FORCE ROW LEVEL SECURITY;
CREATE POLICY eval_suites_scope ON eval_suites
    USING (app_platform_scope() OR tenant_id = app_tenant_id());
GRANT SELECT, INSERT, UPDATE, DELETE ON eval_suites TO opengent_app;

CREATE TABLE eval_runs (
    id           text PRIMARY KEY,
    tenant_id    text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    suite_id     text NOT NULL,
    run_kind     text NOT NULL DEFAULT 'agent_eval' CHECK (run_kind IN ('agent_eval', 'runtime_verification')),
    verdict_mode text NOT NULL DEFAULT 'advisory' CHECK (verdict_mode IN ('advisory', 'enforced')),
    status       text NOT NULL DEFAULT 'queued' CHECK (status IN ('queued', 'running', 'completed', 'failed', 'blocked', 'cancelled')),
    arms         jsonb NOT NULL DEFAULT '[]'::jsonb,
    summary      jsonb NOT NULL DEFAULT '{}'::jsonb,
    created_by   text NOT NULL DEFAULT '',
    started_at   timestamptz,
    finished_at  timestamptz,
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, id),
    CONSTRAINT eval_runs_suite_fk
        FOREIGN KEY (tenant_id, suite_id) REFERENCES eval_suites (tenant_id, id) ON DELETE CASCADE
);

CREATE INDEX eval_runs_tenant_suite
    ON eval_runs (tenant_id, suite_id, created_at DESC);

ALTER TABLE eval_runs ENABLE ROW LEVEL SECURITY;
ALTER TABLE eval_runs FORCE ROW LEVEL SECURITY;
CREATE POLICY eval_runs_scope ON eval_runs
    USING (app_platform_scope() OR tenant_id = app_tenant_id());
GRANT SELECT, INSERT, UPDATE, DELETE ON eval_runs TO opengent_app;

CREATE TABLE eval_trials (
    id                   text PRIMARY KEY,
    tenant_id            text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    run_id               text NOT NULL,
    suite_id             text NOT NULL,
    run_kind             text NOT NULL DEFAULT 'agent_eval' CHECK (run_kind IN ('agent_eval', 'runtime_verification')),
    arm_key              text NOT NULL CHECK (arm_key <> ''),
    target_id            text NOT NULL REFERENCES execution_targets (id) ON DELETE RESTRICT,
    route_group_id       text NOT NULL DEFAULT '',
    agent_version        text NOT NULL DEFAULT '',
    instance_id          text,
    eval_approval_id     text,
    eval_approval_digest text NOT NULL DEFAULT '',
    max_concurrency      integer NOT NULL DEFAULT 1 CHECK (max_concurrency >= 1),
    status               text NOT NULL DEFAULT 'queued' CHECK (status IN ('queued', 'running', 'passed', 'failed', 'infra_error', 'blocked', 'cancelled')),
    block_reason         text NOT NULL DEFAULT '',
    grader_results       jsonb NOT NULL DEFAULT '{}'::jsonb,
    ledger_summary       jsonb NOT NULL DEFAULT '{}'::jsonb,
    started_at           timestamptz,
    finished_at          timestamptz,
    created_at           timestamptz NOT NULL DEFAULT now(),
    updated_at           timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, id),
    CONSTRAINT eval_trials_run_fk
        FOREIGN KEY (tenant_id, run_id) REFERENCES eval_runs (tenant_id, id) ON DELETE CASCADE,
    CONSTRAINT eval_trials_suite_fk
        FOREIGN KEY (tenant_id, suite_id) REFERENCES eval_suites (tenant_id, id) ON DELETE CASCADE,
    CONSTRAINT eval_trials_approval_fk
        FOREIGN KEY (tenant_id, eval_approval_id) REFERENCES plugin_eval_approvals (tenant_id, id) ON DELETE RESTRICT,
    CONSTRAINT eval_trials_rv_no_eval_approval_check
        CHECK (run_kind <> 'runtime_verification' OR eval_approval_id IS NULL)
);

CREATE INDEX eval_trials_tenant_run
    ON eval_trials (tenant_id, run_id, created_at);
CREATE INDEX eval_trials_tenant_approval_active
    ON eval_trials (tenant_id, eval_approval_id, status)
    WHERE eval_approval_id IS NOT NULL;
CREATE INDEX eval_trials_tenant_instance
    ON eval_trials (tenant_id, instance_id)
    WHERE instance_id IS NOT NULL;

ALTER TABLE eval_trials ENABLE ROW LEVEL SECURITY;
ALTER TABLE eval_trials FORCE ROW LEVEL SECURITY;
CREATE POLICY eval_trials_scope ON eval_trials
    USING (app_platform_scope() OR tenant_id = app_tenant_id());
GRANT SELECT, INSERT, UPDATE, DELETE ON eval_trials TO opengent_app;

-- +goose Down
DROP TABLE eval_trials;
DROP TABLE eval_runs;
DROP TABLE eval_suites;
DROP TRIGGER plugin_eval_approvals_append_only ON plugin_eval_approvals;
DROP FUNCTION plugin_eval_approvals_append_only_guard();
DROP TABLE plugin_eval_approvals;
