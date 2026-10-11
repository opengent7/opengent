-- +goose Up
-- 邀请（M1a 任务 A7）：同一租户内同一邮箱最多一个待接受的邀请；重新邀请时先吊销旧邀请。
CREATE UNIQUE INDEX tenant_invitations_pending_email
    ON tenant_invitations (tenant_id, lower(email))
    WHERE accepted_at IS NULL AND revoked_at IS NULL;

-- +goose Down
DROP INDEX tenant_invitations_pending_email;
