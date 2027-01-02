import { vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { GatewayProvider } from "~/features/model-gateway/api";
import { ProviderEditorSheet } from "~/features/model-gateway/components/ProviderEditorSheet";
import { makeGatewayProvider } from "~/features/model-gateway/components/providerTestFixtures";
import { renderWithQueryClient } from "~/test/render";

export const CREATED_PROVIDER = makeGatewayProvider({
  id: "mgw_tr",
  name: "基元律动",
  upstream_provider: "openai_compatible",
  upstream_base_url: "https://tokenrhythm.studio/v1",
  base_api: "chat",
  chat_base_url: "https://tokenrhythm.studio/v1",
  responses_base_url: "https://tokenrhythm.studio/v1",
  anthropic_base_url: "https://tokenrhythm.studio",
  created_at: "2026-12-05T08:00:00Z",
  updated_at: "2026-12-05T08:00:00Z",
});

export function setupProviderEditorSheet(initial: GatewayProvider | null = null) {
  vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
  vi.spyOn(api.modelGateway, "listAccounts").mockResolvedValue({ items: [] });
  vi.spyOn(api.modelGateway, "listModelCatalogEntries").mockResolvedValue({ items: [] });

  const detect = vi.spyOn(api.modelGateway, "detectProtocols").mockResolvedValue({
    checked_at: "2026-12-05T08:00:00Z",
    results: [
      {
        protocol: "chat",
        base_url: "https://tokenrhythm.studio/v1",
        suggested_base_url: "https://tokenrhythm.studio/v1",
        ok: true,
        status_code: 200,
        latency_ms: 902,
        model: "deepseek-v4.1-flash-1017",
      },
      {
        protocol: "responses",
        base_url: "https://tokenrhythm.studio/v1",
        suggested_base_url: "https://tokenrhythm.studio/v1",
        ok: true,
        status_code: 200,
        latency_ms: 907,
        model: "GLM-5.3-Flash",
      },
      {
        protocol: "anthropic",
        base_url: "https://tokenrhythm.studio",
        suggested_base_url: "https://tokenrhythm.studio",
        ok: true,
        status_code: 200,
        latency_ms: 899,
        model: "deepseek-v4.1-flash-1017",
      },
    ],
  });

  const fetchUpstream = vi.spyOn(api.modelGateway, "fetchUpstreamModels").mockResolvedValue({
    checked_at: "2026-12-05T08:00:00Z",
    items: [
      { id: "deepseek-v4.1-flash-1017", context_tokens: 1_000_000 },
      { id: "GLM-5.3-Flash", context_tokens: 1_000_000 },
    ],
    truncated: false,
  });

  const create = vi.spyOn(api.modelGateway, "createProvider").mockResolvedValue(CREATED_PROVIDER);
  const onClose = vi.fn();
  const onSaved = vi.fn();

  renderWithQueryClient(
    <ProviderEditorSheet tenant="acme" initial={initial} onClose={onClose} onSaved={onSaved} />,
  );
  return { detect, fetchUpstream, create, onClose, onSaved };
}
