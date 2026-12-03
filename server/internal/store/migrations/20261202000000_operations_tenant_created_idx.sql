-- +goose Up
-- 租户级操作记录列表（GET /operations）按创建时间与 ID 倒序游标分页。
CREATE INDEX operations_tenant_created ON operations (tenant_id, created_at DESC, id DESC);

-- +goose Down
DROP INDEX operations_tenant_created;
