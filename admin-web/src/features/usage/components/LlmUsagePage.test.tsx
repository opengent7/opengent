import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeAll, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import { UsagePage } from "~/features/usage/components/UsagePage";
import { type UsageSearch, usageSearch } from "~/features/usage/search";

const exportMock = vi.hoisted(() => vi.fn());
vi.mock("~/features/usage/api", async (importOriginal) => ({
  ...(await importOriginal<typeof import("~/features/usage/api")>()),
  exportLlmUsageReport: exportMock,
}));

type Overview = components["schemas"]["LlmUsageOverview"];
type Report = components["schemas"]["LlmUsageReport"];
type Metrics = components["schemas"]["LlmUsageMetrics"];

beforeAll(async () => {
  globalThis.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
  await Promise.all([
    import("~/features/usage/components/LlmUsagePage"),
    import("~/features/usage/components/LlmTrendChartsGrid"),
  ]);
});
afterEach(() => {
  vi.restoreAllMocks();
  exportMock.mockReset();
});

const tenant = { id: "tnt_1", slug: "acme", name: "Acme", status: "active" as const };
const ROLES: Record<string, TenantAccess> = {
  tenantAdmin: {
    tenant,
    isSuperAdmin: false,
    tenantRole: "tenant_admin",
    viaPlatform: false,
    managedProjectIds: [],
  },
  superAdmin: {
    tenant,
    isSuperAdmin: true,
    tenantRole: null,
    viaPlatform: true,
    managedProjectIds: [],
  },
  auditor: {
    tenant,
    isSuperAdmin: false,
    tenantRole: "auditor",
    viaPlatform: false,
    managedProjectIds: [],
  },
  projectAdmin: {
    tenant,
    isSuperAdmin: false,
    tenantRole: "member",
    viaPlatform: false,
    managedProjectIds: ["prj_1"],
  },
};

const metrics = (requests: number, tokens: number): Metrics => ({
  request_count: requests,
  attempt_count: requests + 2,
  failed_count: 1,
  denied_count: 0,
  aborted_count: 0,
  usage_reported_count: requests,
  input_tokens: tokens,
  output_tokens: 0,
  cache_read_tokens: 0,
  cache_write_tokens: 0,
  avg_latency_ms: 120,
});

const COST = {
  estimated: [{ currency: "USD", amount: "12.5", request_count: 30 }],
  unpriced_request_count: 4,
} satisfies components["schemas"]["LlmUsageCost"];

function overview(costVisible: boolean): Overview {
  return {
    from: "2026-10-01",
    to: "2026-10-02",
    tz: "Asia/Shanghai",
    cost_visible: costVisible,
    totals: metrics(42, 12345),
    ...(costVisible ? { total_cost: COST } : {}),
    daily: [
      { date: "2026-10-01", metrics: metrics(20, 6000) },
      { date: "2026-10-02", metrics: metrics(22, 6345) },
    ],
  };
}

function report(costVisible: boolean): Report {
  return {
    group_by: "member",
    from: "2026-10-01",
    to: "2026-10-02",
    tz: "Asia/Shanghai",
    cost_visible: costVisible,
    items: [
      {
        key: "usr_1",
        label: "Alice",
        metrics: metrics(42, 12345),
        ...(costVisible ? { cost: COST } : {}),
      },
    ],
    totals: metrics(42, 12345),
    ...(costVisible ? { total_cost: COST } : {}),
  };
}

const SEARCH: UsageSearch = usageSearch.parse({
  view: "llm",
  from: "2026-10-01",
  to: "2026-10-02",
  tz: "Asia/Shanghai",
});

function setup(
  access: TenantAccess,
  costVisible: boolean,
  search: UsageSearch = SEARCH,
  nextPageToken?: string,
) {
  vi.spyOn(api.projects, "list").mockResolvedValue({
    items: [
      { id: "prj_1", name: "Alpha" },
      { id: "prj_2", name: "Beta" },
    ],
  } as never);
  const getOverview = vi
    .spyOn(api.llmUsage, "getOverview")
    .mockResolvedValue(overview(costVisible) as never);
  const getReport = vi.spyOn(api.llmUsage, "getReport").mockResolvedValue({
    ...report(costVisible),
    ...(nextPageToken ? { next_page_token: nextPageToken } : {}),
  } as never);
  const onSearch = vi.fn();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <UsagePage access={access} search={search} onSearch={onSearch} />
    </QueryClientProvider>,
  );
  return { getOverview, getReport, onSearch };
}

it.each(["tenantAdmin", "superAdmin"])("shows the USD estimated cost to %s", async (role) => {
  const user = userEvent.setup();
  setup(ROLES[role]!, true);
  const totals = within(await screen.findByRole("region", { name: "模型用量合计" }));
  expect(await totals.findByText("估算费用（USD）")).toBeVisible();
  expect(totals.getByText("US$12.50")).toBeVisible();
  expect(totals.getByText("未计价请求")).toBeVisible();
  await user.click(totals.getByRole("button", { name: "查看说明" }));
  expect(await screen.findByText(/费用按模型目录价格估算，不用于结算/)).toBeVisible();
  expect(await screen.findByRole("columnheader", { name: "估算费用（USD）" })).toBeVisible();
  expect(screen.queryByRole("columnheader", { name: "估算费用（EUR）" })).toBeNull();
  expect(screen.getByRole("columnheader", { name: "上游尝试数" })).toBeVisible();
  expect(screen.getAllByRole("tablist")).toHaveLength(1);
  expect(screen.getByRole("tablist", { name: "用量类型" })).toBeVisible();
});

it.each(["auditor", "projectAdmin"])("shows cost to %s", async (role) => {
  setup(ROLES[role]!, true);
  const totals = within(await screen.findByRole("region", { name: "模型用量合计" }));
  expect(await totals.findByText("42")).toBeVisible();
  expect(totals.getByText("12,345")).toBeVisible();
  expect(totals.getByText("估算费用（USD）")).toBeVisible();
  expect(totals.getByRole("button", { name: "查看说明" })).toBeVisible();
  expect(totals.getByText("未计价请求")).toBeVisible();
  expect(await screen.findByText("Alice")).toBeVisible();
});

it("shows only model usage to an auditor, without the resource tab", async () => {
  const { getOverview } = setup(ROLES.auditor!, true, { ...SEARCH, view: "resources" });
  expect(await screen.findByRole("heading", { name: "模型用量" })).toBeVisible();
  expect(screen.getAllByRole("tablist")).toHaveLength(1);
  expect(screen.queryByRole("tab", { name: "资源用量" })).toBeNull();
  expect(screen.getByRole("tab", { name: "模型用量" })).toBeVisible();
  expect(screen.getByRole("tab", { name: "请求明细" })).toBeVisible();
  expect(screen.queryByRole("tab", { name: "后端实际费用" })).toBeNull();
  await waitFor(() => expect(getOverview).toHaveBeenCalled());
});

it("pages the model report with the cursor kept in the URL", async () => {
  const { getReport, getOverview, onSearch } = setup(
    ROLES.projectAdmin!,
    true,
    { ...SEARCH, llm_cursor: "cursor-1" },
    "cursor-2",
  );
  await waitFor(() =>
    expect(getReport).toHaveBeenCalledWith(
      expect.objectContaining({
        query: expect.objectContaining({ page_size: 50, page_token: "cursor-1" }),
      }),
    ),
  );
  expect(getOverview.mock.calls[0]![0]!.query).not.toHaveProperty("page_token");
  await userEvent.click(await screen.findByRole("button", { name: "下一页" }));
  expect(onSearch).toHaveBeenLastCalledWith(expect.objectContaining({ llm_cursor: "cursor-2" }));
  fireEvent.change(screen.getByLabelText("结束日期"), { target: { value: "2026-10-03" } });
  expect(onSearch).toHaveBeenLastCalledWith(
    expect.objectContaining({ to: "2026-10-03", llm_cursor: undefined }),
  );
});

it("syncs filters to the URL and exports with the current filters", async () => {
  const user = userEvent.setup();
  const { getOverview, getReport, onSearch } = setup(ROLES.tenantAdmin!, true, {
    ...SEARCH,
    project_id: "prj_1",
    llm_group_by: "model",
  });
  await waitFor(() =>
    expect(getReport).toHaveBeenCalledWith(
      expect.objectContaining({
        query: {
          from: "2026-10-01",
          to: "2026-10-02",
          tz: "Asia/Shanghai",
          project_id: "prj_1",
          group_by: "model",
          page_size: 50,
        },
        headers: { "X-OpenGent-Tenant": "tnt_1" },
      }),
    ),
  );
  expect(getOverview).toHaveBeenCalledWith(
    expect.objectContaining({
      query: { from: "2026-10-01", to: "2026-10-02", tz: "Asia/Shanghai", project_id: "prj_1" },
    }),
  );

  fireEvent.change(screen.getByLabelText("开始日期"), { target: { value: "2026-09-15" } });
  expect(onSearch).toHaveBeenLastCalledWith(
    expect.objectContaining({ view: "llm", from: "2026-09-15", llm_group_by: "model" }),
  );

  await user.click(screen.getByRole("combobox", { name: "分组方式" }));
  await user.click(await screen.findByRole("option", { name: "路由组" }));
  expect(onSearch).toHaveBeenLastCalledWith(
    expect.objectContaining({ llm_group_by: "route_group", project_id: "prj_1" }),
  );

  exportMock.mockResolvedValue(undefined);
  await user.click(screen.getByRole("button", { name: "导出 CSV" }));
  await waitFor(() =>
    expect(exportMock).toHaveBeenCalledWith(
      "tnt_1",
      { from: "2026-10-01", to: "2026-10-02", tz: "Asia/Shanghai", project_id: "prj_1" },
      "model",
    ),
  );
});

it("supports hourly granularity toggle, quick date presets, and USD cost trend chart", async () => {
  const user = userEvent.setup();
  const { getOverview, onSearch } = setup(ROLES.tenantAdmin!, true, {
    ...SEARCH,
    llm_granularity: "hour",
  });
  await waitFor(() =>
    expect(getOverview).toHaveBeenCalledWith(
      expect.objectContaining({
        query: expect.objectContaining({ granularity: "hour" }),
      }),
    ),
  );
  expect(await screen.findByText("每日费用（USD）")).toBeVisible();
  const totals = within(await screen.findByRole("region", { name: "模型用量合计" }));
  expect(totals.getByText("缓存命中率")).toBeVisible();
  expect(totals.getByText("平均耗时")).toBeVisible();
  expect(screen.getByRole("columnheader", { name: "平均耗时" })).toBeVisible();
  await user.click(screen.getByRole("button", { name: "近 7 天" }));
  expect(onSearch).toHaveBeenCalledWith(
    expect.objectContaining({ view: "llm", llm_cursor: undefined }),
  );
});

it("filters project options to managedProjectIds via Set for project admins", async () => {
  const user = userEvent.setup();
  setup(ROLES.projectAdmin!, true);
  await screen.findByText("Alice");

  await user.click(screen.getByRole("combobox", { name: "项目筛选" }));
  expect(await screen.findByRole("option", { name: "Alpha" })).toBeVisible();
  expect(screen.queryByRole("option", { name: "Beta" })).toBeNull();
});

it("defers tenantProjectsQuery on llm report, backend_costs, and resource usage until the project picker opens", async () => {
  const user = userEvent.setup();
  const listProjects = vi.spyOn(api.projects, "list").mockResolvedValue({
    items: [
      { id: "prj_1", name: "Alpha" },
      { id: "prj_2", name: "Beta" },
    ],
  } as never);
  vi.spyOn(api.llmUsage, "getOverview").mockResolvedValue(overview(true) as never);
  vi.spyOn(api.llmUsage, "getReport").mockResolvedValue(report(true) as never);
  vi.spyOn(api.tenants, "get").mockResolvedValue({
    id: "tnt_1",
    slug: "acme",
    security_policy: {
      min_sandbox_level: "standard",
      allow_member_capabilities: true,
      record_backend_cost: true,
    },
  } as never);
  vi.spyOn(api.llmUsage, "listBackendCosts").mockResolvedValue({
    from: "2026-10-01",
    to: "2026-10-02",
    totals: [],
    items: [],
  } as never);
  vi.spyOn(api.modelGateway, "listProviders").mockResolvedValue({ items: [] } as never);
  vi.spyOn(api.usage, "getReport").mockResolvedValue({
    items: [],
    totals: {
      instance_seconds: 0,
      cpu_core_seconds: 0,
      memory_gib_seconds: 0,
      storage_gib_seconds: 0,
      image_build_count: 0,
      image_build_seconds: 0,
    },
  } as never);

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { rerender, unmount } = render(
    <QueryClientProvider client={client}>
      <UsagePage
        access={ROLES.tenantAdmin!}
        search={{ ...SEARCH, llm_view: "backend_costs" }}
        onSearch={vi.fn()}
      />
    </QueryClientProvider>,
  );
  await waitFor(() => expect(api.tenants.get).toHaveBeenCalled());
  expect(listProjects).not.toHaveBeenCalled();

  rerender(
    <QueryClientProvider client={client}>
      <UsagePage access={ROLES.tenantAdmin!} search={SEARCH} onSearch={vi.fn()} />
    </QueryClientProvider>,
  );
  expect(await screen.findByText("Alice")).toBeVisible();
  expect(listProjects).not.toHaveBeenCalled();

  await user.click(screen.getByRole("combobox", { name: "项目筛选" }));
  await waitFor(() => expect(listProjects).toHaveBeenCalledTimes(1));
  expect(await screen.findByRole("option", { name: "Alpha" })).toBeVisible();

  unmount();
  listProjects.mockClear();
  const resClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={resClient}>
      <UsagePage
        access={ROLES.tenantAdmin!}
        search={usageSearch.parse({
          view: "resources",
          from: "2026-10-01",
          to: "2026-10-02",
          tz: "Asia/Shanghai",
        })}
        onSearch={vi.fn()}
      />
    </QueryClientProvider>,
  );
  await waitFor(() => expect(api.usage.getReport).toHaveBeenCalled());
  expect(listProjects).not.toHaveBeenCalled();

  await user.click(screen.getByRole("combobox", { name: "项目筛选" }));
  await waitFor(() => expect(listProjects).toHaveBeenCalledTimes(1));
});
