-- D-144 M4: Eval 3-level encrypted body capture, D-142 epoch-fenced purge, and tenant-private recorded fixtures.

-- name: LockEvalSuiteForCapture :one
SELECT id, tenant_id, project_id, name, description, seed_kind, seed_ref, seed_digest, verify_recipe, capture_enabled, capture_epoch, created_by, created_at, updated_at
FROM eval_suites
WHERE tenant_id = $1 AND id = $2
FOR UPDATE;

-- name: InsertEvalTrialPayload :one
INSERT INTO eval_trial_payloads (
    id, tenant_id, suite_id, run_id, trial_id, request_id,
    encrypted_request_body, encrypted_response_body, encrypted_judge_rationale,
    judge_score, truncated, occurred_at, expires_at
) VALUES (
    $1, $2, $3, $4, $5, $6,
    $7, $8, $9,
    $10, $11, $12, $13
)
RETURNING id, tenant_id, suite_id, run_id, trial_id, request_id,
          encrypted_request_body, encrypted_response_body, encrypted_judge_rationale,
          judge_score, truncated, occurred_at, expires_at, created_at;

-- name: ListEvalTrialPayloadsByTrial :many
SELECT id, tenant_id, suite_id, run_id, trial_id, request_id,
       encrypted_request_body, encrypted_response_body, encrypted_judge_rationale,
       judge_score, truncated, occurred_at, expires_at, created_at
FROM eval_trial_payloads
WHERE tenant_id = $1 AND trial_id = $2
ORDER BY occurred_at ASC, id ASC;

-- name: CountEvalTrialPayloadsByTenant :one
SELECT count(*)::bigint
FROM eval_trial_payloads
WHERE tenant_id = $1;

-- name: CountEvalTrialPayloadsByInstance :one
SELECT count(*)::bigint
FROM eval_trial_payloads p
JOIN eval_trials t
  ON t.tenant_id = p.tenant_id AND t.id = p.trial_id
WHERE p.tenant_id = $1 AND t.instance_id = $2;

-- name: DeleteEvalTrialPayloadsBySuite :execrows
DELETE FROM eval_trial_payloads
WHERE tenant_id = $1 AND suite_id = $2;

-- name: DeleteEvalTrialPayloadsByTenant :execrows
DELETE FROM eval_trial_payloads
WHERE tenant_id = $1;

-- name: DeleteAllEvalTrialPayloads :execrows
-- scope: platform 平台管理员关闭 allow_body_capture 总闸门时在同一事务物理清除全平台 Eval 试炼正文与 LLM-as-judge 评语（D-142 / D-144）。
DELETE FROM eval_trial_payloads;

-- name: DeleteExpiredEvalTrialPayloads :execrows
-- scope: platform 后台周期清理已过 TTL（≤ body_capture_retention_days）的 Eval 试炼正文载荷。
DELETE FROM eval_trial_payloads
WHERE expires_at <= $1;

-- name: CreateEvalRecordedFixture :one
INSERT INTO eval_recorded_fixtures (
    id, tenant_id, suite_id, source_trial_id, source_kind, name,
    secret_scan_status, secret_scan_findings, fixture_digest, encrypted_fixture, created_by
) VALUES (
    $1, $2, $3, $4, $5, $6,
    $7, $8, $9, $10, $11
)
RETURNING id, tenant_id, suite_id, source_trial_id, source_kind, name,
          secret_scan_status, secret_scan_findings, approved_by, approved_at,
          fixture_digest, encrypted_fixture, created_by, created_at, updated_at;

-- name: ApproveEvalRecordedFixture :one
UPDATE eval_recorded_fixtures
SET approved_by = $3,
    approved_at = now(),
    updated_at = now()
WHERE tenant_id = $1
  AND id = $2
  AND secret_scan_status = 'clean'
  AND fixture_digest <> ''
RETURNING id, tenant_id, suite_id, source_trial_id, source_kind, name,
          secret_scan_status, secret_scan_findings, approved_by, approved_at,
          fixture_digest, encrypted_fixture, created_by, created_at, updated_at;

-- name: GetEvalRecordedFixture :one
SELECT id, tenant_id, suite_id, source_trial_id, source_kind, name,
       secret_scan_status, secret_scan_findings, approved_by, approved_at,
       fixture_digest, encrypted_fixture, created_by, created_at, updated_at
FROM eval_recorded_fixtures
WHERE tenant_id = $1 AND id = $2;

-- name: ListEvalRecordedFixturesBySuite :many
SELECT id, tenant_id, suite_id, source_trial_id, source_kind, name,
       secret_scan_status, secret_scan_findings, approved_by, approved_at,
       fixture_digest, encrypted_fixture, created_by, created_at, updated_at
FROM eval_recorded_fixtures
WHERE tenant_id = $1 AND suite_id = $2
ORDER BY created_at DESC, id DESC;
