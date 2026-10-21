-- +goose Up
-- 模型网关路径（`/m/{protocol}/…`，M6 L 阶段 1，D-077）的请求在账本中记为 protocol_path = 'model_gateway'。只放宽
-- CHECK，旧版本写入的取值都仍然合法（向前兼容一个版本）。
ALTER TABLE llm_usage_events DROP CONSTRAINT llm_usage_events_protocol_path_check;
ALTER TABLE llm_usage_events ADD CONSTRAINT llm_usage_events_protocol_path_check
    CHECK (protocol_path IN ('messages', 'chat_completions', 'responses', 'models', 'embeddings', 'other', 'model_gateway'));

-- +goose Down
-- 回退前把新取值归入 other（迁移以表所有者执行，不受应用角色的只追加限制）。
UPDATE llm_usage_events SET protocol_path = 'other' WHERE protocol_path = 'model_gateway';
ALTER TABLE llm_usage_events DROP CONSTRAINT llm_usage_events_protocol_path_check;
ALTER TABLE llm_usage_events ADD CONSTRAINT llm_usage_events_protocol_path_check
    CHECK (protocol_path IN ('messages', 'chat_completions', 'responses', 'models', 'embeddings', 'other'));
