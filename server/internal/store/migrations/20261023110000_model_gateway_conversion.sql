-- +goose Up
-- 连接级协议转换位置（产品决策 2026-10-22）：外部后端可在自身声明支持客户端协议时直接转换。
ALTER TABLE model_gateway_providers
    ADD COLUMN conversion text NOT NULL DEFAULT 'opengent';

ALTER TABLE model_gateway_providers
    ADD CONSTRAINT model_gateway_providers_conversion_check
    CHECK (conversion IN ('opengent', 'backend'));

ALTER TABLE model_gateway_providers
    ADD CONSTRAINT model_gateway_providers_native_conversion_check
    CHECK (provider_kind <> 'native' OR conversion = 'opengent');

-- +goose Down
ALTER TABLE model_gateway_providers DROP CONSTRAINT model_gateway_providers_native_conversion_check;
ALTER TABLE model_gateway_providers DROP CONSTRAINT model_gateway_providers_conversion_check;
ALTER TABLE model_gateway_providers DROP COLUMN conversion;
