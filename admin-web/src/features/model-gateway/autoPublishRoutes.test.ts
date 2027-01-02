// @vitest-environment jsdom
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

  it("coalesces concurrent getProvider lookups and proactively disables known disabled providers", async () => {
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
    vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({ items: groups });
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
    const targets = Array.from({ length: 20 }, (_, g) => ({
      backendModel: `model-d-${g}`,
      modelSlug: `model-d-${g}`,
      protocol: "chat" as const,
    }));

    const coldSummary = await autoPublishRouteGroupsForProvider("acme", PROVIDER, targets);
    expect(coldSummary.updated).toBe(20);
    expect(coldSummary.failed).toEqual([]);
    expect(getProvider).toHaveBeenCalledTimes(10);

    update.mockClear();
    getProvider.mockClear();
    const knownStatuses = new Map<string, GatewayProvider["status"]>(
      disabledIds.map((id) => [id, "disabled"]),
    );
    const seededSummary = await autoPublishRouteGroupsForProvider("acme", PROVIDER, targets, {
      knownProviderStatuses: knownStatuses,
    });
    expect(seededSummary.updated).toBe(20);
    expect(seededSummary.failed).toEqual([]);
    expect(update).toHaveBeenCalledTimes(20);
    expect(getProvider).not.toHaveBeenCalled();
  });

  it("circuit-breaks consecutive network/5xx failures without silently dropping items, while allowing 4xx items to continue", async () => {
    vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({ items: [] });
    let count = 0;
    const createOffline = vi.spyOn(api.modelRouteGroups, "create").mockImplementation(async () => {
      count += 1;
      if (count <= 2) {
        return { ...EXISTING_GROUP, id: `mrg_ok_${count}` };
      }
      throw new TypeError("Failed to fetch");
    });
    const offlineTargets = Array.from({ length: 50 }, (_, i) => ({
      backendModel: `m-${i}`,
      modelSlug: `m-${i}`,
      protocol: "chat" as const,
    }));

    const offlineSummary = await autoPublishRouteGroupsForProvider(
      "acme",
      PROVIDER,
      offlineTargets,
    );
    expect(createOffline.mock.calls.length).toBeLessThanOrEqual(8);
    expect(offlineSummary.created).toBe(2);
    expect(offlineSummary.failed).toHaveLength(48);
    expect(offlineSummary.failed[0]!.error).toBeInstanceOf(TypeError);

    createOffline.mockReset();
    createOffline.mockRejectedValue({ status: 400, code: "INVALID_ARGUMENT", message: "bad" });
    const fourXxTargets = Array.from({ length: 10 }, (_, i) => ({
      backendModel: `bad-${i}`,
      modelSlug: `bad-${i}`,
      protocol: "chat" as const,
    }));
    const fourXxSummary = await autoPublishRouteGroupsForProvider("acme", PROVIDER, fourXxTargets);
    expect(createOffline).toHaveBeenCalledTimes(10);
    expect(fourXxSummary.failed).toHaveLength(10);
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
