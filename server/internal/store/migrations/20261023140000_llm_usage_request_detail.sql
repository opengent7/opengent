-- +goose Up
-- LLM 请求明细（M6 L，产品负责人 2026-10-23）：终态事件补充首字节耗时与客户端协议，用于请求明细的"首字""速度"与"应用"列。
-- first_byte_ms：从 Gateway 收到请求到向实例写出首个字节（状态行或正文）的毫秒数，与 latency_ms 同一起点；只计时，不读正文。
--   没有向实例写出上游响应（拒绝、上游不可达、模型网关未调用上游）时为空。旧事件为空，查询时回退到最后一条尝试
--   （llm_attempts.first_byte_ms）。
-- client_protocol：实例内 Agent 使用的客户端协议（anthropic / responses / chat）。模型网关路径取自 `/m/{protocol}`，代换路径
--   取自请求路径（messages / responses / chat_completions），无法判断（models、embeddings 等）时为空。
-- 向前兼容：只加可空列；上一版本的写入不写这两列（为空）。事件表只追加（应用账号没有 UPDATE 权限），不回填。
ALTER TABLE llm_usage_events
    ADD COLUMN first_byte_ms bigint CHECK (first_byte_ms >= 0),
    ADD COLUMN client_protocol text CHECK (client_protocol IN ('anthropic', 'responses', 'chat'));
-- 成员查看本人的请求明细、按成员筛选时使用。
CREATE INDEX llm_usage_events_tenant_user_occurred ON llm_usage_events (tenant_id, user_id, occurred_at);

-- +goose Down
DROP INDEX llm_usage_events_tenant_user_occurred;
ALTER TABLE llm_usage_events
    DROP COLUMN client_protocol,
    DROP COLUMN first_byte_ms;
