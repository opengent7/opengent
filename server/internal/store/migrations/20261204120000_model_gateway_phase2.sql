-- +goose Up
-- 模型网关 Phase 2（D-122）：
--   1. 新增错误分类 `loop_detected`（租户开启 loop_guard 检测到模型死循环并主动中止回复时写入，已消耗 Token 正常入账）。
--   2. D-076 白名单追加 `web_search_requests`（上游原生服务端网页搜索请求次数 `usage.server_tool_use.web_search_requests`），
--      进入终态事件、尝试用量事件与小时汇总。

ALTER TABLE llm_usage_events DROP CONSTRAINT llm_usage_events_error_class_check;
ALTER TABLE llm_usage_events ADD CONSTRAINT llm_usage_events_error_class_check CHECK (error_class IN (
    'none', 'denied', 'bad_request', 'upstream_http', 'upstream_unreachable', 'upstream_stream',
    'client_aborted', 'internal', 'plugin_disabled', 'loop_detected'
));

ALTER TABLE llm_attempts DROP CONSTRAINT llm_attempts_error_class_check;
ALTER TABLE llm_attempts ADD CONSTRAINT llm_attempts_error_class_check CHECK (error_class IN (
    'none', 'denied', 'bad_request', 'upstream_http', 'upstream_unreachable', 'upstream_stream',
    'client_aborted', 'internal', 'loop_detected'
));

ALTER TABLE llm_attempt_usage_events DROP CONSTRAINT llm_attempt_usage_events_error_class_check;
ALTER TABLE llm_attempt_usage_events ADD CONSTRAINT llm_attempt_usage_events_error_class_check CHECK (error_class IN (
    'none', 'bad_request', 'upstream_http', 'upstream_unreachable', 'upstream_stream',
    'client_aborted', 'internal', 'loop_detected'
));

ALTER TABLE llm_usage_events
    ADD COLUMN web_search_requests bigint CHECK (web_search_requests >= 0);

ALTER TABLE llm_attempt_usage_events
    ADD COLUMN web_search_requests bigint CHECK (web_search_requests >= 0);

ALTER TABLE llm_usage_hourly
    ADD COLUMN web_search_requests bigint NOT NULL DEFAULT 0 CHECK (web_search_requests >= 0);

-- +goose Down
ALTER TABLE llm_usage_hourly DROP COLUMN web_search_requests;
ALTER TABLE llm_attempt_usage_events DROP COLUMN web_search_requests;
ALTER TABLE llm_usage_events DROP COLUMN web_search_requests;

UPDATE llm_attempt_usage_events SET error_class = 'upstream_stream' WHERE error_class = 'loop_detected';
ALTER TABLE llm_attempt_usage_events DROP CONSTRAINT llm_attempt_usage_events_error_class_check;
ALTER TABLE llm_attempt_usage_events ADD CONSTRAINT llm_attempt_usage_events_error_class_check CHECK (error_class IN (
    'none', 'bad_request', 'upstream_http', 'upstream_unreachable', 'upstream_stream', 'client_aborted', 'internal'
));

UPDATE llm_attempts SET error_class = 'upstream_stream' WHERE error_class = 'loop_detected';
ALTER TABLE llm_attempts DROP CONSTRAINT llm_attempts_error_class_check;
ALTER TABLE llm_attempts ADD CONSTRAINT llm_attempts_error_class_check CHECK (error_class IN (
    'none', 'denied', 'bad_request', 'upstream_http', 'upstream_unreachable', 'upstream_stream', 'client_aborted', 'internal'
));

UPDATE llm_usage_events SET error_class = 'upstream_stream' WHERE error_class = 'loop_detected';
ALTER TABLE llm_usage_events DROP CONSTRAINT llm_usage_events_error_class_check;
ALTER TABLE llm_usage_events ADD CONSTRAINT llm_usage_events_error_class_check CHECK (error_class IN (
    'none', 'denied', 'bad_request', 'upstream_http', 'upstream_unreachable', 'upstream_stream',
    'client_aborted', 'internal', 'plugin_disabled'
));
