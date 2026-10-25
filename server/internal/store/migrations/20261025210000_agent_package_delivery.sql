-- +goose Up
-- Agent 制品的下发（PRD §9.5、§9.7，plan-execution-runtime.md 6.1，待确认第 243、249、252 项）。
--
-- 1. platform_settings.agent_packages（jsonb，缺省键取默认值）：cli_source = image（默认，沿用 Runtime 镜像预装的 CLI）|
--    package（实例启动、唤醒、重启时挂载解析出的制品）；auto_fetch_on_publish（默认 false）：发布版本时没有就绪制品则自动拉取。
-- 2. tenant_agents.channel：租户为内置 Agent 选择的默认通道（stable 默认 / beta），没有固定版本时取该通道最新发布的版本。
--    只在 cli_source = package 时影响实例；ACP Agent 仍跟随 stable（M6 A1 的语义不变）。
-- 3. Runtime 能力 agent-packages：镜像中 Claude Code 与 Codex 的包装脚本支持制品（OPENGENT_AGENT_HOME_<KEY>）。
ALTER TABLE runtime_versions DROP CONSTRAINT runtime_versions_features_check;
ALTER TABLE runtime_versions ADD CONSTRAINT runtime_versions_features_check
    CHECK (features <@ ARRAY['trusted_issuer', 'mcp_assertion', 'acp:qwen-code', 'ide:code-server', 'agent-packages']::text[]);
ALTER TABLE platform_settings ADD COLUMN agent_packages jsonb NOT NULL DEFAULT '{}'::jsonb;
ALTER TABLE tenant_agents ADD COLUMN channel text NOT NULL DEFAULT 'stable' CHECK (channel IN ('stable', 'beta'));

-- +goose Down
UPDATE runtime_versions SET features = array_remove(features, 'agent-packages');
ALTER TABLE runtime_versions DROP CONSTRAINT runtime_versions_features_check;
ALTER TABLE runtime_versions ADD CONSTRAINT runtime_versions_features_check
    CHECK (features <@ ARRAY['trusted_issuer', 'mcp_assertion', 'acp:qwen-code', 'ide:code-server']::text[]);
ALTER TABLE tenant_agents DROP COLUMN channel;
ALTER TABLE platform_settings DROP COLUMN agent_packages;
