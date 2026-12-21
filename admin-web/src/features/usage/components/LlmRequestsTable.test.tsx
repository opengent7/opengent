import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeAll, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import { UsagePage } from "~/features/usage/components/UsagePage";
import { type UsageSearch, usageSearch } from "~/features/usage/search";

type Request = components["schemas"]["LlmUsageRequest"];

beforeAll(() => {
  globalThis.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
  Element.prototype.scrollIntoView ??= () => {};
});
afterEach(() => {
  vi.restoreAllMocks();
});

const tenant = { id: "tnt_1", slug: "acme", name: "Acme", status: "active" as const };
const ADMIN: TenantAccess = {
  tenant,
  isSuperAdmin: false,
  tenantRole: "tenant_admin",
  viaPlatform: false,
  managedProjectIds: [],
};
const PROJECT_ADMIN: TenantAccess = {
  ...ADMIN,
  tenantRole: "member",
  managedProjectIds: ["prj_1"],
};

const CLAUDE: Request = {
  request_id: "lrq_1",
  occurred_at: "2026-10-23T02:15:04Z",
  project_id: "prj_1",
  project_label: "Alpha",
  user_id: "usr_1",
  member_label: "Alice <alice@example.com>",
  app: "claude_code",
  client_protocol: "anthropic",
  protocol_path: "model_gateway",
  requested_model: "claude-slug",
  served_model: "claude-sonnet-4-5",
  input_tokens: 1200,
  output_tokens: 640,
  cache_read_tokens: 48000,
  usage_status: "complete",
  cost_usd: "0.0276",
  tokens_per_second: 71.11,
  first_byte_ms: 820,
  latency_ms: 9820,
  status: "succeeded",
  error_class: "none",
  status_code: 200,
};
const FAILED: Request = {
  request_id: "lrq_2",
  occurred_at: "2026-10-23T01:00:00Z",
  project_id: "prj_1",
  project_label: "Alpha",
  user_id: "usr_2",
  member_label: "Bob <bob@example.com>",
  protocol_path: "models",
  usage_status: "unknown",
  latency_ms: 120,
  status: "failed",
  error_class: "upstream_http",
  status_code: 502,
};

const FAILOVER: Request = {
  ...CLAUDE,
  request_id: "lrq_3",
  user_id: "usr_3",
  member_label: "Carol <carol@example.com>",
  cost_usd: "0.0075",
  attempt_count: 3,
  failover_usage: {
    attempt_count: 2,
    usage_reported_count: 1,
    input_tokens: 1000,
    output_tokens: 10,
    cache_read_tokens: 0,
    cache_write_tokens: 0,
    cost_usd: "0.00315",
  },
};

const SEARCH: UsageSearch = usageSearch.parse({
  view: "llm",
  llm_view: "requests",
  from: "2026-10-22",
  to: "2026-10-23",
  tz: "Asia/Shanghai",
});

function setup(access: TenantAccess, search: UsageSearch = SEARCH, nextPageToken?: string) {
  vi.spyOn(api.projects, "list").mockResolvedValue({
    items: [{ id: "prj_1", name: "Alpha" }],
  } as never);
  const listMembers = vi.spyOn(api.members, "listTenant").mockResolvedValue({
    items: [
      { user_id: "usr_1", name: "Alice", email: "alice@example.com" },
      { user_id: "usr_2", name: "", email: "bob@example.com" },
    ],
  } as never);
  const getOverview = vi.spyOn(api.llmUsage, "getOverview");
  const getReport = vi.spyOn(api.llmUsage, "getReport");
  const listRequests = vi.spyOn(api.llmUsage, "listRequests").mockResolvedValue({
    from: "2026-10-22",
    to: "2026-10-23",
    tz: "Asia/Shanghai",
    items: [CLAUDE, FAILED, FAILOVER],
    ...(nextPageToken ? { next_page_token: nextPageToken } : {}),
  } as never);
  const onSearch = vi.fn();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <UsagePage access={access} search={search} onSearch={onSearch} />
    </QueryClientProvider>,
  );
  return { listRequests, listMembers, getOverview, getReport, onSearch };
}

it("lists requests with the core columns, formatted in the report time zone", async () => {
  const { listRequests, getOverview, getReport } = setup(ADMIN);
  await waitFor(() =>
    expect(listRequests).toHaveBeenCalledWith(
      expect.objectContaining({
        query: { from: "2026-10-22", to: "2026-10-23", tz: "Asia/Shanghai", page_size: 50 },
        headers: { "X-OpenGent-Tenant": "tnt_1" },
      }),
    ),
  );
  expect(getOverview).not.toHaveBeenCalled();
  expect(getReport).not.toHaveBeenCalled();
  const row = within(await screen.findByRole("row", { name: /Alice/ }));
  const headers = screen.getAllByRole("columnheader").map((h) => h.textContent);
  expect(headers).toEqual([
    "项目",
    "成员",
    "时间",
    "应用",
    "模型",
    "新增输入",
    "输出",
    "缓存命中",
    "成本（USD）",
    "速度",
    "首字",
    "耗时",
    "状态",
  ]);
  expect(row.getByText("Alice")).toHaveAttribute("title", "Alice <alice@example.com>");
  expect(row.getByText("2026/10/23 10:15:04")).toBeVisible();
  expect(row.getByText("Claude Code")).toBeVisible();
  expect(row.getByText("claude-slug")).toBeVisible();
  expect(row.getByText("实际：claude-sonnet-4-5")).toBeVisible();
  expect(row.getByText("1,200")).toBeVisible();
  expect(row.getByText("48,000")).toBeVisible();
  expect(row.getByText("US$0.0276")).toBeVisible();
  expect(row.getByText("71.1 tokens/s")).toBeVisible();
  expect(row.getByText(/820/)).toBeVisible();
  expect(row.getByText(/9\.82/)).toBeVisible();
  expect(row.getByText("成功")).toBeVisible();
  const failed = within(screen.getByRole("row", { name: /Bob/ }));
  expect(failed.getByText("模型列表")).toBeVisible();
  expect(failed.getAllByText("—")).toHaveLength(7);
  expect(failed.getByText("失败")).toBeVisible();
  expect(failed.getByText("上游错误 / 502")).toBeVisible();
});

it("shows upstream attempts and the usage of attempts replaced by failover", async () => {
  setup(ADMIN);
  const row = within(await screen.findByRole("row", { name: /Carol/ }));
  expect(row.getByText("3 次尝试 / 失败切换消耗 1,010 Token")).toBeVisible();
  expect(row.getByText("US$0.0075")).toBeVisible();
  expect(row.getByText("另含失败切换 US$0.00315")).toBeVisible();
  const single = within(screen.getByRole("row", { name: /Alice/ }));
  expect(single.queryByText(/次尝试/)).toBeNull();
});

it("syncs member, model and status filters and the cursor to the URL", async () => {
  const user = userEvent.setup();
  const { listRequests, onSearch } = setup(
    ADMIN,
    { ...SEARCH, llm_user: "usr_1", llm_status: "failed", req_cursor: "c1" },
    "c2",
  );
  await waitFor(() =>
    expect(listRequests).toHaveBeenCalledWith(
      expect.objectContaining({
        query: expect.objectContaining({ user_id: "usr_1", status: "failed", page_token: "c1" }),
      }),
    ),
  );
  await user.click(await screen.findByRole("button", { name: "下一页" }));
  expect(onSearch).toHaveBeenLastCalledWith(
    expect.objectContaining({ llm_view: "requests", req_cursor: "c2" }),
  );
  fireEvent.change(screen.getByLabelText("模型筛选"), { target: { value: "gpt-5" } });
  await waitFor(() =>
    expect(onSearch).toHaveBeenLastCalledWith(
      expect.objectContaining({ llm_model: "gpt-5", req_cursor: undefined, llm_user: "usr_1" }),
    ),
  );
  await user.click(screen.getByRole("combobox", { name: "状态筛选" }));
  await user.click(await screen.findByRole("option", { name: "已拒绝" }));
  expect(onSearch).toHaveBeenLastCalledWith(
    expect.objectContaining({ llm_status: "denied", req_cursor: undefined }),
  );
  await user.click(screen.getByRole("combobox", { name: /^成员筛选/ }));
  await user.click(await screen.findByRole("option", { name: "bob@example.com" }));
  expect(onSearch).toHaveBeenLastCalledWith(expect.objectContaining({ llm_user: "usr_2" }));
  fireEvent.change(screen.getByLabelText("结束日期"), { target: { value: "2026-10-24" } });
  expect(onSearch).toHaveBeenLastCalledWith(
    expect.objectContaining({ to: "2026-10-24", req_cursor: undefined, llm_view: "requests" }),
  );
});

it("switches between the summary and the request log", async () => {
  const user = userEvent.setup();
  const { onSearch } = setup(ADMIN, { ...SEARCH, llm_view: "report" });
  await user.click(await screen.findByRole("tab", { name: "请求明细" }));
  expect(onSearch).toHaveBeenLastCalledWith(expect.objectContaining({ llm_view: "requests" }));
});

it("does not offer a member filter to project admins", async () => {
  const { listMembers, listRequests } = setup(PROJECT_ADMIN);
  await waitFor(() => expect(listRequests).toHaveBeenCalled());
  expect(screen.queryByRole("combobox", { name: /^成员筛选/ })).toBeNull();
  expect(listMembers).not.toHaveBeenCalled();
});

it("passes error_class and retried_only filters and renders rich inline metadata", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.projects, "list").mockResolvedValue({
    items: [{ id: "prj_1", name: "Alpha" }],
  } as never);
  vi.spyOn(api.members, "listTenant").mockResolvedValue({ items: [] } as never);
  vi.spyOn(api.modelGateway, "listProviders").mockResolvedValue({ items: [] } as never);
  vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({ items: [] } as never);
  const listRequests = vi.spyOn(api.llmUsage, "listRequests").mockResolvedValue({
    from: "2026-10-22",
    to: "2026-10-23",
    tz: "Asia/Shanghai",
    items: [
      {
        ...CLAUDE,
        reasoning_tokens: 450,
        cache_write_tokens: 2000,
        provider_label: "Anthropic Primary",
        route_group_label: "Claude Sonnet",
        web_search_requests: 2,
      },
    ],
  } as never);
  const onSearch = vi.fn();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <UsagePage
        access={ADMIN}
        search={{ ...SEARCH, llm_error_class: "upstream_http", llm_retried: true }}
        onSearch={onSearch}
      />
    </QueryClientProvider>,
  );

  await waitFor(() =>
    expect(listRequests).toHaveBeenCalledWith(
      expect.objectContaining({
        query: expect.objectContaining({
          error_class: "upstream_http",
          retried_only: true,
        }),
      }),
    ),
  );
  expect(await screen.findByText("Anthropic Primary / Claude Sonnet")).toBeVisible();
  expect(screen.getByText("推理 450")).toBeVisible();
  expect(screen.getByText("写入 2,000")).toBeVisible();
  expect(screen.getByText("搜索 2 次")).toBeVisible();

  await user.click(screen.getByRole("button", { name: "仅看重试" }));
  expect(onSearch).toHaveBeenLastCalledWith(expect.objectContaining({ llm_retried: undefined }));
});
