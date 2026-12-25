-- +goose Up
ALTER TABLE custom_image_builds ADD COLUMN verification_exempt boolean NOT NULL DEFAULT false;

CREATE INDEX custom_image_builds_runtime_image ON custom_image_builds (tenant_id, runtime_version_id, image_ref);
CREATE INDEX agent_instances_sandbox_image ON agent_instances (tenant_id, sandbox_runtime_version_id, sandbox_image)
    WHERE sandbox_image IS NOT NULL AND state <> 'purged';

-- 保留历史构建和验证报告，只向使用镜像的入口提供当前代次的有效构建。
CREATE VIEW usable_custom_image_builds WITH (security_invoker = true) AS
SELECT b.tenant_id, b.id, rv.status AS runtime_status, rv.created_at AS runtime_created_at
FROM custom_image_builds b
JOIN runtime_versions rv ON rv.id = b.runtime_version_id
-- 旧版复用发生在扫描通过或豁免时。审计与门禁在同一事务写入，补打标签不改变判定时点。
-- 兼容缺失审计的历史数据，以及滚动升级期间旧服务写入的无 ID 记录。
CROSS JOIN LATERAL (
    SELECT (
        SELECT a.created_at FROM audit_logs a
        WHERE a.tenant_id = b.tenant_id AND a.resource_type = 'custom_image_build' AND a.resource_id = b.id
          AND a.actor_type = 'system' AND a.actor_id = 'image-build' AND a.action = 'gateCustomImageBuild'
          AND a.result = 'success' AND a.params_digest->>'status' = 'succeeded'
          AND a.params_digest->>'verification_status' = 'skipped'
        ORDER BY a.created_at LIMIT 1
    ) AS audited_at,
    CASE WHEN b.scan_status = 'waived' AND b.scan_waiver->>'at' ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}([.][0-9]{1,9})?Z$'
              AND pg_input_is_valid(b.scan_waiver->>'at', 'timestamptz')
         THEN (b.scan_waiver->>'at')::timestamptz END AS waived_at
) gate
WHERE b.status = 'succeeded' AND b.image_ref <> ''
  AND (
    (b.verification_status = 'skipped' AND b.verification_id IS NULL AND (
        b.verification_exempt OR b.trigger IN ('runtime_published', 'runtime_blocked')
        -- 旧版首验复用不记 ID，且可能跨 Runtime。无历史首验来源才可直接视作豁免。
        -- 旧豁免只记整秒，排除这秒内所有可能的先验，复用则要求证明明确早于门禁。
        OR NOT EXISTS (
            SELECT 1 FROM custom_image_builds prior
            LEFT JOIN runtime_verifications proof ON proof.id = prior.verification_id AND proof.custom_image_build_id = prior.id
            WHERE prior.tenant_id = b.tenant_id AND prior.custom_image_id = b.custom_image_id
              AND prior.revision = b.revision AND prior.verification_status = 'passed'
              AND coalesce(proof.finished_at, prior.created_at) <= coalesce(gate.audited_at, greatest(b.created_at, b.finished_at, b.scanned_at,
                  CASE WHEN b.scan_status = 'waived' AND gate.waived_at IS NULL THEN 'infinity'::timestamptz
                       WHEN length(b.scan_waiver->>'at') = 20 THEN gate.waived_at + interval '999999 microseconds'
                       ELSE gate.waived_at END))
        )
    ))
    OR EXISTS (
        SELECT 1 FROM runtime_verifications v
        JOIN custom_image_builds source ON source.id = v.custom_image_build_id
        WHERE (v.id = b.verification_id OR (
            b.verification_status = 'skipped' AND b.verification_id IS NULL
            AND v.finished_at <= coalesce(gate.audited_at, greatest(b.created_at, b.finished_at, b.scanned_at, gate.waived_at))
        ))
          AND v.status = 'passed'
          AND v.tenant_id = b.tenant_id AND v.runtime_version_id = rv.id
          AND v.metadata_revision = rv.metadata_revision
          AND source.tenant_id = b.tenant_id AND source.custom_image_id = b.custom_image_id
          AND source.revision = b.revision AND source.runtime_version_id = rv.id
          AND source.verification_id = v.id AND source.verification_status = 'passed'
          AND ((b.verification_status = 'passed' AND source.id = b.id)
            OR (b.verification_status = 'skipped' AND source.id <> b.id))
    )
  );
GRANT SELECT ON usable_custom_image_builds TO opengent_app;

-- +goose Down
DROP VIEW usable_custom_image_builds;
DROP INDEX agent_instances_sandbox_image;
DROP INDEX custom_image_builds_runtime_image;
ALTER TABLE custom_image_builds DROP COLUMN verification_exempt;
