-- name: UpsertReplayVerificationSession :one
INSERT INTO replay_verification_sessions (
    verification_run_id, instance_cert_id, tenant_id, fixture_digest, expected_steps
)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (verification_run_id, instance_cert_id) DO UPDATE
SET updated_at = now()
RETURNING *;

-- name: GetReplayVerificationSession :one
SELECT * FROM replay_verification_sessions
WHERE tenant_id = $1 AND verification_run_id = $2 AND instance_cert_id = $3;

-- name: GetLatestReplaySessionByRun :one
SELECT * FROM replay_verification_sessions
WHERE tenant_id = $1 AND verification_run_id = $2
ORDER BY updated_at DESC
LIMIT 1;

-- name: LockReplayVerificationSession :one
SELECT * FROM replay_verification_sessions
WHERE tenant_id = $1 AND verification_run_id = $2 AND instance_cert_id = $3
FOR UPDATE;

-- name: AdvanceReplayVerificationStep :one
UPDATE replay_verification_sessions
SET consumed_steps = $4,
    last_seq = $5,
    last_request_digest = $6,
    updated_at = now()
WHERE tenant_id = $1 AND verification_run_id = $2 AND instance_cert_id = $3
RETURNING *;

-- name: RecordReplayDuplicateHit :one
UPDATE replay_verification_sessions
SET duplicate_hits = duplicate_hits + 1,
    updated_at = now()
WHERE tenant_id = $1 AND verification_run_id = $2 AND instance_cert_id = $3
RETURNING *;

-- name: RecordReplayUnmatchedHit :one
UPDATE replay_verification_sessions
SET unmatched_hits = unmatched_hits + 1,
    updated_at = now()
WHERE tenant_id = $1 AND verification_run_id = $2 AND instance_cert_id = $3
RETURNING *;

-- name: RecordReplayFallbackAttempt :one
UPDATE replay_verification_sessions
SET fallback_attempts = fallback_attempts + 1,
    updated_at = now()
WHERE tenant_id = $1 AND verification_run_id = $2 AND instance_cert_id = $3
RETURNING *;

-- name: RecordReplayT3Restart :one
UPDATE replay_verification_sessions
SET t3_restarts_observed = t3_restarts_observed + 1,
    updated_at = now()
WHERE tenant_id = $1 AND verification_run_id = $2 AND instance_cert_id = $3
RETURNING *;
