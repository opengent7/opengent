-- +goose Up
-- 唤醒耗时样本（客户端融合方案 6.13 W2）：成功的 wake 操作记录当次所在目标与唤醒方式；等待过容量的操作不作为样本。
-- 历史行 target_id / wake_kind 为空，不参与估计。向前兼容：新列可空或有默认值，上一版本按列名读写不受影响。
ALTER TABLE operations
    ADD COLUMN target_id text,
    ADD COLUMN wake_kind text CHECK (wake_kind IN ('warm', 'cold')),
    ADD COLUMN capacity_waited boolean NOT NULL DEFAULT false;

-- 容量等待在数据库层锁存：任何版本写入非空 waiting_reason 都会置位 capacity_waited（滚动升级期间旧版本 worker 的
-- SetOperationWaiting 不认识这一列），之后不复位。
-- +goose StatementBegin
CREATE FUNCTION og_operation_capacity_waited() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.waiting_reason <> '' THEN
        NEW.capacity_waited := true;
    ELSIF OLD.capacity_waited THEN
        NEW.capacity_waited := true;
    END IF;
    RETURN NEW;
END
$$;
-- +goose StatementEnd
CREATE TRIGGER operations_capacity_waited BEFORE UPDATE ON operations
    FOR EACH ROW EXECUTE FUNCTION og_operation_capacity_waited();

CREATE INDEX operations_wake_samples_idx ON operations (tenant_id, target_id, wake_kind, finished_at DESC)
    WHERE type = 'wake' AND status = 'succeeded' AND capacity_waited = false AND target_id IS NOT NULL AND wake_kind IS NOT NULL;

-- +goose Down
DROP TRIGGER IF EXISTS operations_capacity_waited ON operations;
DROP FUNCTION IF EXISTS og_operation_capacity_waited();
DROP INDEX IF EXISTS operations_wake_samples_idx;
ALTER TABLE operations
    DROP COLUMN IF EXISTS capacity_waited,
    DROP COLUMN IF EXISTS wake_kind,
    DROP COLUMN IF EXISTS target_id;
