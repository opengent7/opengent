// @vitest-environment jsdom
import { OpenGentApiError } from "@opengent/sdk";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { GatewayProvider, RouteGroup } from "~/features/model-gateway/api";
import {
  autoPublishRouteGroupsForProvider,
  canonicalModelKey,
  isExplicitModelAlias,
} from "~/features/model-gateway/autoPublishRoutes";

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

  it("normalizes canonicalModelKey identically to backend SameModel across dots, prefixes, and snapshot dates", () => {
    const cases: [string, string][] = [
      ["gpt-5.6-sol", "gpt-5-6-sol"],
      ["GPT-5.6-Sol", "gpt-5-6-sol"],
      ["anthropic/claude-opus-5-5-20260801", "claude-opus-5-5"],
      ["claude-sonnet-4p5", "claude-sonnet-4-5"],
      ["deepseek-v4.1-flash-1017", "deepseek-v4-1-flash-1017"],
      ["qwen4-35b-a3b", "qwen4-35b-a3b"],
      ["  openai/gpt_5.6__sol@20260115 ", "gpt-5-6-sol"],
      ["vendor/model-250930", "model"],
      ["1.2.3", "1-2-3"],
      ["   ", ""],
    ];
    for (const [input, want] of cases) {
      expect(canonicalModelKey(input)).toBe(want);
    }
  });

  it("matches existing groups by canonical model key, prefers exact slug, and preserves managed_mode=auto", async () => {
    const canonicalGroup: RouteGroup = {
      ...EXISTING_GROUP,
      id: "mrg_gpt56",
      name: "GPT-5.6 Sol",
      model_slug: "gpt-5-6-sol",
      managed_mode: "auto",
      auto_model_key: "gpt-5-6-sol",
      members: [
        {
          id: "mrm_other",
          provider_id: "mgw_other",
          backend_model: "gpt-5.6-sol",
          backend_route_ref: "",
          protocol: "chat",
          priority: 0,
          weight: 1,
          enabled: true,
        },
      ],
    };
    const exactDotGroup: RouteGroup = {
      ...EXISTING_GROUP,
      id: "mrg_gpt62_dot",
      name: "GPT-6.2 Sol",
      model_slug: "gpt-6.2-sol",
      managed_mode: "manual",
      members: [
        {
          id: "mrm_62_dot",
          provider_id: "mgw_other",
          backend_model: "gpt-6.2-sol",
          backend_route_ref: "",
          protocol: "chat",
          priority: 0,
          weight: 1,
          enabled: true,
        },
      ],
    };
    const hyphenAutoGroup: RouteGroup = {
      ...EXISTING_GROUP,
      id: "mrg_gpt62_auto",
      name: "GPT-6.2 Sol (Auto)",
      model_slug: "gpt-6-2-sol",
      managed_mode: "auto",
      auto_model_key: "gpt-6-2-sol",
      members: [
        {
          id: "mrm_62_auto",
          provider_id: "mgw_other",
          backend_model: "gpt-6.2-sol",
          backend_route_ref: "",
          protocol: "chat",
          priority: 0,
          weight: 1,
          enabled: true,
        },
      ],
    };
    vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({
      items: [canonicalGroup, exactDotGroup, hyphenAutoGroup],
    });
    const update = vi
      .spyOn(api.modelRouteGroups, "update")
      .mockImplementation(async ({ path }) => ({
        ...(path.route_group === "mrg_gpt56" ? canonicalGroup : exactDotGroup),
        draft_version: 3,
      }));
    const create = vi.spyOn(api.modelRouteGroups, "create");

    const summary = await autoPublishRouteGroupsForProvider("acme", PROVIDER, [
      {
        backendModel: "gpt-5.6-sol",
        modelSlug: "gpt-5.6-sol",
        protocol: "responses",
        protocols: ["chat", "responses"],
      },
      {
        backendModel: "gpt-6.2-sol",
        modelSlug: "gpt-6.2-sol",
        protocol: "chat",
        protocols: ["chat"],
      },
    ]);

    expect(create).not.toHaveBeenCalled();
    expect(summary).toEqual({
      created: 0,
      updated: 2,
      skipped: 0,
      skippedDraftsOrScope: 0,
      failed: [],
    });
    expect(update).toHaveBeenCalledWith(
      expect.objectContaining({
        path: { route_group: "mrg_gpt56" },
        body: expect.objectContaining({
          managed_mode: "auto",
          publish: true,
          members: expect.arrayContaining([
            expect.objectContaining({
              provider_id: PROVIDER.id,
              backend_model: "gpt-5.6-sol",
              protocol: "responses",
            }),
          ]),
        }),
      }),
    );
    expect(update).toHaveBeenCalledWith(
      expect.objectContaining({
        path: { route_group: "mrg_gpt62_dot" },
        body: expect.objectContaining({
          publish: true,
          members: expect.arrayContaining([
            expect.objectContaining({
              provider_id: PROVIDER.id,
              backend_model: "gpt-6.2-sol",
              protocol: "chat",
            }),
          ]),
        }),
      }),
    );
  });

  it("re-enables disabled members in place, skips already active compatible members, and revives empty disabled groups", async () => {
    const disabledMemberGroup: RouteGroup = {
      ...EXISTING_GROUP,
      id: "mrg_reenable",
      model_slug: "glm-5.2",
      members: [
        {
          id: "mrm_disabled",
          provider_id: PROVIDER.id,
          backend_model: "glm-5.2",
          backend_route_ref: "",
          protocol: "chat",
          priority: 0,
          weight: 3,
          enabled: false,
        },
      ],
    };
    const alreadyActiveGroup: RouteGroup = {
      ...EXISTING_GROUP,
      id: "mrg_active",
      model_slug: "gpt-5.6-sol",
      members: [
        {
          id: "mrm_active",
          provider_id: PROVIDER.id,
          backend_model: "gpt-5.6-sol",
          backend_route_ref: "",
          protocol: "chat",
          priority: 0,
          weight: 1,
          enabled: true,
        },
      ],
    };
    const emptyDisabledGroup: RouteGroup = {
      ...EXISTING_GROUP,
      id: "mrg_empty_disabled",
      model_slug: "claude-sonnet-5-5",
      status: "disabled",
      has_unpublished_changes: true,
      members: [],
    };
    const pausedNonEmptyGroup: RouteGroup = {
      ...EXISTING_GROUP,
      id: "mrg_paused",
      model_slug: "paused-model",
      status: "disabled",
      members: EXISTING_GROUP.members,
    };

    vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({
      items: [disabledMemberGroup, alreadyActiveGroup, emptyDisabledGroup, pausedNonEmptyGroup],
    });
    const update = vi
      .spyOn(api.modelRouteGroups, "update")
      .mockImplementation(async ({ path }) => ({
        ...(path.route_group === "mrg_reenable" ? disabledMemberGroup : emptyDisabledGroup),
        status: "published",
        draft_version: 3,
      }));

    const summary = await autoPublishRouteGroupsForProvider("acme", PROVIDER, [
      { backendModel: "glm-5.2", modelSlug: "glm-5.2", protocol: "chat", protocols: ["chat"] },
      {
        backendModel: "gpt-5.6-sol",
        modelSlug: "gpt-5.6-sol",
        protocol: "chat",
        protocols: ["chat", "responses"],
      },
      {
        backendModel: "claude-sonnet-5.5",
        modelSlug: "claude-sonnet-5.5",
        protocol: "anthropic",
        protocols: ["anthropic"],
      },
      {
        backendModel: "paused-model",
        modelSlug: "paused-model",
        protocol: "chat",
        protocols: ["chat"],
      },
    ]);

    expect(summary).toEqual({
      created: 0,
      updated: 2,
      skipped: 2,
      skippedDraftsOrScope: 0,
      failed: [],
    });
    expect(update).toHaveBeenCalledWith(
      expect.objectContaining({
        path: { route_group: "mrg_reenable" },
        body: expect.objectContaining({
          publish: true,
          members: [
            expect.objectContaining({
              id: "mrm_disabled",
              provider_id: PROVIDER.id,
              backend_model: "glm-5.2",
              weight: 3,
              enabled: true,
            }),
          ],
        }),
      }),
    );
    expect(update).toHaveBeenCalledWith(
      expect.objectContaining({
        path: { route_group: "mrg_empty_disabled" },
        body: expect.objectContaining({
          status: "published",
          publish: true,
          members: [
            expect.objectContaining({
              provider_id: PROVIDER.id,
              backend_model: "claude-sonnet-5.5",
              protocol: "anthropic",
              enabled: true,
            }),
          ],
        }),
      }),
    );
  });

  it("disables a stale disabled-provider member on INVALID_STATE member_index and retries publish", async () => {
    const staleGroup: RouteGroup = {
      ...EXISTING_GROUP,
      id: "mrg_stale",
      model_slug: "gpt-5-6-sol",
      strategy: "order",
      members: [
        {
          id: "mrm_dead",
          provider_id: "mgw_disabled_provider",
          backend_model: "gpt-5.6-sol",
          backend_route_ref: "",
          protocol: "responses",
          priority: 0,
          weight: 1,
          enabled: true,
        },
        {
          id: "mrm_live",
          provider_id: "mgw_other_live",
          backend_model: "gpt-5.6-sol",
          backend_route_ref: "",
          protocol: "chat",
          priority: 1,
          weight: 1,
          enabled: true,
        },
      ],
    };
    vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({ items: [staleGroup] });
    const getProvider = vi
      .spyOn(api.modelGateway, "getProvider")
      .mockResolvedValue({ ...PROVIDER, id: "mgw_disabled_provider", status: "disabled" });
    const update = vi
      .spyOn(api.modelRouteGroups, "update")
      .mockRejectedValueOnce({
        code: "INVALID_STATE",
        message: "members[0] references a disabled provider",
        details: { member_index: 0 },
      })
      .mockResolvedValueOnce({ ...staleGroup, draft_version: 3 });

    const summary = await autoPublishRouteGroupsForProvider("acme", PROVIDER, [
      {
        backendModel: "gpt-5.6-sol",
        modelSlug: "gpt-5.6-sol",
        protocol: "responses",
        protocols: ["responses"],
      },
    ]);

    expect(summary).toEqual({
      created: 0,
      updated: 1,
      skipped: 0,
      skippedDraftsOrScope: 0,
      failed: [],
    });
    expect(getProvider).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      path: { provider: "mgw_disabled_provider" },
    });
    expect(update).toHaveBeenCalledTimes(2);
    const retriedMembers = update.mock.calls[1]![0].body.members!;
    expect(retriedMembers).toEqual([
      expect.objectContaining({ id: "mrm_dead", enabled: false }),
      expect.objectContaining({ id: "mrm_live" }),
      expect.objectContaining({
        provider_id: PROVIDER.id,
        backend_model: "gpt-5.6-sol",
        enabled: true,
      }),
    ]);
    expect(retriedMembers[1]!.enabled).not.toBe(false);
  });

  it("does not disable an active provider's member on non-disabled-provider INVALID_STATE errors", async () => {
    const activeConflictGroup: RouteGroup = {
      ...EXISTING_GROUP,
      id: "mrg_active_bad_proto",
      model_slug: "gpt-5-6-sol",
      strategy: "order",
      members: [
        {
          id: "mrm_active_other",
          provider_id: "mgw_other_active",
          backend_model: "gpt-5.6-sol",
          backend_route_ref: "",
          protocol: "responses",
          priority: 0,
          weight: 1,
          enabled: true,
        },
      ],
    };
    vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({ items: [activeConflictGroup] });
    vi.spyOn(api.modelGateway, "getProvider").mockResolvedValue({
      ...PROVIDER,
      id: "mgw_other_active",
      status: "active",
    });
    const update = vi.spyOn(api.modelRouteGroups, "update").mockRejectedValueOnce({
      code: "INVALID_STATE",
      message: "members[0] uses a protocol the catalog entry does not support",
      details: { member_index: 0 },
    });

    const summary = await autoPublishRouteGroupsForProvider("acme", PROVIDER, [
      {
        backendModel: "gpt-5.6-sol",
        modelSlug: "gpt-5.6-sol",
        protocol: "responses",
        protocols: ["responses"],
      },
    ]);

    expect(update).toHaveBeenCalledTimes(1);
    expect(summary.updated).toBe(0);
    expect(summary.failed).toHaveLength(1);
  });

  it("retries route group creation with slug as name when displayName collides with CONFLICT", async () => {
    vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({ items: [] });
    const create = vi
      .spyOn(api.modelRouteGroups, "create")
      .mockRejectedValueOnce({ code: "CONFLICT", message: "name exists" })
      .mockResolvedValueOnce({ ...EXISTING_GROUP, id: "mrg_glm", model_slug: "glm-5.3-flash" });

    const summary = await autoPublishRouteGroupsForProvider("acme", PROVIDER, [
      {
        backendModel: "glm-5.3-flash",
        modelSlug: "glm-5.3-flash",
        displayName: "GLM 5.3 Flash",
        protocol: "chat",
      },
    ]);

    expect(summary.created).toBe(1);
    expect(summary.failed).toEqual([]);
    expect(create).toHaveBeenCalledTimes(2);
    expect(create.mock.calls[0]![0].body.name).toBe("GLM 5.3 Flash");
    expect(create.mock.calls[1]![0].body.name).toBe("glm-5.3-flash");
  });

  it("routes explicit model aliases to the alias route group instead of the raw backend model group and merges multi-provider aliases", async () => {
    expect(isExplicitModelAlias("deepseek-v4-1-flash-1017", "deepseek-flash")).toBe(true);
    expect(isExplicitModelAlias("gpt-5.6-sol", "gpt-5-6-sol")).toBe(false);
    expect(isExplicitModelAlias("qwen4-35b-a3b", "qwen4-35b-a3b")).toBe(false);

    const rawBackendGroup: RouteGroup = {
      ...EXISTING_GROUP,
      id: "mrg_raw",
      name: "deepseek-v4-1-flash-1017",
      model_slug: "deepseek-v4-1-flash-1017",
      members: [
        {
          id: "mrm_raw",
          provider_id: "mgw_other",
          backend_model: "deepseek-v4-1-flash-1017",
          backend_route_ref: "",
          protocol: "chat",
          priority: 0,
          weight: 1,
          enabled: true,
        },
      ],
    };
    const existingAliasGroup: RouteGroup = {
      ...EXISTING_GROUP,
      id: "mrg_alias_shared",
      name: "fast-coder",
      model_slug: "fast-coder",
      members: [
        {
          id: "mrm_other_alias",
          provider_id: "mgw_other",
          backend_model: "other-channel-flash",
          backend_route_ref: "",
          protocol: "chat",
          priority: 0,
          weight: 1,
          enabled: true,
        },
      ],
    };
    vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({
      items: [rawBackendGroup, existingAliasGroup],
    });
    const create = vi.spyOn(api.modelRouteGroups, "create").mockResolvedValue({
      ...EXISTING_GROUP,
      id: "mrg_deepseek_flash",
      name: "deepseek-flash",
      model_slug: "deepseek-flash",
    });
    const update = vi.spyOn(api.modelRouteGroups, "update").mockResolvedValue({
      ...existingAliasGroup,
      draft_version: 3,
    });

    const summary = await autoPublishRouteGroupsForProvider("acme", PROVIDER, [
      {
        backendModel: "deepseek-v4-1-flash-1017",
        modelSlug: "deepseek-flash",
        protocol: "chat",
        protocols: ["chat"],
      },
      {
        backendModel: "deepseek-v4-1-flash-1017",
        modelSlug: "fast-coder",
        protocol: "chat",
        protocols: ["chat"],
      },
    ]);

    expect(summary).toEqual({
      created: 1,
      updated: 1,
      skipped: 0,
      skippedDraftsOrScope: 0,
      failed: [],
    });
    expect(create).toHaveBeenCalledWith(
      expect.objectContaining({
        body: expect.objectContaining({
          name: "deepseek-flash",
          model_slug: "deepseek-flash",
          publish: true,
          members: [
            expect.objectContaining({
              provider_id: PROVIDER.id,
              backend_model: "deepseek-v4-1-flash-1017",
            }),
          ],
        }),
      }),
    );
    expect(update).toHaveBeenCalledWith(
      expect.objectContaining({
        path: { route_group: "mrg_alias_shared" },
        body: expect.objectContaining({
          publish: true,
          members: expect.arrayContaining([
            expect.objectContaining({
              provider_id: "mgw_other",
              backend_model: "other-channel-flash",
            }),
            expect.objectContaining({
              provider_id: PROVIDER.id,
              backend_model: "deepseek-v4-1-flash-1017",
            }),
          ]),
        }),
      }),
    );
  });

  it("merges 12 snapshot variants targeting one existing route group into a single PUT", async () => {
    const claudeGroup: RouteGroup = {
      ...EXISTING_GROUP,
      id: "mrg_claude_45",
      model_slug: "claude-sonnet-4-5",
      auto_model_key: "claude-sonnet-4-5",
      managed_mode: "auto",
      members: [
        {
          id: "mrm_other",
          provider_id: "mgw_other",
          backend_model: "claude-sonnet-4-5",
          backend_route_ref: "",
          protocol: "anthropic",
          priority: 0,
          weight: 1,
          enabled: true,
        },
      ],
    };
    vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({ items: [claudeGroup] });
    const update = vi.spyOn(api.modelRouteGroups, "update").mockResolvedValue({
      ...claudeGroup,
      draft_version: 3,
    });
    const mutated: string[] = [];

    const targets = Array.from({ length: 12 }, (_, i) => {
      const model = `claude-sonnet-4-5-202601${String(i + 10).padStart(2, "0")}`;
      return { backendModel: model, modelSlug: model, protocol: "anthropic" as const };
    });

    const summary = await autoPublishRouteGroupsForProvider("acme", PROVIDER, targets, {
      onGroupMutated: (g) => mutated.push(g.id),
    });

    expect(update).toHaveBeenCalledTimes(1);
    expect(update.mock.calls[0]![0].body.members).toHaveLength(13);
    expect(summary).toEqual({
      created: 0,
      updated: 1,
      skipped: 0,
      skippedDraftsOrScope: 0,
      failed: [],
    });
    expect(mutated).toEqual(["mrg_claude_45"]);
  });

  it("coalesces live getProvider lookups, reuses run-scoped verified disabled IDs, preserves manual strategy, and evicts transient getProvider errors", async () => {
    const disabledIds = Array.from({ length: 10 }, (_, i) => `mgw_dead_${i}`);
    const disabledSet = new Set(disabledIds);
    const groups: RouteGroup[] = Array.from({ length: 20 }, (_, g) => ({
      ...EXISTING_GROUP,
      id: `mrg_d_${g}`,
      model_slug: `model-d-${g}`,
      strategy: "order",
      members: disabledIds.map((pid, idx) => ({
        id: `mrm_${g}_${idx}`,
        provider_id: pid,
        backend_model: `model-d-${g}`,
        backend_route_ref: "",
        protocol: "chat",
        priority: idx,
        weight: 1,
        enabled: true,
      })),
    }));
    const manualGroup: RouteGroup = {
      ...EXISTING_GROUP,
      id: "mrg_manual_guard",
      model_slug: "model-manual-guard",
      strategy: "manual",
      members: [
        {
          id: "mrm_manual_dead",
          provider_id: disabledIds[0]!,
          backend_model: "model-manual-guard",
          backend_route_ref: "",
          protocol: "chat",
          priority: 0,
          weight: 1,
          enabled: true,
        },
      ],
    };
    vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({
      items: [...groups, manualGroup],
    });
    const getProvider = vi
      .spyOn(api.modelGateway, "getProvider")
      .mockImplementation(async ({ path }) => {
        await new Promise((r) => setTimeout(r, 2));
        return {
          ...PROVIDER,
          id: path.provider,
          status: disabledSet.has(path.provider) ? "disabled" : "active",
        };
      });
    const update = vi
      .spyOn(api.modelRouteGroups, "update")
      .mockImplementation(async ({ path, body }) => {
        const members = body.members ?? [];
        for (let i = 0; i < members.length; i += 1) {
          if (disabledSet.has(members[i]!.provider_id) && members[i]!.enabled !== false) {
            throw {
              code: "INVALID_STATE",
              message: `members[${i}] disabled`,
              details: { member_index: i },
            };
          }
        }
        return { ...EXISTING_GROUP, id: path.route_group, draft_version: 3 };
      });
    const targets = [
      ...Array.from({ length: 20 }, (_, g) => ({
        backendModel: `model-d-${g}`,
        modelSlug: `model-d-${g}`,
        protocol: "chat" as const,
      })),
      {
        backendModel: "model-manual-guard",
        modelSlug: "model-manual-guard",
        protocol: "chat" as const,
      },
    ];

    const summary = await autoPublishRouteGroupsForProvider("acme", PROVIDER, targets);
    expect(summary.updated).toBe(20);
    expect(summary.failed.map((f) => f.model)).toEqual(["model-manual-guard"]);
    expect(getProvider).toHaveBeenCalledTimes(10);
    expect(update.mock.calls.length).toBeLessThan(100);
    const manualCalls = update.mock.calls.filter(
      ([req]) => req.path.route_group === "mrg_manual_guard",
    );
    expect(manualCalls).toHaveLength(1);
    expect(manualCalls[0]![0].body.members?.[0]?.enabled).not.toBe(false);

    vi.restoreAllMocks();
    const flakyGroups: RouteGroup[] = [0, 1].map((g) => ({
      ...EXISTING_GROUP,
      id: `mrg_flaky_${g}`,
      model_slug: `flaky-${g}`,
      strategy: "order",
      members: [
        {
          id: `mrm_flaky_${g}`,
          provider_id: "mgw_flaky_dead",
          backend_model: `flaky-${g}`,
          backend_route_ref: "",
          protocol: "chat",
          priority: 0,
          weight: 1,
          enabled: true,
        },
      ],
    }));
    vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({ items: flakyGroups });
    let lookupAttempt = 0;
    const flakyGetProvider = vi
      .spyOn(api.modelGateway, "getProvider")
      .mockImplementation(async ({ path }) => {
        lookupAttempt += 1;
        if (lookupAttempt === 1) {
          throw new OpenGentApiError(503, "UNAVAILABLE", "transient lookup error");
        }
        return { ...PROVIDER, id: path.provider, status: "disabled" };
      });
    vi.spyOn(api.modelRouteGroups, "update").mockImplementation(async ({ path, body }) => {
      if (path.route_group === "mrg_flaky_1") {
        await new Promise((r) => setTimeout(r, 15));
      }
      const members = body.members ?? [];
      if (members[0]?.provider_id === "mgw_flaky_dead" && members[0]?.enabled !== false) {
        throw {
          code: "INVALID_STATE",
          message: "members[0] disabled",
          details: { member_index: 0 },
        };
      }
      return { ...EXISTING_GROUP, id: path.route_group, draft_version: 3 };
    });

    const flakySummary = await autoPublishRouteGroupsForProvider("acme", PROVIDER, [
      { backendModel: "flaky-0", modelSlug: "flaky-0", protocol: "chat" },
      { backendModel: "flaky-1", modelSlug: "flaky-1", protocol: "chat" },
    ]);
    expect(flakyGetProvider).toHaveBeenCalledTimes(2);
    expect(flakySummary.updated).toBe(1);
    expect(flakySummary.failed.map((f) => f.model)).toEqual(["flaky-0"]);
  });

  it("enforces the 20-member route group cap across existing merges, reusable slots, and newly created groups", async () => {
    const makeMembers = (count: number, prefix: string) =>
      Array.from({ length: count }, (_, i) => ({
        id: `mrm_${prefix}_${i}`,
        provider_id: `mgw_other_${i}`,
        backend_model: `${prefix}-existing-${i}`,
        backend_route_ref: "",
        protocol: "chat" as const,
        priority: i,
        weight: 1,
        enabled: true,
      }));

    const group19: RouteGroup = {
      ...EXISTING_GROUP,
      id: "mrg_19",
      model_slug: "cap-19",
      members: makeMembers(19, "c19"),
    };
    const group20Full: RouteGroup = {
      ...EXISTING_GROUP,
      id: "mrg_20_full",
      model_slug: "cap-20-full",
      members: makeMembers(20, "c20f"),
    };
    const group20Reusable: RouteGroup = {
      ...EXISTING_GROUP,
      id: "mrg_20_reuse",
      model_slug: "cap-20-reuse",
      members: [
        {
          id: "mrm_reusable",
          provider_id: PROVIDER.id,
          backend_model: "cap-20-reuse-disabled",
          backend_route_ref: "",
          protocol: "chat",
          priority: 0,
          weight: 1,
          enabled: false,
        },
        ...makeMembers(19, "c20r"),
      ],
    };

    vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({
      items: [group19, group20Full, group20Reusable],
    });
    const createSpy = vi
      .spyOn(api.modelRouteGroups, "create")
      .mockImplementation(async ({ body }) => ({
        ...EXISTING_GROUP,
        id: "mrg_new_22",
        model_slug: body.model_slug,
        draft_version: 1,
        members: (body.members ?? []).map((m, i) => ({
          id: `mrm_new_${i}`,
          provider_id: m.provider_id,
          backend_model: m.backend_model,
          backend_route_ref: "",
          protocol: m.protocol,
          priority: i,
          weight: m.weight ?? 1,
          enabled: m.enabled ?? true,
        })),
      }));
    const updateSpy = vi
      .spyOn(api.modelRouteGroups, "update")
      .mockImplementation(async ({ path, body }) => {
        expect(body.members!.length).toBeLessThanOrEqual(20);
        return { ...EXISTING_GROUP, id: path.route_group, draft_version: 3 };
      });

    const newGroupTargets = Array.from({ length: 22 }, (_, i) => ({
      backendModel: `cap-new-${i}`,
      modelSlug: "cap-new",
      protocol: "chat" as const,
    }));
    const summary = await autoPublishRouteGroupsForProvider("acme", PROVIDER, [
      { backendModel: "cap-19-add-1", modelSlug: "cap-19", protocol: "chat" },
      { backendModel: "cap-19-add-2", modelSlug: "cap-19", protocol: "chat" },
      { backendModel: "cap-20-overflow", modelSlug: "cap-20-full", protocol: "chat" },
      { backendModel: "cap-20-reuse-disabled", modelSlug: "cap-20-reuse", protocol: "chat" },
      { backendModel: "cap-20-reuse-overflow", modelSlug: "cap-20-reuse", protocol: "chat" },
      ...newGroupTargets,
    ]);

    expect(createSpy).toHaveBeenCalledTimes(1);
    expect(updateSpy).toHaveBeenCalledTimes(3);
    const updatedGroupIds = updateSpy.mock.calls.map(([req]) => req.path.route_group).sort();
    expect(updatedGroupIds).toEqual(["mrg_19", "mrg_20_reuse", "mrg_new_22"]);
    for (const [req] of updateSpy.mock.calls) {
      expect(req.body.members).toHaveLength(20);
    }
    expect(summary.created).toBe(1);
    expect(summary.updated).toBe(3);
    expect(summary.failed).toHaveLength(5);
    expect(summary.failed.map((f) => f.model)).toEqual([
      "cap-19",
      "cap-20-full",
      "cap-20-reuse",
      "cap-new",
      "cap-new",
    ]);
    for (const failure of summary.failed) {
      expect(failure.error).toBeInstanceOf(OpenGentApiError);
      expect((failure.error as OpenGentApiError).status).toBe(400);
      expect((failure.error as OpenGentApiError).code).toBe("INVALID_ARGUMENT");
    }
  });

  it.each([
    {
      label: "HTTP 422 while navigator.onLine=false does not trip",
      online: false,
      makeError: () => new OpenGentApiError(422, "INVALID_ARGUMENT", "unprocessable"),
      shouldTrip: false,
    },
    {
      label: "HTTP 400 while navigator.onLine=false does not trip",
      online: false,
      makeError: () => ({ status: 400, code: "INVALID_ARGUMENT", message: "bad" }),
      shouldTrip: false,
    },
    {
      label: "HTTP 409 online does not trip",
      online: true,
      makeError: () => new OpenGentApiError(409, "CONFLICT", "conflict"),
      shouldTrip: false,
    },
    {
      label: "HTTP 403 while navigator.onLine=false does not trip",
      online: false,
      makeError: () => new OpenGentApiError(403, "PERMISSION_DENIED", "forbidden"),
      shouldTrip: false,
    },
    {
      label: "structured non-transient API code without status while offline does not trip",
      online: false,
      makeError: () => ({ code: "INVALID_STATE", message: "invalid state" }),
      shouldTrip: false,
    },
    {
      label: "SDK DOMException TimeoutError trips",
      online: true,
      makeError: () => new DOMException("The operation timed out", "TimeoutError"),
      shouldTrip: true,
    },
    {
      label: "HTTP 503 trips",
      online: true,
      makeError: () => new OpenGentApiError(503, "UNAVAILABLE", "service unavailable"),
      shouldTrip: true,
    },
    {
      label: "HTTP 408 trips",
      online: true,
      makeError: () => new OpenGentApiError(408, "DEADLINE_EXCEEDED", "request timeout"),
      shouldTrip: true,
    },
    {
      label: "HTTP 429 trips",
      online: true,
      makeError: () => new OpenGentApiError(429, "RATE_LIMITED", "too many requests"),
      shouldTrip: true,
    },
    {
      label: "TypeError Failed to fetch trips",
      online: true,
      makeError: () => new TypeError("Failed to fetch"),
      shouldTrip: true,
    },
    {
      label: "untyped Error while navigator.onLine=false trips",
      online: false,
      makeError: () => new Error("connection lost"),
      shouldTrip: true,
    },
  ])("circuit breaker classification: $label", async ({ online, makeError, shouldTrip }) => {
    vi.spyOn(navigator, "onLine", "get").mockReturnValue(online);
    vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({ items: [] });
    const createSpy = vi.spyOn(api.modelRouteGroups, "create").mockImplementation(async () => {
      throw makeError();
    });
    const targets = Array.from({ length: 24 }, (_, i) => ({
      backendModel: `cb-model-${i}`,
      modelSlug: `cb-model-${i}`,
      protocol: "chat" as const,
    }));

    const summary = await autoPublishRouteGroupsForProvider("acme", PROVIDER, targets);
    expect(summary.failed).toHaveLength(24);
    if (shouldTrip) {
      expect(createSpy.mock.calls.length).toBeLessThanOrEqual(8);
    } else {
      expect(createSpy).toHaveBeenCalledTimes(24);
    }
  });

  it("preserves canonical tie-breaking across large provider project scopes", async () => {
    const projectIds = Array.from({ length: 500 }, (_, i) => `prj_${i}`);
    const wideScopedProvider: GatewayProvider = { ...PROVIDER, allowed_project_ids: projectIds };
    const candidates: RouteGroup[] = [
      {
        ...EXISTING_GROUP,
        id: "mrg_manual_clean",
        model_slug: "gpt-5-6-manual",
        auto_model_key: "gpt-5-6",
        managed_mode: "manual",
        allowed_project_ids: ["prj_1"],
      },
      {
        ...EXISTING_GROUP,
        id: "mrg_auto_clean",
        model_slug: "gpt-5-6-auto",
        auto_model_key: "gpt-5-6",
        managed_mode: "auto",
        allowed_project_ids: ["prj_499"],
      },
      {
        ...EXISTING_GROUP,
        id: "mrg_has_member",
        model_slug: "gpt-5-6-member",
        auto_model_key: "gpt-5-6",
        managed_mode: "manual",
        allowed_project_ids: ["prj_2"],
        members: [
          {
            id: "mrm_disabled_self",
            provider_id: wideScopedProvider.id,
            backend_model: "gpt-5.6-20260101",
            backend_route_ref: "",
            protocol: "chat",
            priority: 0,
            weight: 1,
            enabled: false,
          },
        ],
      },
    ];
    vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({ items: candidates });
    const update = vi
      .spyOn(api.modelRouteGroups, "update")
      .mockImplementation(async ({ path }) => ({ ...EXISTING_GROUP, id: path.route_group }));

    const summary = await autoPublishRouteGroupsForProvider("acme", wideScopedProvider, [
      { backendModel: "gpt-5.6-20260101", modelSlug: "gpt-5.6-20260101", protocol: "chat" },
      { backendModel: "gpt-5.6-20260202", modelSlug: "gpt-5.6-20260202", protocol: "chat" },
    ]);

    expect(summary.updated).toBe(2);
    const updatedIds = update.mock.calls.map(([req]) => req.path.route_group).sort();
    expect(updatedIds).toEqual(["mrg_auto_clean", "mrg_has_member"]);
  });
});
