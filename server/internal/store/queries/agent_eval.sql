-- D-144 M3: Append-only #31 plugin_eval_approvals and AgentEval MVP queries.

-- name: CreatePluginEvalApproval :one
INSERT INTO plugin_eval_approvals (
    id, tenant_id, plugin_id, spec, version, integrity_digest, tos_ack_actor, approved_by
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8
)
RETURNING id, tenant_id, plugin_id, spec, version, integrity_digest, tos_ack_actor, approved_by, approved_at, revoked_at, revoked_by, revoke_reason;

-- name: GetActivePluginEvalApproval :one
SELECT id, tenant_id, plugin_id, spec, version, integrity_digest, tos_ack_actor, approved_by, approved_at, revoked_at, revoked_by, revoke_reason
FROM plugin_eval_approvals
WHERE tenant_id = $1
  AND plugin_id = $2
  AND integrity_digest = $3
  AND revoked_at IS NULL;

-- name: GetPluginEvalApprovalByID :one
SELECT id, tenant_id, plugin_id, spec, version, integrity_digest, tos_ack_actor, approved_by, approved_at, revoked_at, revoked_by, revoke_reason
FROM plugin_eval_approvals
WHERE tenant_id = $1 AND id = $2;

-- name: ListActivePluginEvalApprovalsForTenant :many
SELECT id, tenant_id, plugin_id, spec, version, integrity_digest, tos_ack_actor, approved_by, approved_at, revoked_at, revoked_by, revoke_reason
FROM plugin_eval_approvals
WHERE tenant_id = $1
  AND revoked_at IS NULL
ORDER BY approved_at DESC, id DESC;

-- name: RevokeActivePluginEvalApprovalsForPlugin :many
UPDATE plugin_eval_approvals
SET revoked_at = now(),
    revoked_by = sqlc.arg('revoked_by'),
    revoke_reason = sqlc.arg('revoke_reason')
WHERE tenant_id = sqlc.arg('tenant_id')
  AND plugin_id = sqlc.arg('plugin_id')
  AND revoked_at IS NULL
RETURNING id, tenant_id, plugin_id, spec, version, integrity_digest, tos_ack_actor, approved_by, approved_at, revoked_at, revoked_by, revoke_reason;

-- name: BlockActiveEvalTrialsForApprovals :execrows
UPDATE eval_trials
SET status = 'blocked',
    block_reason = sqlc.arg('block_reason'),
    drive_state = CASE WHEN drive_state IN ('queued', 'waiting_sandbox', 'running') THEN 'failed' ELSE drive_state END,
    drive_last_error = CASE WHEN drive_state IN ('queued', 'waiting_sandbox', 'running') THEN sqlc.arg('block_reason') ELSE drive_last_error END,
    finished_at = COALESCE(finished_at, now()),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id')
  AND eval_approval_id = ANY(sqlc.arg('approval_ids')::text[])
  AND status IN ('queued', 'running');

-- name: CreateEvalSuite :one
INSERT INTO eval_suites (
    id, tenant_id, project_id, name, description, seed_kind, seed_ref, seed_digest, verify_recipe, capture_enabled, created_by
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11
)
RETURNING id, tenant_id, project_id, name, description, seed_kind, seed_ref, seed_digest, verify_recipe, capture_enabled, capture_epoch, created_by, created_at, updated_at;

-- name: GetEvalSuite :one
SELECT id, tenant_id, project_id, name, description, seed_kind, seed_ref, seed_digest, verify_recipe, capture_enabled, capture_epoch, created_by, created_at, updated_at
FROM eval_suites
WHERE tenant_id = $1 AND id = $2;

-- name: ListEvalSuites :many
SELECT id, tenant_id, project_id, name, description, seed_kind, seed_ref, seed_digest, verify_recipe, capture_enabled, capture_epoch, created_by, created_at, updated_at
FROM eval_suites
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (sqlc.arg('project_id')::text = '' OR project_id = sqlc.arg('project_id'))
ORDER BY created_at DESC, id DESC
LIMIT 200;

-- name: SetEvalSuiteCaptureEnabled :one
UPDATE eval_suites
SET capture_enabled = sqlc.arg('capture_enabled'),
    capture_epoch = CASE WHEN capture_enabled AND NOT sqlc.arg('capture_enabled')::boolean THEN capture_epoch + 1 ELSE capture_epoch END,
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING id, tenant_id, project_id, name, description, seed_kind, seed_ref, seed_digest, verify_recipe, capture_enabled, capture_epoch, created_by, created_at, updated_at;

-- name: CreateEvalRun :one
INSERT INTO eval_runs (
    id, tenant_id, suite_id, run_kind, verdict_mode, status, arms, summary, created_by, started_at
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10
)
RETURNING id, tenant_id, suite_id, run_kind, verdict_mode, status, arms, summary, created_by, started_at, finished_at, created_at, updated_at;

-- name: GetEvalRun :one
SELECT id, tenant_id, suite_id, run_kind, verdict_mode, status, arms, summary, created_by, started_at, finished_at, created_at, updated_at
FROM eval_runs
WHERE tenant_id = $1 AND id = $2;

-- name: ListEvalRunsBySuite :many
SELECT id, tenant_id, suite_id, run_kind, verdict_mode, status, arms, summary, created_by, started_at, finished_at, created_at, updated_at
FROM eval_runs
WHERE tenant_id = $1 AND suite_id = $2
ORDER BY created_at DESC, id DESC
LIMIT 200;

-- name: FinishEvalRun :one
UPDATE eval_runs
SET status = $3,
    summary = $4,
    finished_at = now(),
    updated_at = now()
WHERE tenant_id = $1 AND id = $2 AND status = 'running'
RETURNING id, tenant_id, suite_id, run_kind, verdict_mode, status, arms, summary, created_by, started_at, finished_at, created_at, updated_at;

-- name: CreateEvalTrial :one
INSERT INTO eval_trials (
    id, tenant_id, run_id, suite_id, run_kind, arm_key, target_id, route_group_id, requested_model, agent_version,
    instance_id, eval_approval_id, eval_approval_digest, max_concurrency, status, seed_status, started_at,
    task_spec, drive_state
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10,
    $11, $12, $13, $14, $15, $16, $17,
    COALESCE(sqlc.narg('task_spec')::jsonb, '{}'::jsonb), $18
)
RETURNING id, tenant_id, run_id, suite_id, run_kind, arm_key, target_id, route_group_id, agent_version,
          instance_id, eval_approval_id, eval_approval_digest, max_concurrency, status, block_reason,
          grader_results, ledger_summary, started_at, finished_at, created_at, updated_at,
          requested_model, seed_status, seed_digest_observed,
          task_spec, drive_state, drive_attempts, drive_last_error;

-- name: GetEvalTrial :one
SELECT id, tenant_id, run_id, suite_id, run_kind, arm_key, target_id, route_group_id, agent_version,
       instance_id, eval_approval_id, eval_approval_digest, max_concurrency, status, block_reason,
       grader_results, ledger_summary, started_at, finished_at, created_at, updated_at,
       requested_model, seed_status, seed_digest_observed,
       task_spec, drive_state, drive_attempts, drive_last_error
FROM eval_trials
WHERE tenant_id = $1 AND id = $2;

-- name: GetEvalTrialWithInstanceState :one
SELECT tr.id, tr.tenant_id, tr.run_id, tr.suite_id, tr.run_kind, tr.arm_key, tr.target_id, tr.route_group_id, tr.agent_version,
       tr.instance_id, tr.eval_approval_id, tr.eval_approval_digest, tr.max_concurrency, tr.status, tr.block_reason,
       tr.grader_results, tr.ledger_summary, tr.started_at, tr.finished_at, tr.created_at, tr.updated_at,
       tr.requested_model, tr.seed_status, tr.seed_digest_observed,
       tr.task_spec, tr.drive_state, tr.drive_attempts, tr.drive_last_error,
       COALESCE(i.state, '')::text AS instance_state
FROM eval_trials tr
LEFT JOIN agent_instances i
  ON i.tenant_id = tr.tenant_id
 AND i.id = tr.instance_id
 AND tr.instance_id <> ''
WHERE tr.tenant_id = $1 AND tr.id = $2;

-- name: LockEvalTrial :one
SELECT id, tenant_id, run_id, suite_id, run_kind, arm_key, target_id, route_group_id, agent_version,
       instance_id, eval_approval_id, eval_approval_digest, max_concurrency, status, block_reason,
       grader_results, ledger_summary, started_at, finished_at, created_at, updated_at,
       requested_model, seed_status, seed_digest_observed,
       task_spec, drive_state, drive_attempts, drive_last_error
FROM eval_trials
WHERE tenant_id = $1 AND id = $2
FOR UPDATE;

-- name: ListEvalTrialsByRun :many
SELECT id, tenant_id, run_id, suite_id, run_kind, arm_key, target_id, route_group_id, agent_version,
       instance_id, eval_approval_id, eval_approval_digest, max_concurrency, status, block_reason,
       grader_results, ledger_summary, started_at, finished_at, created_at, updated_at,
       requested_model, seed_status, seed_digest_observed,
       task_spec, drive_state, drive_attempts, drive_last_error
FROM eval_trials
WHERE tenant_id = $1 AND run_id = $2
ORDER BY created_at, id;

-- name: ListEvalTrialsWithInstanceStateByRun :many
SELECT tr.id, tr.tenant_id, tr.run_id, tr.suite_id, tr.run_kind, tr.arm_key, tr.target_id, tr.route_group_id, tr.agent_version,
       tr.instance_id, tr.eval_approval_id, tr.eval_approval_digest, tr.max_concurrency, tr.status, tr.block_reason,
       tr.grader_results, tr.ledger_summary, tr.started_at, tr.finished_at, tr.created_at, tr.updated_at,
       tr.requested_model, tr.seed_status, tr.seed_digest_observed,
       tr.task_spec, tr.drive_state, tr.drive_attempts, tr.drive_last_error,
       COALESCE(i.state, '')::text AS instance_state
FROM eval_trials tr
LEFT JOIN agent_instances i
  ON i.tenant_id = tr.tenant_id
 AND i.id = tr.instance_id
 AND tr.instance_id <> ''
WHERE tr.tenant_id = $1 AND tr.run_id = $2
ORDER BY tr.created_at, tr.id;

-- name: UpdateEvalTrialSeedStatus :one
UPDATE eval_trials
SET seed_status = $3,
    seed_digest_observed = $4,
    updated_at = now()
WHERE tenant_id = $1 AND id = $2
RETURNING id, tenant_id, run_id, suite_id, run_kind, arm_key, target_id, route_group_id, agent_version,
          instance_id, eval_approval_id, eval_approval_digest, max_concurrency, status, block_reason,
          grader_results, ledger_summary, started_at, finished_at, created_at, updated_at,
          requested_model, seed_status, seed_digest_observed,
          task_spec, drive_state, drive_attempts, drive_last_error;

-- name: QueueEvalTrialDrive :one
UPDATE eval_trials
SET task_spec = COALESCE(sqlc.narg('task_spec')::jsonb, '{}'::jsonb),
    drive_state = 'queued',
    drive_last_error = '',
    updated_at = now()
WHERE tenant_id = $1
  AND id = $2
  AND status IN ('queued', 'running')
  AND drive_state <> 'running'
RETURNING id, tenant_id, run_id, suite_id, run_kind, arm_key, target_id, route_group_id, agent_version,
          instance_id, eval_approval_id, eval_approval_digest, max_concurrency, status, block_reason,
          grader_results, ledger_summary, started_at, finished_at, created_at, updated_at,
          requested_model, seed_status, seed_digest_observed,
          task_spec, drive_state, drive_attempts, drive_last_error;

-- name: UpdateEvalTrialDriveState :one
UPDATE eval_trials
SET drive_state = sqlc.arg('drive_state'),
    drive_attempts = drive_attempts + CASE WHEN sqlc.arg('increment_attempts')::boolean THEN 1 ELSE 0 END,
    drive_last_error = sqlc.arg('drive_last_error'),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING id, tenant_id, run_id, suite_id, run_kind, arm_key, target_id, route_group_id, agent_version,
          instance_id, eval_approval_id, eval_approval_digest, max_concurrency, status, block_reason,
          grader_results, ledger_summary, started_at, finished_at, created_at, updated_at,
          requested_model, seed_status, seed_digest_observed,
          task_spec, drive_state, drive_attempts, drive_last_error;

-- name: ListPendingAsyncEvalTrials :many
-- scope: platform periodic River reconciliation sweep re-enqueuing orphaned async eval trials across tenants
SELECT tenant_id, id
FROM eval_trials
WHERE status IN ('queued', 'running')
  AND (
      drive_state IN ('queued', 'waiting_sandbox')
      OR (drive_state = 'running' AND updated_at < $1)
  )
ORDER BY updated_at ASC, id ASC
LIMIT 200;

-- name: ReconcileAbandonedEvalTrial :execrows
UPDATE eval_trials
SET status = 'infra_error',
    block_reason = $3,
    grader_results = $4,
    drive_state = CASE WHEN drive_state IN ('queued', 'waiting_sandbox', 'running') THEN 'failed' ELSE drive_state END,
    drive_last_error = CASE WHEN drive_state IN ('queued', 'waiting_sandbox', 'running') THEN $3 ELSE drive_last_error END,
    finished_at = COALESCE(finished_at, now()),
    updated_at = now()
WHERE tenant_id = $1
  AND id = $2
  AND status IN ('queued', 'running');

-- name: LockEvalRouteAdmission :exec
-- 串行化同一路由的试验准入，使计数与插入之间不被并发认领穿插。
SELECT pg_advisory_xact_lock(hashtextextended('opengent.eval_route:' || sqlc.arg('tenant_id')::text || ':' || sqlc.arg('route_group_id')::text, 0));

-- name: CountActiveEvalTrialsForRoute :one
SELECT count(*)::bigint
FROM eval_trials
WHERE tenant_id = $1
  AND route_group_id = $2
  AND status IN ('queued', 'running');

-- name: FinishEvalTrial :one
UPDATE eval_trials
SET status = $3,
    block_reason = $4,
    grader_results = $5,
    ledger_summary = $6,
    drive_state = CASE
        WHEN drive_state IN ('queued', 'waiting_sandbox', 'running') THEN
            CASE WHEN $3 IN ('passed', 'failed') THEN 'completed' ELSE 'failed' END
        ELSE drive_state
    END,
    drive_last_error = CASE
        WHEN drive_state IN ('queued', 'waiting_sandbox', 'running') AND $3 NOT IN ('passed', 'failed') AND $4 <> '' THEN $4
        ELSE drive_last_error
    END,
    finished_at = now(),
    updated_at = now()
WHERE tenant_id = $1 AND id = $2
  AND (status IN ('queued', 'running') OR (status = 'blocked' AND grader_results = '{}'::jsonb))
RETURNING id, tenant_id, run_id, suite_id, run_kind, arm_key, target_id, route_group_id, agent_version,
          instance_id, eval_approval_id, eval_approval_digest, max_concurrency, status, block_reason,
          grader_results, ledger_summary, started_at, finished_at, created_at, updated_at,
          requested_model, seed_status, seed_digest_observed,
          task_spec, drive_state, drive_attempts, drive_last_error;

-- name: ResolveEvalTrialGatewayBinding :one
-- Server-side mTLS instance -> ephemeral lease -> eval trial + live #31 approval + Arm route/model pinning + suite capture lookup (D-144 M3/M4).
SELECT
    t.id AS trial_id,
    t.run_id,
    t.suite_id,
    t.route_group_id,
    t.requested_model,
    COALESCE(rg.model_slug, '')::text AS route_group_model_slug,
    t.eval_approval_id,
    t.eval_approval_digest,
    COALESCE(a.plugin_id, '') AS approval_plugin_id,
    COALESCE(a.integrity_digest, '') AS approval_digest,
    (a.id IS NOT NULL AND a.revoked_at IS NULL AND p.id IS NOT NULL AND p.status <> 'disabled' AND p.package_digest = t.eval_approval_digest AND a.integrity_digest = t.eval_approval_digest) AS approval_active,
    s.capture_enabled,
    s.capture_epoch
FROM eval_trials t
JOIN eval_suites s ON s.tenant_id = t.tenant_id AND s.id = t.suite_id
LEFT JOIN model_route_groups rg ON rg.tenant_id = t.tenant_id AND rg.id = t.route_group_id
LEFT JOIN plugin_eval_approvals a ON a.tenant_id = t.tenant_id AND a.id = t.eval_approval_id
LEFT JOIN model_gateway_provider_plugins p ON p.tenant_id = a.tenant_id AND p.id = a.plugin_id
WHERE t.tenant_id = $1 AND t.id = $2;

-- name: SummarizeInstanceLLMLedgerForEval :one
-- Strictly aggregates metadata from mTLS instance traffic (caller_kind = 'instance'); virtual_key traffic is structurally excluded (D-144 M3).
SELECT
    count(*)::bigint AS request_count,
    COALESCE(sum(input_tokens), 0)::bigint AS input_tokens,
    COALESCE(sum(output_tokens), 0)::bigint AS output_tokens,
    COALESCE(sum(cache_read_tokens), 0)::bigint AS cache_read_tokens,
    COALESCE(sum(cache_write_tokens), 0)::bigint AS cache_write_tokens,
    COALESCE(sum(reasoning_tokens), 0)::bigint AS reasoning_tokens,
    COALESCE(sum(latency_ms), 0)::bigint AS total_latency_ms,
    COALESCE(sum(cost_amount), 0)::text AS total_cost_amount,
    count(*) FILTER (WHERE status <> 'succeeded')::bigint AS error_count
FROM llm_usage_events
WHERE tenant_id = $1
  AND instance_id = $2
  AND instance_id <> ''
  AND caller_kind = 'instance';

-- name: SummarizeInstanceLLMAttemptsForEval :one
SELECT
    count(*)::bigint AS attempt_count,
    count(*) FILTER (WHERE attempt_no > 1)::bigint AS failover_count
FROM llm_attempts
WHERE tenant_id = $1
  AND instance_id = $2
  AND caller_kind = 'instance';

-- name: GetEvalTrialsByIDs :many
SELECT id, tenant_id, run_id, suite_id, run_kind, arm_key, target_id, route_group_id, agent_version,
       instance_id, eval_approval_id, eval_approval_digest, max_concurrency, status, block_reason,
       grader_results, ledger_summary, started_at, finished_at, created_at, updated_at,
       requested_model, seed_status, seed_digest_observed,
       task_spec, drive_state, drive_attempts, drive_last_error
FROM eval_trials
WHERE tenant_id = sqlc.arg('tenant_id')
  AND id = ANY(sqlc.arg('ids')::text[]);

-- name: FinishEvalTrialsBatch :many
WITH req AS (
    SELECT
        unnest(sqlc.arg('ids')::text[]) AS id,
        unnest(sqlc.arg('ledger_summaries')::text[]) AS ledger_summary
)
UPDATE eval_trials t
SET status = sqlc.arg('status')::text,
    block_reason = sqlc.arg('block_reason')::text,
    grader_results = sqlc.arg('grader_results')::jsonb,
    ledger_summary = req.ledger_summary::jsonb,
    drive_state = CASE
        WHEN t.drive_state IN ('queued', 'waiting_sandbox', 'running') THEN
            CASE WHEN sqlc.arg('status')::text IN ('passed', 'failed') THEN 'completed' ELSE 'failed' END
        ELSE t.drive_state
    END,
    drive_last_error = CASE
        WHEN t.drive_state IN ('queued', 'waiting_sandbox', 'running') AND sqlc.arg('status')::text NOT IN ('passed', 'failed') AND sqlc.arg('block_reason')::text <> '' THEN sqlc.arg('block_reason')::text
        ELSE t.drive_last_error
    END,
    finished_at = now(),
    updated_at = now()
FROM req
WHERE t.tenant_id = sqlc.arg('tenant_id')
  AND t.id = req.id
  AND (t.status IN ('queued', 'running') OR (t.status = 'blocked' AND t.grader_results = '{}'::jsonb))
RETURNING t.id, t.tenant_id, t.run_id, t.suite_id, t.run_kind, t.arm_key, t.target_id, t.route_group_id, t.agent_version,
          t.instance_id, t.eval_approval_id, t.eval_approval_digest, t.max_concurrency, t.status, t.block_reason,
          t.grader_results, t.ledger_summary, t.started_at, t.finished_at, t.created_at, t.updated_at,
          t.requested_model, t.seed_status, t.seed_digest_observed,
          t.task_spec, t.drive_state, t.drive_attempts, t.drive_last_error;

-- name: SummarizeInstanceLLMLedgerForEvalBatch :many
-- Strictly aggregates metadata from mTLS instance traffic (caller_kind = 'instance'); virtual_key traffic is structurally excluded (D-144 M3).
SELECT
    instance_id,
    count(*)::bigint AS request_count,
    COALESCE(sum(input_tokens), 0)::bigint AS input_tokens,
    COALESCE(sum(output_tokens), 0)::bigint AS output_tokens,
    COALESCE(sum(cache_read_tokens), 0)::bigint AS cache_read_tokens,
    COALESCE(sum(cache_write_tokens), 0)::bigint AS cache_write_tokens,
    COALESCE(sum(reasoning_tokens), 0)::bigint AS reasoning_tokens,
    COALESCE(sum(latency_ms), 0)::bigint AS total_latency_ms,
    COALESCE(sum(cost_amount), 0)::text AS total_cost_amount,
    count(*) FILTER (WHERE status <> 'succeeded')::bigint AS error_count
FROM llm_usage_events
WHERE tenant_id = sqlc.arg('tenant_id')
  AND instance_id = ANY(sqlc.arg('instance_ids')::text[])
  AND instance_id <> ''
  AND caller_kind = 'instance'
GROUP BY instance_id;

-- name: SummarizeInstanceLLMAttemptsForEvalBatch :many
SELECT
    instance_id,
    count(*)::bigint AS attempt_count,
    count(*) FILTER (WHERE attempt_no > 1)::bigint AS failover_count
FROM llm_attempts
WHERE tenant_id = sqlc.arg('tenant_id')
  AND instance_id = ANY(sqlc.arg('instance_ids')::text[])
  AND caller_kind = 'instance'
GROUP BY instance_id;
