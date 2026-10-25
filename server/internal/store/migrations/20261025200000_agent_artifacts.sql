-- +goose Up
-- Agent Package（制品）分发的数据模型（PRD §9.3，plan-execution-runtime.md 6.1，待确认第 243–252 项）。
--
-- 1. agent_artifacts：每个 Agent 版本 × 平台一份制品（tar.gz，按 SHA-256 内容寻址存放在对象存储
--    platform/agent-artifacts/sha256/<hex>.tar.gz）。平台级资源，与 agent_versions 一样没有 tenant_id、不启用 RLS，
--    service 只允许超级管理员写入。状态：pending（等待拉取）→ fetching（任务持有租约）→ ready / failed；手动上传直接写 ready。
--    attempts 与 lease_until 供拉取任务领取与重试（租约过期的 fetching 视为可重新领取）。
-- 2. agent_definitions.source.entry：制品入口模板（{platform} 替换为 linux-x64 / linux-arm64）。Claude Code 与 OpenCode 的
--    npm 主包只带占位命令，由 postinstall 把平台包中的原生二进制复制过去；拉取不执行安装脚本，因此入口直接指向平台包。
--    Codex 主包的 bin/codex.js 会自行找到平台包，使用默认入口（主包 bin 中与 executable 同名的命令）。
CREATE TABLE agent_artifacts (
    id               text PRIMARY KEY,
    agent_version_id text NOT NULL REFERENCES agent_versions (id) ON DELETE CASCADE,
    platform         text NOT NULL CHECK (platform IN ('linux-x64', 'linux-arm64')),
    status           text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'fetching', 'ready', 'failed')),
    source           text NOT NULL CHECK (source IN ('fetch', 'upload')),
    sha256           text NOT NULL DEFAULT '' CHECK (sha256 = '' OR sha256 ~ '^[0-9a-f]{64}$'),
    size_bytes       bigint NOT NULL DEFAULT 0 CHECK (size_bytes >= 0),
    entry            text NOT NULL DEFAULT '',
    error            text NOT NULL DEFAULT '',
    attempts         integer NOT NULL DEFAULT 0,
    lease_until      timestamptz,
    requested_by     text REFERENCES users (id) ON DELETE SET NULL,
    ready_at         timestamptz,
    created_at       timestamptz NOT NULL DEFAULT now(),
    updated_at       timestamptz NOT NULL DEFAULT now(),
    UNIQUE (agent_version_id, platform),
    CHECK (status <> 'ready' OR (sha256 <> '' AND entry <> ''))
);
CREATE INDEX agent_artifacts_requested_by ON agent_artifacts (requested_by);
CREATE INDEX agent_artifacts_queue ON agent_artifacts (updated_at) WHERE status IN ('pending', 'fetching');

UPDATE agent_definitions SET source = source || '{"entry": "node_modules/@anthropic-ai/claude-code-{platform}/claude"}'::jsonb
WHERE key = 'claude-code' AND kind = 'builtin' AND NOT source ? 'entry';
UPDATE agent_definitions SET source = source || '{"entry": "node_modules/opencode-{platform}/bin/opencode"}'::jsonb
WHERE key = 'opencode' AND kind = 'builtin' AND NOT source ? 'entry';

-- +goose Down
UPDATE agent_definitions SET source = source - 'entry' WHERE key IN ('claude-code', 'opencode') AND kind = 'builtin';
DROP TABLE agent_artifacts;
