-- +goose Up
-- 初始迁移：只记录结构版本信息；业务表从 A2 任务开始添加。
CREATE TABLE schema_info (
    key        text PRIMARY KEY,
    value      text NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE schema_info;
