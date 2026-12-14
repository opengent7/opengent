// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { GatewayProvider, RouteGroup } from "~/features/model-gateway/api";
import { autoPublishRouteGroupsForProvider } from "~/features/model-gateway/autoPublishRoutes";

afterEach(() => vi.restoreAllMocks());

const PROVIDER: GatewayProvider = {
  id: "mgw_p1",
  plugin_key: "opengent",
  conversion: "opengent",
  provider_kind: "native",
  plugin_version: "",
  name: "DeepSeek",
  upstream_provider: "openai_compatible",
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
  allowed_project_ids: ["prj_1"],
  model_sync: "off",
  fetch_models: true,
  auto_disable_missing: false,
  disable_on_empty_list: false,
  notify_email: false,
  created_at: "2026-12-07T00:00:00Z",
  updated_at: "2026-12-07T00:00:00Z",
};

const EXISTING_GROUP: RouteGroup = {
  id: "mrg_existing",
  name: "deepseek-chat",
  model_slug: "deepseek-chat",
  description: "",
  strategy: "weighted",
  status: "published",
  draft_version: 2,
  published_revision_id: "mrr_1",
  has_unpublished_changes: false,
  members: [
    {
      id: "mrm_old",
      provider_id: "mgw_other",
      backend_model: "deepseek-chat",
      backend_route_ref: "",
      protocol: "chat",
      priority: 0,
      weight: 2,
      enabled: true,
    },
  ],
  allowed_project_ids: ["prj_1"],
  created_at: "2026-12-07T00:00:00Z",
  updated_at: "2026-12-07T00:00:00Z",
};

describe("autoPublishRouteGroupsForProvider", () => {
  it("atomically creates and merges compatible published groups while preferring native protocols", async () => {
    vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({ items: [EXISTING_GROUP] });
    const create = vi.spyOn(api.modelRouteGroups, "create").mockResolvedValue({
      ...EXISTING_GROUP,
      id: "mrg_new",
      name: "Claude Sonnet",
      model_slug: "claude-sonnet",
      strategy: "order",
      draft_version: 2,
    });
    const update = vi.spyOn(api.modelRouteGroups, "update").mockResolvedValue({
      ...EXISTING_GROUP,
      draft_version: 4,
    });

    const summary = await autoPublishRouteGroupsForProvider("acme", PROVIDER, [
      { backendModel: "deepseek-chat", modelSlug: "deepseek-chat", protocol: "chat" },
      {
        backendModel: "claude-sonnet-5",
        modelSlug: "claude-sonnet",
        displayName: "Claude Sonnet",
        protocol: "chat",
        protocols: ["chat", "anthropic"],
      },
    ]);

    expect(summary).toEqual({
      created: 1,
      updated: 1,
      skipped: 0,
      skippedDraftsOrScope: 0,
      failed: [],
    });
    expect(update).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      path: { route_group: "mrg_existing" },
      body: {
        expected_version: 2,
        publish: true,
        members: expect.arrayContaining([
          expect.objectContaining({ id: "mrm_old", provider_id: "mgw_other", weight: 2 }),
          expect.objectContaining({ provider_id: "mgw_p1", backend_model: "deepseek-chat" }),
        ]),
      },
    });
    expect(create).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      body: expect.objectContaining({
        name: "Claude Sonnet",
        model_slug: "claude-sonnet",
        strategy: "order",
        publish: true,
        allowed_project_ids: ["prj_1"],
        members: [
          expect.objectContaining({
            provider_id: "mgw_p1",
            backend_model: "claude-sonnet-5",
            protocol: "anthropic",
          }),
        ],
      }),
    });
  });

  it("skips groups with pending drafts or narrower provider project scope without mutating them", async () => {
    vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({
      items: [
        {
          ...EXISTING_GROUP,
          id: "mrg_dirty",
          model_slug: "dirty-model",
          has_unpublished_changes: true,
        },
        { ...EXISTING_GROUP, id: "mrg_wide", model_slug: "wide-model", allowed_project_ids: [] },
      ],
    });
    const update = vi.spyOn(api.modelRouteGroups, "update");

    const summary = await autoPublishRouteGroupsForProvider("acme", PROVIDER, [
      { backendModel: "dirty-model", modelSlug: "dirty-model", protocol: "chat" },
      { backendModel: "wide-model", modelSlug: "wide-model", protocol: "chat" },
    ]);

    expect(summary).toEqual({
      created: 0,
      updated: 0,
      skipped: 0,
      skippedDraftsOrScope: 2,
      failed: [],
    });
    expect(update).not.toHaveBeenCalled();
  });
});
