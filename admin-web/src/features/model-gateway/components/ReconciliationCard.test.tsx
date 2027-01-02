import { OpenGentApiError } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import {
  type ProviderCapabilities,
  type Reconciliation,
  reconciliationQuery,
  type ReconciliationReport,
} from "~/features/model-gateway/api";
import { makeGatewayProvider } from "~/features/model-gateway/components/providerTestFixtures";
import { ReconciliationCard } from "~/features/model-gateway/components/ReconciliationCard";
import { renderWithQueryClient } from "~/test/render";

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(new Date("2026-10-25T08:00:00Z"));
});
afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

const PROVIDER = makeGatewayProvider({
  id: "mgw_napi",
  plugin_key: "new-api",
  provider_kind: "external_connector",
  plugin_version: "1.2.0",
  name: "napi-self",
  upstream_provider: "",
  inference_base_url: "https://napi.example.com",
  inference_key_last4: "abcd",
  management_base_url: "https://napi.example.com",
  management_key_last4: "mgmt",
  external_scope_ref: "42",
  management_scope: "self",
  management_identity: "42",
  management_result: "ok",
  created_at: "2026-10-25T08:00:00Z",
  updated_at: "2026-10-25T08:00:00Z",
});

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

function renderCard(recordBackendCost = false) {
  vi.spyOn(api.tenants, "get").mockResolvedValue({
    id: "tnt_acme",
    slug: "acme",
    name: "Acme",
    security_policy: {
      min_sandbox_level: "standard",
      allow_member_capabilities: true,
      record_backend_cost: recordBackendCost,
    },
  } as never);
  renderWithQueryClient(<ReconciliationCard tenant="acme" provider={PROVIDER} />);
}

it("reads only when asked and splits counts into primary mismatches and collapsible diagnostics", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(caps(true) as never);
  const read = vi
    .spyOn(api.modelGateway, "getProviderReconciliation")
    .mockResolvedValue(ok(report()) as never);
  renderCard();
  expect(await screen.findByTestId("reconciliation-hint")).toBeInTheDocument();
  expect(screen.getByTestId("reconcile-options")).toBeInTheDocument();
  expect(screen.getByLabelText("起始日期（UTC）")).toHaveValue("2026-10-25");
  expect(screen.getByLabelText("结束日期（UTC）")).toHaveValue("2026-10-25");
  expect(await screen.findByTestId("backend-cost-sync-off")).toBeVisible();
  expect(screen.getByRole("button", { name: "打开模型网关设置" })).toBeVisible();
  expect(screen.getByRole("button", { name: "同步后端费用" })).toBeDisabled();
  expect(read).not.toHaveBeenCalled();

  await user.click(screen.getByRole("button", { name: "生成报告" }));
  const counts = await screen.findByLabelText("对账计数");
  expect(within(counts).getByText("一致").nextSibling).toHaveTextContent("1,225");
  expect(within(counts).getByText("OpenGent 缺失").nextSibling).toHaveTextContent("2");
  expect(within(counts).queryByText("未计费的失败尝试")).toBeNull();
  const diagSection = screen.getByTestId("reconciliation-diagnostics");
  await user.click(within(diagSection).getByRole("button", { name: "诊断计数（5 项）" }));
  expect(within(diagSection).getByText("未计费的失败尝试").nextSibling).toHaveTextContent("4");
  expect(read).toHaveBeenCalledWith({
    headers: { "X-OpenGent-Tenant": "acme" },
    path: { provider: "mgw_napi" },
    query: { from: "2026-10-25", to: "2026-10-25" },
    signal: expect.any(AbortSignal),
  });
  expect(screen.getByText(/未比较费用：后端金额单位是 额度点数/)).toBeInTheDocument();
  expect(screen.getByText(/后端版本 v1\.0\.0-rc\.44/)).toBeInTheDocument();

  const table = screen.getByRole("table", { name: "差异" });
  const rows = within(table).getAllByRole("row");
  expect(rows).toHaveLength(3);
  expect(within(rows[1]!).getByText("Token 不一致")).toBeInTheDocument();
  expect(within(rows[1]!).getByText("20261025NAPIREQ1")).toBeInTheDocument();
  expect(within(rows[1]!).getByText("req_01")).toBeInTheDocument();
  expect(within(rows[1]!).getByText("估算 0.0123 美元")).toBeInTheDocument();
  expect(within(rows[1]!).getByText("输入 700，输出 310")).toBeInTheDocument();
  expect(within(rows[1]!).getByText("实际扣除 100 额度点数")).toBeInTheDocument();
  expect(within(rows[2]!).getByText("OpenGent 缺失")).toBeInTheDocument();
  expect(within(rows[2]!).getAllByText("—")).toHaveLength(2);

  await user.click(screen.getByRole("button", { name: "生成报告" }));
  await screen.findByLabelText("对账计数");
  expect(read).toHaveBeenCalledTimes(2);
});

it("syncs backend actual costs using the shared UTC date range when record_backend_cost is on", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(caps(true) as never);
  const syncSpy = vi.spyOn(api.modelGateway, "syncProviderBackendCosts").mockResolvedValue({
    ok: true,
    recorded: 12,
    unmatched: 1,
    backend_records: 13,
    unit: "quota_points",
    backend_truncated: false,
  } as never);
  renderCard(true);

  const syncBtn = await screen.findByRole("button", { name: "同步后端费用" });
  expect(syncBtn).toBeEnabled();
  expect(screen.queryByTestId("backend-cost-sync-off")).toBeNull();

  await user.click(syncBtn);
  expect(await screen.findByTestId("backend-cost-sync-result")).toHaveTextContent("12");
  expect(syncSpy).toHaveBeenCalledWith({
    headers: { "X-OpenGent-Tenant": "acme" },
    path: { provider: "mgw_napi" },
    body: { from: "2026-10-25", to: "2026-10-25" },
  });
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

it("explains why no report can be generated, hides ReconcileOptions, and does not call the backend", async () => {
  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(caps(false) as never);
  const read = vi.spyOn(api.modelGateway, "getProviderReconciliation");
  renderCard();
  expect(screen.getByTestId("reconciliation-loading")).toBeInTheDocument();
  expect(await screen.findByTestId("reconciliation-unavailable")).toHaveTextContent(
    "连接未达到需要的管理级别",
  );
  expect(screen.queryByTestId("reconcile-options")).toBeNull();
  expect(screen.queryByRole("button", { name: "生成报告" })).not.toBeInTheDocument();
  expect(read).not.toHaveBeenCalled();
});

it("keeps 80 differences unvirtualized at threshold and virtualizes 1,500 differences with scroll and filter reset", async () => {
  const user = userEvent.setup();
  const makeDiffs = (count: number) =>
    Array.from({ length: count }, (_, i) => ({
      kind: (i === 0 ? "cost_mismatch" : i % 2 === 0 ? "token_mismatch" : "missing_in_opengent") as
        | "cost_mismatch"
        | "token_mismatch"
        | "missing_in_opengent",
      backend_request_id: `REQ_${String(i).padStart(5, "0")}`,
      request_id: `og_${i}`,
      attempt_id: `att_${i}`,
      at: "2026-10-25T07:00:00Z",
      model: "gpt-5",
      ledger: { input_tokens: 100 + i, output_tokens: 50, cost: "0.01" },
      backend: { input_tokens: 100 + i, output_tokens: 55, actual_cost: "10" },
    }));

  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(caps(true) as never);
  const read = vi
    .spyOn(api.modelGateway, "getProviderReconciliation")
    .mockResolvedValueOnce(ok(report({ differences: makeDiffs(80) })) as never)
    .mockResolvedValueOnce(ok(report({ differences: makeDiffs(1500) })) as never);

  renderCard();
  await user.click(await screen.findByRole("button", { name: "生成报告" }));
  const smallTable = await screen.findByRole("table", { name: "差异" });
  expect(smallTable).not.toHaveAttribute("aria-rowcount");
  expect(within(smallTable).getAllByRole("row")).toHaveLength(81);

  await user.click(screen.getByRole("button", { name: "生成报告" }));
  await vi.waitFor(() =>
    expect(screen.getByRole("table", { name: "差异" })).toHaveAttribute("aria-rowcount", "1501"),
  );
  expect(read).toHaveBeenCalledTimes(2);
  const bigTable = screen.getByRole("table", { name: "差异" });
  const initialRows = within(bigTable).getAllByRole("row");
  expect(initialRows.length).toBeLessThan(40);
  expect(within(bigTable).getByText("REQ_00000")).toBeInTheDocument();
  expect(within(bigTable).queryByText("REQ_01499")).not.toBeInTheDocument();

  const scroller = bigTable.closest('[data-slot="table-container"]') as HTMLElement;
  expect(scroller).not.toBeNull();
  scroller.scrollTop = 750 * 72;
  fireEvent.scroll(scroller);
  await vi.waitFor(() => expect(within(bigTable).getByText("REQ_00750")).toBeInTheDocument());

  await user.click(screen.getByRole("combobox", { name: "按差异类型筛选" }));
  await user.click(await screen.findByRole("option", { name: "费用不一致" }));
  await vi.waitFor(() => expect(within(bigTable).getAllByRole("row")).toHaveLength(2));
  expect(bigTable).not.toHaveAttribute("aria-rowcount");
  expect(within(bigTable).getByText("REQ_00000")).toBeInTheDocument();
  expect(scroller.scrollTop).toBe(0);
});

it("preserves physical bottom scroll with sticky thead and adapts spacer offsets for variable-height rows via ResizeObserver", async () => {
  const user = userEvent.setup();
  const total = 120;
  const origRO = globalThis.ResizeObserver;
  let roCallback: ResizeObserverCallback | null = null;
  class ControllableRO {
    constructor(cb: ResizeObserverCallback) {
      roCallback = cb;
    }
    observe() {}
    unobserve() {}
    disconnect() {}
  }
  vi.stubGlobal("ResizeObserver", ControllableRO);
  try {
    const diffs = Array.from({ length: total }, (_, i) => ({
      kind: "token_mismatch" as const,
      backend_request_id: `LONG_REQ_${String(i).padStart(4, "0")}_${"x".repeat(32)}`,
      request_id: `og_${i}`,
      attempt_id: `att_${i}`,
      at: "2026-10-25T07:00:00Z",
      model: "gpt-5",
      ledger: { input_tokens: 100 + i, output_tokens: 50, cost: "0.01" },
      backend: { input_tokens: 100 + i, output_tokens: 55, actual_cost: "10" },
    }));

    vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(caps(true) as never);
    vi.spyOn(api.modelGateway, "getProviderReconciliation").mockResolvedValue(
      ok(report({ differences: diffs })) as never,
    );

    renderCard();
    await user.click(await screen.findByRole("button", { name: "生成报告" }));
    const table = await screen.findByRole("table", { name: "差异" });
    const scroller = table.closest('[data-slot="table-container"]') as HTMLElement;
    const thead = table.querySelector("thead") as HTMLElement;
    const headerHeight = 44;
    const viewportHeight = 400;
    const getBcrSpy = vi.spyOn(Element.prototype, "getBoundingClientRect");

    const rowHeightFor = (idx: number) => (idx < 20 ? 150 : 72);
    const emitVisibleRowHeights = () => {
      const rows = Array.from(table.querySelectorAll<HTMLElement>("[data-virtual-index]"));
      act(() => {
        roCallback?.(
          [
            {
              target: scroller,
              contentBoxSize: [{ blockSize: viewportHeight, inlineSize: 800 }],
              borderBoxSize: [{ blockSize: viewportHeight, inlineSize: 800 }],
              contentRect: { height: viewportHeight },
            } as unknown as ResizeObserverEntry,
            {
              target: thead,
              borderBoxSize: [{ blockSize: headerHeight, inlineSize: 800 }],
              contentRect: { height: headerHeight },
            } as unknown as ResizeObserverEntry,
            ...rows.map((row) => {
              const h = rowHeightFor(Number(row.dataset.virtualIndex));
              return {
                target: row,
                borderBoxSize: [{ blockSize: h, inlineSize: 800 }],
                contentRect: { height: h },
              } as unknown as ResizeObserverEntry;
            }),
          ],
          {} as ResizeObserver,
        );
      });
    };

    emitVisibleRowHeights();

    await vi.waitFor(() => {
      const spacers = table.querySelectorAll<HTMLElement>('tr[data-slot="table-spacer"] td');
      expect(spacers.length).toBeGreaterThan(0);
      const renderedCount = table.querySelectorAll("[data-virtual-index]").length;
      expect(renderedCount).toBeLessThan(20);
    });

    const scrollPastTallRows = 12 * 150;
    scroller.scrollTop = scrollPastTallRows;
    fireEvent.scroll(scroller);
    await vi.waitFor(() => expect(within(table).getByText(/LONG_REQ_0012_/)).toBeInTheDocument());
    emitVisibleRowHeights();

    await vi.waitFor(() => {
      const firstRendered = table.querySelector<HTMLElement>("[data-virtual-index]");
      const startIdx = Number(firstRendered?.dataset.virtualIndex ?? 0);
      expect(startIdx).toBeGreaterThan(0);
      const topSpacerTd = table.querySelector<HTMLElement>(
        'tbody > tr[data-slot="table-spacer"]:first-child td',
      );
      expect(topSpacerTd?.style.height).toBe(`${startIdx * 150}px`);
    });

    const totalBodyHeight = 20 * 150 + (total - 20) * 72;
    const physicalBottom = headerHeight + totalBodyHeight - viewportHeight;
    scroller.scrollTop = physicalBottom;
    fireEvent.scroll(scroller);

    await vi.waitFor(() => expect(within(table).getByText(/LONG_REQ_0119_/)).toBeInTheDocument());
    expect(scroller.scrollTop).toBe(physicalBottom);
    const bottomSpacer = table.querySelector('tbody > tr[data-slot="table-spacer"]:last-child');
    expect(bottomSpacer).toBeNull();
    expect(getBcrSpy).not.toHaveBeenCalled();
  } finally {
    vi.stubGlobal("ResizeObserver", origRO);
  }
});

it("clears cached row heights when report.differences is replaced in place with identical metadata and count", async () => {
  const user = userEvent.setup();
  const total = 120;
  const origRO = globalThis.ResizeObserver;
  let roCallback: ResizeObserverCallback | null = null;
  class ControllableRO {
    constructor(cb: ResizeObserverCallback) {
      roCallback = cb;
    }
    observe() {}
    unobserve() {}
    disconnect() {}
  }
  vi.stubGlobal("ResizeObserver", ControllableRO);
  try {
    const makeDiffs = (prefix: string) =>
      Array.from({ length: total }, (_, i) => ({
        kind: "token_mismatch" as const,
        backend_request_id: `${prefix}_${String(i).padStart(4, "0")}`,
        request_id: `og_${prefix}_${i}`,
        attempt_id: `att_${prefix}_${i}`,
        at: "2026-10-25T07:00:00Z",
        model: "gpt-5",
        ledger: { input_tokens: 100 + i, output_tokens: 50, cost: "0.01" },
        backend: { input_tokens: 100 + i, output_tokens: 55, actual_cost: "10" },
      }));

    const sharedMeta = {
      observed_at: "2026-10-25T08:00:00Z",
      compared_since: "2026-10-25T00:00:00Z",
      compared_until: "2026-10-25T07:58:00Z",
    };

    vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(caps(true) as never);
    vi.spyOn(api.modelGateway, "getProviderReconciliation").mockResolvedValueOnce(
      ok(report({ ...sharedMeta, differences: makeDiffs("FIRST") })) as never,
    );

    const qc = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    render(
      <QueryClientProvider client={qc}>
        <ReconciliationCard tenant="acme" provider={PROVIDER} />
      </QueryClientProvider>,
    );

    await user.click(await screen.findByRole("button", { name: "生成报告" }));
    const table = await screen.findByRole("table", { name: "差异" });
    const scroller = table.closest('[data-slot="table-container"]') as HTMLElement;
    const viewportHeight = 400;

    const rows = Array.from(table.querySelectorAll<HTMLElement>("[data-virtual-index]"));
    act(() => {
      roCallback?.(
        [
          {
            target: scroller,
            contentBoxSize: [{ blockSize: viewportHeight, inlineSize: 800 }],
            borderBoxSize: [{ blockSize: viewportHeight, inlineSize: 800 }],
            contentRect: { height: viewportHeight },
          } as unknown as ResizeObserverEntry,
          ...rows.map(
            (row) =>
              ({
                target: row,
                borderBoxSize: [{ blockSize: 180, inlineSize: 800 }],
                contentRect: { height: 180 },
              }) as unknown as ResizeObserverEntry,
          ),
        ],
        {} as ResizeObserver,
      );
    });

    scroller.scrollTop = 12 * 180;
    fireEvent.scroll(scroller);
    await vi.waitFor(() => {
      const firstRendered = table.querySelector<HTMLElement>("[data-virtual-index]");
      const startIdx = Number(firstRendered?.dataset.virtualIndex ?? 0);
      expect(startIdx).toBeGreaterThan(0);
      const topSpacerTd = table.querySelector<HTMLElement>(
        'tbody > tr[data-slot="table-spacer"]:first-child td',
      );
      expect(topSpacerTd?.style.height).toBe(`${startIdx * 180}px`);
    });

    scroller.scrollTop = 0;
    act(() => {
      qc.setQueryData(
        reconciliationQuery("acme", PROVIDER.id, "2026-10-25", "2026-10-25").queryKey,
        ok(report({ ...sharedMeta, differences: makeDiffs("SECOND") })),
      );
    });
    await vi.waitFor(() => expect(within(table).getByText("SECOND_0000")).toBeInTheDocument());
    expect(screen.getByRole("table", { name: "差异" })).toBe(table);

    scroller.scrollTop = 20 * 72;
    fireEvent.scroll(scroller);
    await vi.waitFor(() => {
      expect(within(table).getByText("SECOND_0020")).toBeInTheDocument();
      const firstRendered = table.querySelector<HTMLElement>("[data-virtual-index]");
      const startIdx = Number(firstRendered?.dataset.virtualIndex ?? 0);
      expect(startIdx).toBeGreaterThan(0);
      const topSpacerTd = table.querySelector<HTMLElement>(
        'tbody > tr[data-slot="table-spacer"]:first-child td',
      );
      expect(topSpacerTd?.style.height).toBe(`${startIdx * 72}px`);
    });
  } finally {
    vi.stubGlobal("ResizeObserver", origRO);
  }
});
