-- +goose Up
-- 绑定 Gateway 票据用途（instance / preview）与预览端口，防止预览票据与实例票据或不同端口之间混用。
ALTER TABLE gateway_tickets
  ADD COLUMN purpose text NOT NULL DEFAULT 'instance',
  ADD COLUMN port integer NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE gateway_tickets
  DROP COLUMN port,
  DROP COLUMN purpose;
