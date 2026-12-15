-- +goose Up
-- 补齐 Antigravity CLI 官方二进制发布清单来源，启用 D-146 上游自动发现、手动同步与冷却期自动发布。
-- 纯 jsonb 字段补充，与上一版本控制面完全向前兼容。
UPDATE agent_definitions
SET source = jsonb_set(coalesce(source, '{}'::jsonb), '{manifest}', '"antigravity"'::jsonb, true),
    updated_at = now()
WHERE key = 'antigravity' AND kind = 'builtin' AND coalesce(source->>'manifest', '') = '';

-- +goose Down
UPDATE agent_definitions
SET source = source - 'manifest',
    updated_at = now()
WHERE key = 'antigravity' AND kind = 'builtin' AND source->>'manifest' = 'antigravity';
