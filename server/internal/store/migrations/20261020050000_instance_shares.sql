-- +goose Up
-- 只读分享（M6 S1）：实例所有者把实例限时只读分享给同项目成员。复用受控访问的授权表：kind = 'share' 时
-- requester_id 是被分享人，reason 是可选备注，时长最长 7 天，不需要审批。
ALTER TABLE break_glass_grants
    ADD COLUMN kind text NOT NULL DEFAULT 'break_glass' CHECK (kind IN ('break_glass', 'share'));
ALTER TABLE break_glass_grants DROP CONSTRAINT break_glass_grants_reason_check;
ALTER TABLE break_glass_grants DROP CONSTRAINT break_glass_grants_duration_minutes_check;
ALTER TABLE break_glass_grants ADD CONSTRAINT break_glass_grants_reason_check
    CHECK (length(reason) <= 500 AND (kind = 'share' OR length(reason) >= 10));
ALTER TABLE break_glass_grants ADD CONSTRAINT break_glass_grants_duration_minutes_check
    CHECK (duration_minutes >= 15 AND duration_minutes <= CASE WHEN kind = 'share' THEN 10080 ELSE 240 END);
CREATE INDEX break_glass_grants_tenant_kind ON break_glass_grants (tenant_id, kind, created_at DESC);

-- +goose Down
DELETE FROM break_glass_grants WHERE kind = 'share';
DROP INDEX break_glass_grants_tenant_kind;
ALTER TABLE break_glass_grants DROP CONSTRAINT break_glass_grants_reason_check;
ALTER TABLE break_glass_grants DROP CONSTRAINT break_glass_grants_duration_minutes_check;
ALTER TABLE break_glass_grants ADD CONSTRAINT break_glass_grants_reason_check CHECK (length(reason) BETWEEN 10 AND 500);
ALTER TABLE break_glass_grants ADD CONSTRAINT break_glass_grants_duration_minutes_check CHECK (duration_minutes BETWEEN 15 AND 240);
ALTER TABLE break_glass_grants DROP COLUMN kind;
