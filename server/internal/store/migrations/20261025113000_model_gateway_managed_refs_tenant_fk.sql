-- +goose Up
-- 托管对象引用的操作也按租户约束（多租户发布门，plan-model-gateway-plugins.md §10）：model_gateway_managed_refs.operation_id 原来只引用
-- model_gateway_operations (id)，外键检查不经过 RLS，一个租户的行可以引用另一个租户的操作（删除那个操作时被级联删除）。改为
-- (tenant_id, operation_id) 引用 (tenant_id, id)，与模型网关其他表的外键一致；外键列的索引同时带上 tenant_id。
ALTER TABLE model_gateway_operations ADD CONSTRAINT model_gateway_operations_tenant_id_id_key UNIQUE (tenant_id, id);
ALTER TABLE model_gateway_managed_refs DROP CONSTRAINT model_gateway_managed_refs_operation_id_fkey;
ALTER TABLE model_gateway_managed_refs ADD CONSTRAINT model_gateway_managed_refs_operation_fkey
    FOREIGN KEY (tenant_id, operation_id) REFERENCES model_gateway_operations (tenant_id, id) ON DELETE CASCADE;
DROP INDEX model_gateway_managed_refs_operation;
CREATE INDEX model_gateway_managed_refs_operation ON model_gateway_managed_refs (tenant_id, operation_id);

-- +goose Down
DROP INDEX model_gateway_managed_refs_operation;
CREATE INDEX model_gateway_managed_refs_operation ON model_gateway_managed_refs (operation_id);
ALTER TABLE model_gateway_managed_refs DROP CONSTRAINT model_gateway_managed_refs_operation_fkey;
ALTER TABLE model_gateway_managed_refs ADD CONSTRAINT model_gateway_managed_refs_operation_id_fkey
    FOREIGN KEY (operation_id) REFERENCES model_gateway_operations (id) ON DELETE CASCADE;
ALTER TABLE model_gateway_operations DROP CONSTRAINT model_gateway_operations_tenant_id_id_key;
