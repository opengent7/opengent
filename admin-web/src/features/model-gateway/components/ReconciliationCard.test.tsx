import { OpenGentApiError } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type {
  GatewayProvider,
  ProviderCapabilities,
  Reconciliation,
  ReconciliationReport,
} from "~/features/model-gateway/api";
import { ReconciliationCard } from "~/features/model-gateway/components/ReconciliationCard";

beforeEach(() => {
  // only Date: react-query's timers stay real
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(new Date("2026-10-25T08:00:00Z"));
});
afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

const PROVIDER: GatewayProvider = {
  id: "mgw_napi",
  plugin_key: "new-api",
  conversion: "opengent",
  provider_kind: "external_connector",
  plugin_version: "1.2.0",
  name: "napi-self",
  upstream_provider: "",
  upstream_base_url: "",
  backend_version: "",
  inference_base_url: "https://napi.example.com",
  inference_key_last4: "abcd",
  management_base_url: "https://napi.example.com",
  management_key_last4: "mgmt",
  external_scope_ref: "42",
  management_scope: "self",
  management_identity: "42",
  management_result: "ok",
  status: "active",
  allowed_project_ids: [],
  model_sync: "off",
  fetch_models: true,
  auto_disable_missing: false,
  disable_on_empty_list: false,
  notify_email: false,
  created_at: "2026-10-25T08:00:00Z",
  updated_at: "2026-10-25T08:00:00Z",
};

function caps(supported: boolean): ProviderCapabilities {
  return {
    provider_id: PROVIDER.id,
    plugin_key: "new-api",
    plugin_version: "1.2.0",
    available_tiers: supported ? ["inference", "self"] : ["inference"],
    items: [
      supported
        ? { capability: "usage.reconcile", tier: "self", status: "supported" }
        : {
            capability: "usage.reconcile",
            tier: "self",
            status: "unsupported",
            reason: "tier_unavailable",
          },
    ],
  };
}

function report(over: Partial<ReconciliationReport> = {}): ReconciliationReport {
  return {
    source: "backend_reported",
    observed_at: "2026-10-25T08:00:00Z",
    backend_version: "v1.0.0-rc.44",
    unit: "quota_points",
    compared_since: "2026-10-25T00:00:00Z",
    compared_until: "2026-10-25T07:58:00Z",
    cost_compared: false,
    ledger_truncated: false,
    backend_truncated: false,
    counts: {
      ledger_attempts: 1234,
      backend_records: 1230,
      matched: 1225,
      token_mismatch: 1,
      cost_mismatch: 0,
      missing_on_backend: 1,
      missing_in_opengent: 2,
      untraced: 3,
      not_billed: 4,
      not_compared: 0,
    },
    differences: [
      {
        kind: "token_mismatch",
        backend_request_id: "20261025NAPIREQ1",
        request_id: "req_01",
        attempt_id: "att_01",
        at: "2026-10-25T07:00:00Z",
        model: "gpt-5",
        ledger: { input_tokens: 700, output_tokens: 300, cost: "0.0123" },
        backend: { input_tokens: 700, output_tokens: 310, actual_cost: "100" },
      },
      {
        kind: "missing_in_opengent",
        backend_request_id: "20261025NAPIREQ9",
        at: "2026-10-25T06:00:00Z",
        model: "gpt-5",
        backend: { input_tokens: 70, output_tokens: 30 },
      },
    ],
    differences_truncated: false,
    ...over,
  };
}

const ok = (r: ReconciliationReport): Reconciliation => ({
  ok: true,
  checked_at: "2026-10-25T08:00:00Z",
  from: "2026-10-25",
  to: "2026-10-25",
  report: r,
});

function renderCard() {
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <ReconciliationCard tenant="acme" provider={PROVIDER} />
    </QueryClientProvider>,
  );
}

it("reads only when asked and shows the counts and differences", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(caps(true) as never);
  const read = vi
    .spyOn(api.modelGateway, "getProviderReconciliation")
    .mockResolvedValue(ok(report()) as never);
  renderCard();
  expect(await screen.findByTestId("reconciliation-hint")).toBeInTheDocument();
  expect(screen.getByLabelText("起始日期（UTC）")).toHaveValue("2026-10-25");
  expect(screen.getByLabelText("结束日期（UTC）")).toHaveValue("2026-10-25");
  expect(read).not.toHaveBeenCalled();

  await user.click(screen.getByRole("button", { name: "生成报告" }));
  const counts = await screen.findByLabelText("对账计数");
  expect(within(counts).getByText("一致").nextSibling).toHaveTextContent("1,225");
  expect(within(counts).getByText("OpenGent 缺失").nextSibling).toHaveTextContent("2");
  expect(within(counts).getByText("未计费的失败尝试").nextSibling).toHaveTextContent("4");
  expect(read).toHaveBeenCalledWith({
    path: { provider: "mgw_napi" },
    query: { from: "2026-10-25", to: "2026-10-25" },
  });
  expect(screen.getByText(/未比较费用：后端金额单位是额度点数/)).toBeInTheDocument();
  expect(screen.getByText(/后端版本 v1\.0\.0-rc\.44/)).toBeInTheDocument();

  const table = screen.getByRole("table", { name: "差异" });
  const rows = within(table).getAllByRole("row");
  expect(rows).toHaveLength(3);
  expect(within(rows[1]!).getByText("Token 不一致")).toBeInTheDocument();
  expect(within(rows[1]!).getByText("20261025NAPIREQ1")).toBeInTheDocument();
  expect(within(rows[1]!).getByText("req_01")).toBeInTheDocument();
  expect(within(rows[1]!).getByText("估算 0.0123 美元")).toBeInTheDocument();
  expect(within(rows[1]!).getByText("输入 700 · 输出 310")).toBeInTheDocument();
  expect(within(rows[1]!).getByText("实际扣除 100 额度点数")).toBeInTheDocument();
  // missing in OpenGent: no OpenGent request id and no ledger figures
  expect(within(rows[2]!).getByText("OpenGent 缺失")).toBeInTheDocument();
  expect(within(rows[2]!).getAllByText("—")).toHaveLength(2);

  // generating again reads the backend again
  await user.click(screen.getByRole("button", { name: "生成报告" }));
  await screen.findByLabelText("对账计数");
  expect(read).toHaveBeenCalledTimes(2);
});

it("filters the differences by kind", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(caps(true) as never);
  vi.spyOn(api.modelGateway, "getProviderReconciliation").mockResolvedValue(ok(report()) as never);
  renderCard();
  await user.click(await screen.findByRole("button", { name: "生成报告" }));
  const table = await screen.findByRole("table", { name: "差异" });
  await user.click(screen.getByRole("combobox", { name: "按差异类型筛选" }));
  await user.click(await screen.findByRole("option", { name: "OpenGent 缺失" }));
  expect(within(table).getAllByRole("row")).toHaveLength(2);
  expect(within(table).queryByText("20261025NAPIREQ1")).not.toBeInTheDocument();
});

it("shows the empty state and the truncation notices", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(caps(true) as never);
  vi.spyOn(api.modelGateway, "getProviderReconciliation").mockResolvedValue(
    ok(
      report({
        unit: "usd",
        cost_compared: true,
        ledger_truncated: true,
        backend_truncated: true,
        warnings: ["version_mismatch"],
        differences: [],
      }),
    ) as never,
  );
  renderCard();
  await user.click(await screen.findByRole("button", { name: "生成报告" }));
  expect(await screen.findByText("没有差异")).toBeInTheDocument();
  expect(screen.getByText(/OpenGent 尝试较多/)).toBeInTheDocument();
  expect(screen.getByText(/后端记录较多/)).toBeInTheDocument();
  expect(screen.getByText(/后端版本与锁定版本不同/)).toBeInTheDocument();
  expect(screen.queryByText(/未比较费用/)).not.toBeInTheDocument();
});

it("validates the range before reading", async () => {
  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(caps(true) as never);
  const read = vi.spyOn(api.modelGateway, "getProviderReconciliation");
  renderCard();
  const from = await screen.findByLabelText("起始日期（UTC）");
  const to = screen.getByLabelText("结束日期（UTC）");
  const generate = screen.getByRole("button", { name: "生成报告" });

  fireEvent.change(to, { target: { value: "2026-10-26" } });
  expect(screen.getByText("结束日期不能晚于今天（UTC）")).toBeInTheDocument();
  expect(generate).toBeDisabled();

  fireEvent.change(to, { target: { value: "2026-10-25" } });
  fireEvent.change(from, { target: { value: "2026-10-18" } });
  expect(screen.getByText("范围最多 7 天")).toBeInTheDocument();
  expect(to).toHaveAttribute("aria-invalid", "true");

  fireEvent.change(to, { target: { value: "2026-09-26" } });
  fireEvent.change(from, { target: { value: "2026-09-25" } });
  expect(screen.getByText("起始日期不能早于 30 天前")).toBeInTheDocument();

  fireEvent.change(from, { target: { value: "2026-10-20" } });
  fireEvent.change(to, { target: { value: "2026-10-19" } });
  expect(screen.getByText("起始日期不能晚于结束日期")).toBeInTheDocument();

  fireEvent.change(from, { target: { value: "2026-10-19" } });
  fireEvent.change(to, { target: { value: "2026-10-25" } });
  expect(generate).toBeEnabled();
  expect(read).not.toHaveBeenCalled();
});

it("maps the server's INVALID_ARGUMENT to the date field", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(caps(true) as never);
  vi.spyOn(api.modelGateway, "getProviderReconciliation").mockRejectedValue(
    new OpenGentApiError(400, "INVALID_ARGUMENT", "x", { field: "to" }),
  );
  renderCard();
  await user.click(await screen.findByRole("button", { name: "生成报告" }));
  expect(await screen.findByText(/日期范围无效/)).toBeInTheDocument();
  expect(screen.getByLabelText("结束日期（UTC）")).toHaveAttribute("aria-invalid", "true");
  // shown on the field, not as a generic API error
  expect(document.querySelector("[data-api-error]")).toBeNull();
});

it("shows the class of a failed read and a request error", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(caps(true) as never);
  vi.spyOn(api.modelGateway, "getProviderReconciliation")
    .mockResolvedValueOnce({
      ok: false,
      error_class: "timeout",
      checked_at: "2026-10-25T08:00:00Z",
      from: "2026-10-25",
      to: "2026-10-25",
    } as never)
    .mockRejectedValueOnce(new Error("boom"));
  renderCard();
  await user.click(await screen.findByRole("button", { name: "生成报告" }));
  expect(await screen.findByText("读取超时（10 秒）")).toBeInTheDocument();
  await user.click(screen.getByRole("button", { name: "生成报告" }));
  expect(await screen.findByRole("alert")).toBeInTheDocument();
});

it("explains why no report can be generated and does not call the backend", async () => {
  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(caps(false) as never);
  const read = vi.spyOn(api.modelGateway, "getProviderReconciliation");
  renderCard();
  expect(screen.getByTestId("reconciliation-loading")).toBeInTheDocument();
  expect(await screen.findByTestId("reconciliation-unavailable")).toHaveTextContent(
    "连接不具备需要的管理级别",
  );
  expect(screen.queryByRole("button", { name: "生成报告" })).not.toBeInTheDocument();
  expect(read).not.toHaveBeenCalled();
});

it("shows the New API options' effect: converted costs, the token scope and its notes", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(caps(true) as never);
  vi.spyOn(api.modelGateway, "getProviderReconciliation").mockResolvedValue(
    ok(
      report({
        cost_compared: true,
        quota_per_unit: "500000",
        reconcile_scope: "current_token",
        notes: ["rotated_tokens_missing"],
        differences: [
          {
            kind: "cost_mismatch",
            backend_request_id: "20261025NAPIREQ2",
            request_id: "req_02",
            attempt_id: "att_02",
            at: "2026-10-25T07:00:00Z",
            model: "gpt-5",
            ledger: { input_tokens: 100, output_tokens: 20, cost: "0.01" },
            backend: { input_tokens: 100, output_tokens: 20, cost: "0.012", actual_cost: "6000" },
          },
        ],
      }),
    ) as never,
  );
  renderCard();
  expect(screen.getByTestId("reconcile-options")).toBeInTheDocument();
  await user.click(await screen.findByRole("button", { name: "生成报告" }));
  await screen.findByTestId("reconciliation-report");
  expect(screen.getByText(/按 QuotaPerUnit 500000/)).toBeInTheDocument();
  expect(screen.getByText(/读取范围：只读当前推理令牌/)).toBeInTheDocument();
  expect(screen.getByText(/旧令牌发出的请求会显示为“后端缺失”。$/)).toBeInTheDocument();
  expect(screen.getByText("换算 0.012 美元")).toBeInTheDocument();
  expect(screen.queryByText(/未比较费用/)).not.toBeInTheDocument();
});

it("notes a QuotaPerUnit the backend did not report", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(caps(true) as never);
  vi.spyOn(api.modelGateway, "getProviderReconciliation").mockResolvedValue(
    ok(report({ reconcile_scope: "backend_user", notes: ["quota_per_unit_unavailable"] })) as never,
  );
  renderCard();
  await user.click(await screen.findByRole("button", { name: "生成报告" }));
  expect(await screen.findByText(/后端没有报告可用的 QuotaPerUnit/)).toBeInTheDocument();
  expect(screen.getByText(/未比较费用/)).toBeInTheDocument();
});
