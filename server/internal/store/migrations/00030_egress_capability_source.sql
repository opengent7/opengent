-- +goose Up
-- 确认 MCP Server 或 Agent 插件需要的远程域名时添加的出站规则（M1b S3，需求文档 §9.8、§8.6.7）。
ALTER TABLE egress_rules DROP CONSTRAINT egress_rules_source_check;
ALTER TABLE egress_rules ADD CONSTRAINT egress_rules_source_check CHECK (source IN ('manual', 'request', 'capability'));

-- +goose Down
UPDATE egress_rules SET source = 'manual' WHERE source = 'capability';
ALTER TABLE egress_rules DROP CONSTRAINT egress_rules_source_check;
ALTER TABLE egress_rules ADD CONSTRAINT egress_rules_source_check CHECK (source IN ('manual', 'request'));
