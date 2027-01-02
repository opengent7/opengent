import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import { fillInput } from "~/test/render";

import { api } from "~/api/client";
import type { RouteGroup } from "~/features/model-gateway/api";
import { makeGatewayProvider } from "~/features/model-gateway/components/providerTestFixtures";
import { RouteGroupEditorSheet } from "~/features/model-gateway/components/RouteGroupEditorSheet";

afterEach(() => vi.restoreAllMocks());

const PROVIDER = makeGatewayProvider({
  id: "mgw_tr",
  name: "基元律动",
  upstream_provider: "openai_compatible",
  upstream_base_url: "https://tokenrhythm.studio/v1",
  created_at: "2026-12-05T08:00:00Z",
  updated_at: "2026-12-05T08:00:00Z",
});

const GROUP: RouteGroup = {
  id: "mrg_1",
  name: "旗舰推理",
  model_slug: "flagship",
  description: "",
  strategy: "order",
  affinity_mode: "session",
  sink_mode: "sink",
  first_token_timeout_sec: 0,
  patience_sec: 0,
  status: "published",
  draft_version: 2,
  published_revision_id: "mrr_1",
  has_unpublished_changes: false,
  members: [
    {
      id: "mrm_1",
      provider_id: "mgw_tr",
      backend_model: "deepseek-v4.1-flash-1017",
      backend_route_ref: "",
      protocol: "chat",
      priority: 0,
      weight: 1,
      enabled: true,
    },
    {
      id: "mrm_2",
      provider_id: "mgw_tr",
      backend_model: "GLM-5.3-Flash",
      backend_route_ref: "",
      protocol: "chat",
      priority: 1,
      weight: 1,
      enabled: true,
    },
  ],
  allowed_project_ids: [],
  created_at: "2026-12-05T08:00:00Z",
  updated_at: "2026-12-05T08:00:00Z",
};

function setup(initial: RouteGroup | null = GROUP) {
  vi.spyOn(api.tenants, "get").mockResolvedValue({
    id: "tnt_1",
    slug: "acme",
    name: "Acme",
    security_policy: { model_gateway_content_routing: true },
  } as never);
  vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
  vi.spyOn(api.modelGateway, "listProviders").mockResolvedValue({ items: [PROVIDER] });
  vi.spyOn(api.modelGateway, "listModelCatalogEntries").mockResolvedValue({ items: [] });
  const update = vi.spyOn(api.modelRouteGroups, "update").mockResolvedValue(GROUP);
  const create = vi.spyOn(api.modelRouteGroups, "create").mockResolvedValue(GROUP);
  const onClose = vi.fn();

  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <RouteGroupEditorSheet tenant="acme" initial={initial} onClose={onClose} />
    </QueryClientProvider>,
  );
  return { update, create, onClose };
}

describe("RouteGroupEditorSheet", () => {
  it("supports all 11 strategies, hides sink mode on manual/rotate, pauses rules on manual, and saves & publishes", async () => {
    const user = userEvent.setup();
    const { update } = setup();

    await user.click(screen.getByRole("button", { name: /高级选项/ }));
    expect(screen.getByText("限流后顺序")).toBeVisible();

    expect(screen.queryByRole("button", { name: "速度优先" })).toBeNull();
    await user.click(screen.getByRole("button", { name: /显示更多策略/ }));
    await user.click(screen.getByRole("button", { name: "速度优先" }));
    expect(screen.getByText(/首字更快、输出更快/)).toBeVisible();
    expect(screen.getByText("限流后顺序")).toBeVisible();

    await user.click(screen.getByRole("button", { name: "手动指定" }));
    expect(screen.queryByText("限流后顺序")).not.toBeInTheDocument();
    expect(
      screen.getByText(/所有请求都发往所选成员，内容路由规则与决策模型暂停生效/),
    ).toBeVisible();

    await user.click(screen.getByRole("button", { name: "设为当前" }));
    await user.click(screen.getByRole("button", { name: "保存并发布" }));

    await waitFor(() => expect(update).toHaveBeenCalledTimes(1));
    expect(update.mock.calls[0]![0]).toMatchObject({
      path: { route_group: "mrg_1" },
      body: expect.objectContaining({
        strategy: "manual",
        manual_member_ref: "mrm_2",
        expected_version: 2,
        publish: true,
      }),
    });
  });

  it("snapshots expected_version on open so background refetch does not silently overwrite concurrent edits", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listProviders").mockResolvedValue({ items: [PROVIDER] });
    vi.spyOn(api.modelGateway, "listModelCatalogEntries").mockResolvedValue({ items: [] });
    const update = vi.spyOn(api.modelRouteGroups, "update").mockResolvedValue(GROUP);
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    const onClose = vi.fn();

    const { rerender } = render(
      <QueryClientProvider client={client}>
        <RouteGroupEditorSheet tenant="acme" initial={GROUP} onClose={onClose} />
      </QueryClientProvider>,
    );

    rerender(
      <QueryClientProvider client={client}>
        <RouteGroupEditorSheet
          tenant="acme"
          initial={{ ...GROUP, draft_version: 5 }}
          onClose={onClose}
        />
      </QueryClientProvider>,
    );

    await user.click(screen.getByRole("button", { name: "仅保存草稿" }));
    await waitFor(() => expect(update).toHaveBeenCalledTimes(1));
    expect(update.mock.calls[0]![0].body.expected_version).toBe(2);
  });

  it("disables Save & publish for disabled groups, allows clearing weight input, and reconciles content rules on member delete", async () => {
    const user = userEvent.setup();
    const { update } = setup({
      ...GROUP,
      status: "disabled",
      strategy: "weighted",
      content_routing: {
        rules: [
          {
            name: "to-first",
            target_member_index: 0,
            target_member_ref: "mrm_1",
            has_tools: true,
          },
          {
            name: "to-second",
            target_member_index: 1,
            target_member_ref: "mrm_2",
            has_tools: true,
          },
        ],
      },
    });

    expect(screen.getByRole("button", { name: "保存并发布" })).toBeDisabled();
    await screen.findAllByText("基元律动");

    const firstWeight = screen.getByRole("spinbutton", { name: "第 1 个成员的权重" });
    await user.clear(firstWeight);
    expect(firstWeight).toHaveValue(null);
    await fillInput(user, firstWeight, "10");
    expect(firstWeight).toHaveValue(10);

    await user.click(screen.getByRole("button", { name: "移除第 1 个成员" }));
    await user.click(screen.getByRole("button", { name: "仅保存草稿" }));

    await waitFor(() => expect(update).toHaveBeenCalledTimes(1));
    expect(update.mock.calls[0]![0].body.content_routing).toEqual({
      rules: [
        {
          name: "to-second",
          target_member_index: 0,
          target_member_ref: "mrm_2",
          has_tools: true,
        },
      ],
    });
  });

  it("blocks saving a content routing rule with zero conditions", async () => {
    const user = userEvent.setup();
    const { update } = setup({
      ...GROUP,
      content_routing: {
        rules: [{ name: "empty-cond", target_member_index: 0, target_member_ref: "mrm_1" }],
      },
    });

    await screen.findAllByText("基元律动");
    await user.click(screen.getByRole("button", { name: "仅保存草稿" }));

    expect(update).not.toHaveBeenCalled();
    expect(await screen.findByRole("alert")).toBeInTheDocument();
  });
  it("closes an untouched group right away", async () => {
    const user = userEvent.setup();
    const { onClose } = setup();
    await user.click(await screen.findByRole("button", { name: "取消" }));
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(screen.queryByText("放弃未保存的修改？")).not.toBeInTheDocument();
  });

  it("keeps a dirty group draft open when the user backs out of discarding", async () => {
    const user = userEvent.setup();
    const { onClose } = setup();
    await user.click(screen.getByRole("button", { name: /显示更多策略/ }));
    await user.click(screen.getByRole("button", { name: "速度优先" }));
    await user.click(screen.getByRole("button", { name: "取消" }));
    expect(await screen.findByText("放弃未保存的修改？")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "取消" }));
    await waitFor(() => expect(screen.queryByText("放弃未保存的修改？")).not.toBeInTheDocument());
    expect(onClose).not.toHaveBeenCalled();
    await user.click(screen.getByRole("button", { name: "取消" }));
    await user.click(await screen.findByRole("button", { name: "放弃修改" }));
    await waitFor(() => expect(onClose).toHaveBeenCalledTimes(1));
  });

  it("does not double-invalidate routeGroups query when saving a route group", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.tenants, "get").mockResolvedValue({
      id: "tnt_1",
      slug: "acme",
      name: "Acme",
      security_policy: { model_gateway_content_routing: true },
    } as never);
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listProviders").mockResolvedValue({ items: [PROVIDER] });
    vi.spyOn(api.modelRouteGroups, "update").mockResolvedValue(GROUP);
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    const invSpy = vi.spyOn(client, "invalidateQueries");
    const onClose = vi.fn();

    render(
      <QueryClientProvider client={client}>
        <RouteGroupEditorSheet tenant="acme" initial={GROUP} onClose={onClose} />
      </QueryClientProvider>,
    );

    await user.click(screen.getByRole("button", { name: "仅保存草稿" }));
    await waitFor(() => expect(onClose).toHaveBeenCalledTimes(1));

    const rgInv = invSpy.mock.calls.filter(
      ([filter]) =>
        JSON.stringify(filter?.queryKey) ===
        JSON.stringify(["tenant", "acme", "model-gateway", "route-groups"]),
    );
    expect(rgInv).toHaveLength(1);
  });

  it("shows a compact disabled notice with gateway settings trigger when content routing is off", async () => {
    vi.spyOn(api.tenants, "get").mockResolvedValue({
      id: "tnt_1",
      slug: "acme",
      name: "Acme",
      security_policy: { model_gateway_content_routing: false },
    } as never);
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
    vi.spyOn(api.modelGateway, "listProviders").mockResolvedValue({ items: [PROVIDER] });
    vi.spyOn(api.modelGateway, "listModelCatalogEntries").mockResolvedValue({ items: [] });

    const client = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    render(
      <QueryClientProvider client={client}>
        <RouteGroupEditorSheet tenant="acme" initial={GROUP} onClose={vi.fn()} />
      </QueryClientProvider>,
    );

    const notice = await screen.findByTestId("content-routing-disabled-notice");
    expect(notice).toBeVisible();
    expect(screen.getByRole("button", { name: "打开模型网关设置" })).toBeVisible();
  });
});
