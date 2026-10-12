-- +goose Up
-- 用户偏好（M1b G6，需求文档 §10.4）：users.preferences 保存明暗模式与色彩主题；记录最后修改时间，
-- 桌面端据此与本机偏好按"最后一次修改"同步。
ALTER TABLE users ADD COLUMN preferences_updated_at timestamptz;

-- +goose Down
ALTER TABLE users DROP COLUMN preferences_updated_at;
