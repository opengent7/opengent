-- +goose Up
-- Agent 目录与 Runtime 版本（M1a 任务 B7，需求文档 §9）。平台级资源，不属于任何租户，因此没有 tenant_id 与 RLS。
-- M1a 中 Agent CLI 预装在 Runtime 镜像里，这里只记录版本；制品（Package）与对象存储在 M1b / M2。

CREATE TABLE agent_definitions (
    id                 text PRIMARY KEY,
    key                text NOT NULL UNIQUE CHECK (key ~ '^[a-z0-9][a-z0-9-]{0,62}$'),
    display_name       text NOT NULL,
    t3_provider        text NOT NULL,
    source             jsonb NOT NULL DEFAULT '{}',
    install_template   text NOT NULL DEFAULT '',
    executable         text NOT NULL,
    env_requirements   text[] NOT NULL DEFAULT '{}',
    auth_methods       text[] NOT NULL DEFAULT '{api_key}',
    enabled_by_default boolean NOT NULL DEFAULT false,
    created_at         timestamptz NOT NULL DEFAULT now(),
    updated_at         timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE agent_versions (
    id                 text PRIMARY KEY,
    agent_id           text NOT NULL REFERENCES agent_definitions (id) ON DELETE CASCADE,
    version            text NOT NULL,
    status             text NOT NULL DEFAULT 'discovered'
                       CHECK (status IN ('discovered', 'testing', 'verified', 'published', 'deprecated', 'blocked')),
    channel            text CHECK (channel IN ('stable', 'beta')),
    packages           jsonb NOT NULL DEFAULT '[]',
    compatible_runtime text NOT NULL DEFAULT '',
    verification       jsonb NOT NULL DEFAULT '{}',
    released_at        timestamptz,
    blocked_reason     text NOT NULL DEFAULT '',
    created_at         timestamptz NOT NULL DEFAULT now(),
    updated_at         timestamptz NOT NULL DEFAULT now(),
    UNIQUE (agent_id, version)
);

CREATE TABLE runtime_versions (
    id                    text PRIMARY KEY,
    version               text NOT NULL UNIQUE,
    -- 固定 digest 的镜像引用，例如 registry.example.com/opengent/runtime@sha256:…（需求文档 §9.6）。
    image_ref             text NOT NULL CHECK (image_ref ~ '^[^@[:space:]]+@sha256:[0-9a-f]{64}$'),
    t3_version            text NOT NULL,
    runtime_agent_version text NOT NULL DEFAULT '',
    min_client_version    text NOT NULL DEFAULT '',
    agent_constraints     jsonb NOT NULL DEFAULT '{}',
    status                text NOT NULL DEFAULT 'testing'
                          CHECK (status IN ('testing', 'published', 'deprecated', 'blocked')),
    is_default            boolean NOT NULL DEFAULT false,
    blocked_reason        text NOT NULL DEFAULT '',
    created_at            timestamptz NOT NULL DEFAULT now(),
    updated_at            timestamptz NOT NULL DEFAULT now(),
    CHECK (NOT is_default OR status = 'published')
);
CREATE UNIQUE INDEX runtime_versions_single_default ON runtime_versions (is_default) WHERE is_default;

-- 内置预设（需求文档 §9.2，P0）。
INSERT INTO agent_definitions (id, key, display_name, t3_provider, source, executable, env_requirements, enabled_by_default) VALUES
    ('agt_claude_code', 'claude-code', 'Claude Code', 'claude',   '{"npm": "@anthropic-ai/claude-code"}', 'claude',       '{ANTHROPIC_API_KEY}', true),
    ('agt_codex',       'codex',       'Codex',       'codex',    '{"npm": "@openai/codex"}',             'codex',        '{OPENAI_API_KEY}',    true),
    ('agt_opencode',    'opencode',    'OpenCode',    'opencode', '{"npm": "opencode-ai"}',               'opencode',     '{}',                  false),
    ('agt_cursor',      'cursor',      'Cursor CLI',  'cursor',   '{"url": "https://cursor.com/install"}', 'cursor-agent', '{CURSOR_API_KEY}',    false);

-- +goose Down
DROP TABLE runtime_versions;
DROP TABLE agent_versions;
DROP TABLE agent_definitions;
