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

  it("paginates existing route groups with page_size 200, forwards AbortSignal, and bounds writes to concurrency 6", async () => {
    const ac = new AbortController();
    const listSpy = vi
      .spyOn(api.modelRouteGroups, "list")
      .mockResolvedValue({ items: [EXISTING_GROUP] });

    let inFlight = 0;
    let maxInFlight = 0;
    const createSpy = vi
      .spyOn(api.modelRouteGroups, "create")
      .mockImplementation(async ({ body }) => {
        inFlight += 1;
        maxInFlight = Math.max(maxInFlight, inFlight);
        await new Promise((r) => setTimeout(r, 8));
        inFlight -= 1;
        return {
          ...EXISTING_GROUP,
          id: `mrg_${body.model_slug}`,
          model_slug: body.model_slug,
        };
      });
    const updateSpy = vi.spyOn(api.modelRouteGroups, "update").mockResolvedValue({
      ...EXISTING_GROUP,
      draft_version: 3,
    });

    const targets = [
      { backendModel: "deepseek-chat", modelSlug: "deepseek-chat", protocol: "chat" as const },
      ...Array.from({ length: 14 }, (_, i) => ({
        backendModel: `model-${i}`,
        modelSlug: `model-${i}`,
        protocol: "chat" as const,
      })),
    ];

    const summary = await autoPublishRouteGroupsForProvider("acme", PROVIDER, targets, ac.signal);

    expect(listSpy).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      query: { page_size: 200, page_token: undefined },
      signal: ac.signal,
    });
    expect(updateSpy).toHaveBeenCalledWith(expect.objectContaining({ signal: ac.signal }));
    expect(createSpy).toHaveBeenCalledWith(expect.objectContaining({ signal: ac.signal }));
    expect(maxInFlight).toBe(6);
    expect(summary).toEqual({
      created: 14,
      updated: 1,
      skipped: 0,
      skippedDraftsOrScope: 0,
      failed: [],
    });
  });

  it("serializes duplicate slugs cleanly while preserving deterministic failure order across concurrent slugs", async () => {
    vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({ items: [] });

    const createdGroup: RouteGroup = {
      ...EXISTING_GROUP,
      id: "mrg_shared",
      model_slug: "shared-slug",
      draft_version: 1,
      members: [
        {
          id: "mrm_1",
          provider_id: PROVIDER.id,
          backend_model: "shared-a",
          backend_route_ref: "",
          protocol: "chat",
          priority: 0,
          weight: 1,
          enabled: true,
        },
      ],
    };

    const createSpy = vi
      .spyOn(api.modelRouteGroups, "create")
      .mockImplementation(async ({ body }) => {
        if (body.model_slug === "fail-early") {
          await new Promise((r) => setTimeout(r, 15));
          throw new Error("boom-early");
        }
        if (body.model_slug === "fail-late") {
          await new Promise((r) => setTimeout(r, 2));
          throw new Error("boom-late");
        }
        return createdGroup;
      });
    const updateSpy = vi.spyOn(api.modelRouteGroups, "update").mockResolvedValue({
      ...createdGroup,
      draft_version: 2,
    });

    const summary = await autoPublishRouteGroupsForProvider("acme", PROVIDER, [
      { backendModel: "fail-early", modelSlug: "fail-early", protocol: "chat" },
      { backendModel: "shared-a", modelSlug: "shared-slug", protocol: "chat" },
      { backendModel: "shared-b", modelSlug: "shared-slug", protocol: "responses" },
      { backendModel: "fail-late", modelSlug: "fail-late", protocol: "chat" },
    ]);

    expect(createSpy).toHaveBeenCalledTimes(3);
    expect(updateSpy).toHaveBeenCalledTimes(1);
    expect(summary.created).toBe(1);
    expect(summary.updated).toBe(1);
    expect(summary.failed.map((f) => f.model)).toEqual(["fail-early", "fail-late"]);
  });

  it("propagates AbortError when signal aborts instead of swallowing it into summary.failed", async () => {
    const ac = new AbortController();
    vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelRouteGroups, "create").mockImplementation(async ({ signal }) => {
      ac.abort();
      signal?.throwIfAborted();
      return EXISTING_GROUP;
    });

    await expect(
      autoPublishRouteGroupsForProvider(
        "acme",
        PROVIDER,
        [{ backendModel: "m1", modelSlug: "m1", protocol: "chat" }],
        ac.signal,
      ),
    ).rejects.toMatchObject({ name: "AbortError" });
  });
});
