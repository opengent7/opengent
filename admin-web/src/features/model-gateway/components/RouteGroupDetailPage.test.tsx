import { OpenGentApiError } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import type { GatewayProvider, RouteGroup, RouteMember } from "~/features/model-gateway/api";
import { makeGatewayProvider } from "~/features/model-gateway/components/providerTestFixtures";
import { RouteGroupDetailPage } from "~/features/model-gateway/components/RouteGroupDetailPage";

const mocks = vi.hoisted(() => ({ access: vi.fn() }));

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children }: { children?: ReactNode }) => <a href="/">{children}</a>,
  useNavigate: () => vi.fn(),
}));
vi.mock("~/features/shell/context", () => ({ useCurrentAccess: mocks.access }));

const ADMIN: TenantAccess = {
  tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
  isSuperAdmin: false,
  tenantRole: "tenant_admin",
  viaPlatform: false,
  managedProjectIds: [],
};

const PROVIDERS: GatewayProvider[] = [
  makeGatewayProvider({
    id: "mgw_a",
    name: "Anthropic 直连",
  }),
  makeGatewayProvider({
    id: "mgw_b",
    plugin_key: "cliproxyapi",
    provider_kind: "external_connector",
    name: "CLIProxy 备用",
    upstream_provider: "",
    inference_base_url: "https://cpa.example.com",
    inference_key_last4: "e-key",
  }),
];

const member = (
  id: string,
  provider_id: string,
  backend_model: string,
  priority: number,
): RouteMember => ({
  id,
  provider_id,
  backend_model,
  backend_route_ref: "",
  protocol: "anthropic",
  priority,
  weight: 1,
  enabled: true,
});

let group: RouteGroup;

beforeEach(() => {
  mocks.access.mockReturnValue(ADMIN);
  group = {
    id: "mrg_1",
    name: "Claude 主路由",
    model_slug: "claude-sonnet",
    description: "",
    strategy: "order",
    status: "draft",
    draft_version: 3,
    members: [
      member("mrm_1", "mgw_a", "claude-sonnet-5", 0),
      member("mrm_2", "mgw_b", "claude-sonnet-5-cpa", 1),
    ],
    allowed_project_ids: [],
    created_at: "2026-10-21T08:00:00Z",
    updated_at: "2026-10-21T08:00:00Z",
  };
});

afterEach(() => vi.restoreAllMocks());

function setup() {
  vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
  vi.spyOn(api.modelGateway, "listProviders").mockResolvedValue({ items: PROVIDERS });
  vi.spyOn(api.modelGateway, "listModelCatalogEntries").mockResolvedValue({ items: [] });
  const get = vi.spyOn(api.modelRouteGroups, "get").mockImplementation(async () => group);
  const update = vi.spyOn(api.modelRouteGroups, "update").mockImplementation(async ({ body }) => {
    group = {
      ...group,
      strategy: body.strategy ?? group.strategy,
      draft_version: group.draft_version + 1,
      members: (body.members ?? []).map((m, i) => ({
        ...m,
        backend_route_ref: m.backend_route_ref ?? "",
        priority: i,
        weight: m.weight ?? 1,
        enabled: m.enabled ?? true,
      })),
    };
    return group;
  });
  vi.spyOn(api.modelRouteGroups, "listRevisions").mockResolvedValue({ items: [] });
  const publish = vi.spyOn(api.modelRouteGroups, "publish");
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <RouteGroupDetailPage
        tenant="acme"
        routeGroupId="mrg_1"
        tab="members"
        onTabChange={vi.fn()}
      />
    </QueryClientProvider>,
  );
  return { get, update, publish };
}

const rowModels = () =>
  screen
    .getAllByRole("row")
    .slice(1)
    .map((row) => within(row).getAllByRole("cell")[2]!.textContent);

it("shows read-only member overview, opens RouteGroupEditorSheet to reorder and save draft, then publishes", async () => {
  const user = userEvent.setup();
  const { get, update, publish } = setup();
  await screen.findByRole("heading", { name: "Claude 主路由" });
  await screen.findByText("Anthropic 直连");
  expect(rowModels()).toEqual(["claude-sonnet-5", "claude-sonnet-5-cpa"]);

  await user.click(screen.getByRole("button", { name: "编辑成员与策略" }));
  const sheet = await screen.findByRole("dialog");
  await user.click(within(sheet).getByRole("button", { name: "下移第 1 个成员" }));
  await user.click(within(sheet).getByRole("button", { name: "仅保存草稿" }));

  await waitFor(() =>
    expect(update).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      path: { route_group: "mrg_1" },
      body: expect.objectContaining({
        expected_version: 3,
        publish: false,
        members: [
          expect.objectContaining({
            provider_id: "mgw_b",
            backend_model: "claude-sonnet-5-cpa",
          }),
          expect.objectContaining({
            provider_id: "mgw_a",
            backend_model: "claude-sonnet-5",
          }),
        ],
      }),
    }),
  );
  await screen.findByText("v4");
  expect(rowModels()).toEqual(["claude-sonnet-5-cpa", "claude-sonnet-5"]);

  publish.mockRejectedValueOnce(new OpenGentApiError(409, "CONFLICT", "version conflict"));
  publish.mockImplementationOnce(async () => {
    group = { ...group, status: "published", published_revision_id: "mrr_1" };
    return {
      route_group: group,
      revision: {
        id: "mrr_1",
        route_group_id: group.id,
        revision_no: 1,
        strategy: "order",
        members: group.members,
        published_by: "usr_1",
        published_at: "2026-10-21T09:00:00Z",
      },
    };
  });
  await user.click(screen.getByRole("button", { name: "发布" }));
  const confirm = within(await screen.findByRole("alertdialog"));
  const gets = get.mock.calls.length;
  await user.click(confirm.getByRole("button", { name: "发布" }));
  expect(
    await confirm.findByText("草稿已被修改，已加载最新内容。请确认成员后重新发布。"),
  ).toBeVisible();
  expect(publish).toHaveBeenLastCalledWith({
    headers: { "X-OpenGent-Tenant": "acme" },
    path: { route_group: "mrg_1" },
    body: { expected_version: 4 },
  });
  await waitFor(() => expect(get.mock.calls.length).toBeGreaterThan(gets));

  await user.click(confirm.getByRole("button", { name: "发布" }));
  await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
  expect(publish).toHaveBeenCalledTimes(2);
  expect(await screen.findByText("已发布")).toBeVisible();
});

it("shows which member blocks publishing", async () => {
  const user = userEvent.setup();
  const { publish } = setup();
  publish.mockRejectedValue(
    new OpenGentApiError(422, "INVALID_STATE", "invalid", { member_index: 1 }),
  );
  await user.click(await screen.findByRole("button", { name: "发布" }));
  const confirm = within(await screen.findByRole("alertdialog"));
  await user.click(confirm.getByRole("button", { name: "发布" }));
  expect(
    await confirm.findByText(
      "第 2 个成员不能发布。请检查：连接已启用并覆盖路由组的可用项目，模型已启用并支持所选协议。",
    ),
  ).toBeVisible();
});

it("virtualizes RouteMemberTable when a route group has more than 50 members", async () => {
  group = {
    ...group,
    members: Array.from({ length: 120 }, (_, i) =>
      member(
        `mrm_${i}`,
        i % 2 === 0 ? "mgw_a" : "mgw_b",
        `member-model-${String(i).padStart(3, "0")}`,
        i,
      ),
    ),
  };
  setup();
  const table = await screen.findByRole("table");
  expect(table).toHaveAttribute("aria-rowcount", "121");
  expect(table.querySelectorAll("[data-virtual-index]").length).toBeLessThan(30);
  expect(within(table).getByText("member-model-000")).toBeInTheDocument();
  expect(within(table).queryByText("member-model-119")).toBeNull();

  const scroller = table.closest('[data-slot="table-container"]') as HTMLElement;
  scroller.scrollTop = 100 * 52;
  fireEvent.scroll(scroller);

  await waitFor(() => expect(within(table).getByText("member-model-100")).toBeInTheDocument());
  expect(within(table).queryByText("member-model-000")).toBeNull();
});
