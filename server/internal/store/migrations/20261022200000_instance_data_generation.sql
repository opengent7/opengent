-- +goose Up
-- D-079：无法备份当前数据的重建（沙箱 Failed 且不可读取）换用新一组持久卷，旧卷保持不动供人工找回。
-- data_generation 选择实例当前使用的卷组；0 为最初的卷（卷名与旧版本相同）。
ALTER TABLE agent_instances ADD COLUMN data_generation integer NOT NULL DEFAULT 0
    CHECK (data_generation >= 0);

-- +goose Down
ALTER TABLE agent_instances DROP COLUMN data_generation;
