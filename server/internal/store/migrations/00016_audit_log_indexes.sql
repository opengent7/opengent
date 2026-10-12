-- +goose Up
-- 审计查询（M1b G5）：按时间倒序游标分页，常用筛选为操作者与资源。
CREATE INDEX audit_logs_created_id ON audit_logs (created_at DESC, id DESC);
CREATE INDEX audit_logs_tenant_actor ON audit_logs (tenant_id, actor_id, created_at DESC);
CREATE INDEX audit_logs_tenant_resource ON audit_logs (tenant_id, resource_type, resource_id, created_at DESC);

-- +goose Down
DROP INDEX audit_logs_tenant_resource;
DROP INDEX audit_logs_tenant_actor;
DROP INDEX audit_logs_created_id;
