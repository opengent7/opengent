import type { GatewayProvider } from "~/features/model-gateway/api";

export function makeGatewayProvider(overrides: Partial<GatewayProvider> = {}): GatewayProvider {
  return {
    id: "mgw_native",
    plugin_key: "opengent",
    conversion: "opengent",
    provider_kind: "native",
    plugin_version: "",
    name: "Native Provider",
    upstream_provider: "anthropic",
    upstream_base_url: "",
    backend_version: "",
    inference_base_url: "",
    inference_key_last4: "",
    management_base_url: "",
    management_key_last4: "",
    external_scope_ref: "",
    management_scope: "none",
    management_identity: "",
    management_result: "",
    status: "active",
    allowed_project_ids: [],
    model_sync: "off",
    fetch_models: true,
    auto_disable_missing: false,
    disable_on_empty_list: false,
    notify_email: false,
    created_at: "2026-10-21T08:00:00Z",
    updated_at: "2026-10-21T08:00:00Z",
    ...overrides,
  };
}
