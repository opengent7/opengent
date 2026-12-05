import { OpenGentApiError } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import type { GatewayProvider, RouteGroup, RouteMember } from "~/features/model-gateway/api";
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
  {
    id: "mgw_a",
    plugin_key: "opengent",
    conversion: "opengent",
    provider_kind: "native",
    plugin_version: "",
    name: "Anthropic 直连",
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
  },
  {
    id: "mgw_b",
    plugin_key: "cliproxyapi",
    conversion: "opengent",
    provider_kind: "external_connector",
    plugin_version: "",
    name: "CLIProxy 备用",
    upstream_provider: "",
    upstream_base_url: "",
    backend_version: "",
    inference_base_url: "https://cpa.example.com",
    inference_key_last4: "e-key",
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
  },
];

const member = (provider_id: string, backend_model: string, priority: number): RouteMember => ({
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
    members: [member("mgw_a", "claude-sonnet-5", 0), member("mgw_b", "claude-sonnet-5-cpa", 1)],
    allowed_project_ids: [],
    created_at: "2026-10-21T08:00:00Z",
    updated_at: "2026-10-21T08:00:00Z",
  };
});

afterEach(() => vi.restoreAllMocks());

function setup() {
  vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
  vi.spyOn(api.modelGateway, "listProviders").mockResolvedValue({ items: PROVIDERS });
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

it("reorders members, saves the draft with the expected version, then publishes", async () => {
  const user = userEvent.setup();
  const { get, update, publish } = setup();
  await screen.findByRole("heading", { name: "Claude 主路由" });
  await screen.findByText("Anthropic 直连");
  expect(rowModels()).toEqual(["claude-sonnet-5", "claude-sonnet-5-cpa"]);
  const publishButton = screen.getByRole("button", { name: "发布" });
  expect(publishButton).toBeEnabled();

  await user.click(screen.getByRole("button", { name: "下移第 1 个成员" }));
  expect(rowModels()).toEqual(["claude-sonnet-5-cpa", "claude-sonnet-5"]);
  expect(screen.getByText("有未保存的修改。保存草稿后才能发布。")).toBeVisible();
  expect(publishButton).toBeDisabled();
  expect(screen.getByRole("button", { name: "上移第 1 个成员" })).toBeDisabled();

  await user.click(screen.getByRole("button", { name: "保存草稿" }));
  await waitFor(() =>
    expect(update).toHaveBeenCalledWith({
      path: { route_group: "mrg_1" },
      body: {
        expected_version: 3,
        members: [
          {
            provider_id: "mgw_b",
            backend_model: "claude-sonnet-5-cpa",
            backend_route_ref: undefined,
            protocol: "anthropic",
            weight: 1,
          },
          {
            provider_id: "mgw_a",
            backend_model: "claude-sonnet-5",
            backend_route_ref: undefined,
            protocol: "anthropic",
            weight: 1,
          },
        ],
      },
    }),
  );
  await screen.findByText("v4");
  expect(screen.queryByText("有未保存的修改。保存草稿后才能发布。")).not.toBeInTheDocument();
  expect(rowModels()).toEqual(["claude-sonnet-5-cpa", "claude-sonnet-5"]);

  // 第一次发布遇到并发修改：显示版本冲突并重新加载草稿；第二次成功。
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
  await user.click(publishButton);
  const confirm = within(await screen.findByRole("alertdialog"));
  const gets = get.mock.calls.length;
  await user.click(confirm.getByRole("button", { name: "发布" }));
  expect(
    await confirm.findByText("草稿在你打开后已被修改，已重新加载最新草稿。请确认成员后重新发布。"),
  ).toBeVisible();
  expect(publish).toHaveBeenLastCalledWith({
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
      "第 2 个成员不满足发布条件：连接要存在且启用、项目范围要覆盖路由组的可用项目、模型目录条目要启用并支持所选协议。",
    ),
  ).toBeVisible();
});

it("removes a member locally until the draft is saved or discarded", async () => {
  const user = userEvent.setup();
  const { update } = setup();
  await screen.findByText("Anthropic 直连");
  await user.click(screen.getByRole("button", { name: "移除第 2 个成员" }));
  expect(rowModels()).toEqual(["claude-sonnet-5"]);
  await user.click(screen.getByRole("button", { name: "放弃修改" }));
  expect(rowModels()).toEqual(["claude-sonnet-5", "claude-sonnet-5-cpa"]);
  expect(update).not.toHaveBeenCalled();
});

it("switches the draft to weighted routing and saves the weights with the strategy", async () => {
  const user = userEvent.setup();
  const { update } = setup();
  await screen.findByText("Anthropic 直连");
  expect(screen.queryByRole("columnheader", { name: "权重" })).not.toBeInTheDocument();

  await user.click(screen.getByRole("combobox", { name: "路由策略" }));
  await user.click(await screen.findByRole("option", { name: "按权重" }));
  expect(screen.getByRole("columnheader", { name: "权重" })).toBeVisible();
  expect(screen.getByText("有未保存的修改。保存草稿后才能发布。")).toBeVisible();
  expect(screen.getByRole("button", { name: "发布" })).toBeDisabled();

  const first = screen.getByRole("spinbutton", { name: "第 1 个成员的权重" });
  expect(first).toHaveValue(1);
  // 超出 1–100：不能保存。
  await user.clear(first);
  await user.type(first, "101");
  expect(screen.getByRole("alert")).toHaveTextContent("权重为 1–100 的整数。");
  expect(first).toHaveAttribute("aria-invalid", "true");
  expect(screen.getByRole("button", { name: "保存草稿" })).toBeDisabled();
  await user.clear(first);
  await user.type(first, "3");
  expect(screen.queryByText("权重为 1–100 的整数。")).not.toBeInTheDocument();

  await user.click(screen.getByRole("button", { name: "保存草稿" }));
  await waitFor(() =>
    expect(update).toHaveBeenCalledWith({
      path: { route_group: "mrg_1" },
      body: {
        expected_version: 3,
        strategy: "weighted",
        members: [
          {
            provider_id: "mgw_a",
            backend_model: "claude-sonnet-5",
            backend_route_ref: undefined,
            protocol: "anthropic",
            weight: 3,
          },
          {
            provider_id: "mgw_b",
            backend_model: "claude-sonnet-5-cpa",
            backend_route_ref: undefined,
            protocol: "anthropic",
            weight: 1,
          },
        ],
      },
    }),
  );
  await screen.findByText("v4");
  expect(screen.queryByText("有未保存的修改。保存草稿后才能发布。")).not.toBeInTheDocument();
  expect(screen.getByRole("spinbutton", { name: "第 1 个成员的权重" })).toHaveValue(3);
  expect(screen.getByRole("button", { name: "发布" })).toBeEnabled();
});

it("discards a strategy change together with the member edits", async () => {
  const user = userEvent.setup();
  const { update } = setup();
  await screen.findByText("Anthropic 直连");
  await user.click(screen.getByRole("combobox", { name: "路由策略" }));
  await user.click(await screen.findByRole("option", { name: "按权重" }));
  await user.click(screen.getByRole("button", { name: "放弃修改" }));
  expect(screen.queryByRole("columnheader", { name: "权重" })).not.toBeInTheDocument();
  expect(screen.getByRole("combobox", { name: "路由策略" })).toHaveTextContent("按顺序");
  expect(update).not.toHaveBeenCalled();
});
