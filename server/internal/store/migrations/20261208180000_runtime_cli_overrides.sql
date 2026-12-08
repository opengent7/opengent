-- +goose Up
-- 通道 C 通用 CLI 覆盖版本表（D-131 Phase 3）：支持全执行目标（Docker/SSH/K8s/全部沙箱）的应急热修复与长尾 CLI 覆盖，
-- 取代仅支持 Docker/SSH 的通道 B（agent-packages）。平台级目录表，无 tenant_id。
CREATE TABLE runtime_cli_overrides (
    id             text        PRIMARY KEY,
    driver         text        NOT NULL,
    version        text        NOT NULL,
    packages       jsonb       NOT NULL,
    status         text        NOT NULL DEFAULT 'published' CHECK (status IN ('published', 'blocked')),
    blocked_reason text        NOT NULL DEFAULT '',
    created_by     text        REFERENCES users(id) ON DELETE SET NULL,
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now(),
    UNIQUE (driver, version)
);
CREATE INDEX idx_runtime_cli_overrides_driver_status ON runtime_cli_overrides (driver, status, created_at DESC, id DESC);

-- +goose Down
DROP TABLE runtime_cli_overrides;
