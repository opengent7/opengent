import { OpenGentApiError } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import {
  modelGatewayKeys,
  type RouteGroup,
  type RouteGroupHealth,
} from "~/features/model-gateway/api";
import { RouteGroupHealthPanel } from "~/features/model-gateway/components/RouteGroupHealthPanel";

afterEach(() => vi.restoreAllMocks());

const BASE_GROUP: RouteGroup = {
  id: "mrg_health",
  name: "Claude 主路由",
  model_slug: "claude-sonnet",
  description: "",
  strategy: "drain",
  status: "published",
  draft_version: 2,
  published_revision_id: "mrr_2",
  members: [],
  allowed_project_ids: [],
  created_at: "2026-12-05T08:00:00Z",
  updated_at: "2026-12-05T08:00:00Z",
};

const LIVE_HEALTH: RouteGroupHealth = {
  route_group_id: "mrg_health",
  published: true,
  route_group_status: "published",
  revision_id: "mrr_2",
  revision_no: 2,
  strategy: "drain",
  gateway_reachable: true,
  gateway_instance_id: "mgwinst_test_primary",
  checked_at: "2026-12-05T10:00:00Z",
  members: [
    {
      member_index: 0,
      member_id: "mrm_1",
      provider_id: "mgw_a",
      provider_name: "Anthropic Primary",
      provider_kind: "native",
      provider_status: "active",
      backend_model: "claude-sonnet-5",
      protocol: "anthropic",
      priority: 0,
      weight: 1,
      enabled: true,
      status: "degraded",
      drain_active: true,
      ttft_ms: 410,
      tps: 64.2,
      accounts: [
        {
          account_id: "mga_1",
          account_label: "key-alpha",
          account_status: "active",
          status: "cooling",
          inflight: 0,
          queued: 0,
          max_concurrency: 10,
          recent_rpm: 15,
          max_rpm: 60,
          decayed_tokens: 42000,
          sunk: true,
          slow_starts: 1,
          cooldown: {
            scope: "model",
            reason: "rate_limited",
            by: "retry-after",
            until: new Date(Date.now() + 95_000).toISOString(),
            remaining_seconds: 95,
            failures: 2,
          },
        },
        {
          account_id: "mga_2",
          account_label: "key-beta",
          account_status: "active",
          status: "healthy",
          inflight: 2,
          queued: 0,
          max_concurrency: 10,
          recent_rpm: 8,
          max_rpm: 60,
          decayed_tokens: 18500,
          sunk: false,
          slow_starts: 0,
          drain_active: true,
          ttft_ms: 410,
          tps: 64.2,
        },
      ],
    },
  ],
};

function renderPanel(health: RouteGroupHealth) {
  const getHealth = vi.spyOn(api.modelRouteGroups, "getHealth").mockResolvedValue(health);
  const resetCooldown = vi.spyOn(api.modelRouteGroups, "resetCooldown").mockResolvedValue({
    route_group_id: BASE_GROUP.id,
    revision_id: "mrr_2",
    cleared_cooldowns: 1,
    cleared_sunk: 1,
    cleared_slow_starts: 1,
    drain_reset: false,
    reset_at: "2026-12-05T10:00:05Z",
  });
  const qc = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  const res = render(
    <QueryClientProvider client={qc}>
      <RouteGroupHealthPanel tenant="acme" group={BASE_GROUP} />
    </QueryClientProvider>,
  );
  return { ...res, getHealth, resetCooldown };
}

describe("RouteGroupHealthPanel", () => {
  it("renders live cooldown, sunk, slow-start, drain, TTFT/TPS and triggers scoped & group resets", async () => {
    const user = userEvent.setup();
    const { resetCooldown } = renderPanel(LIVE_HEALTH);

    const panel = await screen.findByTestId("route-group-health-panel");
    expect(within(panel).getByText("模型网关在线")).toBeInTheDocument();
    expect(within(panel).getByText("Anthropic Primary")).toBeInTheDocument();
    expect(within(panel).getByText("部分降级")).toBeInTheDocument();
    expect(within(panel).getByText("触发限流")).toBeInTheDocument();
    expect(within(panel).getByText("限流后移")).toBeInTheDocument();
    expect(within(panel).getByText("慢启动 1/2")).toBeInTheDocument();
    expect(within(panel).getAllByText("正在用尽当前成员").length).toBeGreaterThanOrEqual(1);
    expect(within(panel).getAllByText(/410 ms/).length).toBeGreaterThanOrEqual(1);
    expect(within(panel).getAllByText(/64\.2 Token\/秒/).length).toBeGreaterThanOrEqual(1);

    const alphaRow = within(panel).getByText("key-alpha").closest("tr")!;
    await user.click(within(alphaRow).getByRole("button", { name: "重置冷却" }));
    await waitFor(() => expect(resetCooldown).toHaveBeenCalledTimes(1));
    expect(resetCooldown).toHaveBeenLastCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      path: { route_group: "mrg_health" },
      body: {
        expected_revision_id: "mrr_2",
        expected_gateway_instance_id: "mgwinst_test_primary",
        member_id: "mrm_1",
        provider_id: "mgw_a",
        backend_model: "claude-sonnet-5",
        protocol: "anthropic",
        account_id: "mga_1",
      },
    });

    await user.click(within(panel).getByRole("button", { name: "重置成员冷却" }));
    await waitFor(() => expect(resetCooldown).toHaveBeenCalledTimes(2));
    expect(resetCooldown).toHaveBeenLastCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      path: { route_group: "mrg_health" },
      body: {
        expected_revision_id: "mrr_2",
        expected_gateway_instance_id: "mgwinst_test_primary",
        member_id: "mrm_1",
        provider_id: "mgw_a",
        backend_model: "claude-sonnet-5",
        protocol: "anthropic",
      },
    });

    await user.click(within(panel).getByRole("button", { name: "重置全部冷却" }));
    await waitFor(() => expect(resetCooldown).toHaveBeenCalledTimes(3));
    expect(resetCooldown).toHaveBeenLastCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      path: { route_group: "mrg_health" },
      body: {
        expected_revision_id: "mrr_2",
        expected_gateway_instance_id: "mgwinst_test_primary",
      },
    });

    await user.click(within(panel).getByRole("button", { name: "重置用尽切换" }));
    await waitFor(() => expect(resetCooldown).toHaveBeenCalledTimes(4));
    expect(resetCooldown).toHaveBeenLastCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      path: { route_group: "mrg_health" },
      body: {
        expected_revision_id: "mrr_2",
        expected_gateway_instance_id: "mgwinst_test_primary",
        reset_drain: true,
        drain_only: true,
      },
    });
  });

  it("refreshes health view automatically when reset returns 409 CONFLICT (stale revision)", async () => {
    const user = userEvent.setup();
    const { getHealth, resetCooldown } = renderPanel(LIVE_HEALTH);
    resetCooldown.mockRejectedValueOnce(
      new OpenGentApiError(409, "CONFLICT", "published revision changed", {
        expected_revision_id: "mrr_2",
        current_revision_id: "mrr_3",
      }),
    );

    const panel = await screen.findByTestId("route-group-health-panel");
    expect(getHealth).toHaveBeenCalledTimes(1);
    await user.click(within(panel).getByRole("button", { name: "重置全部冷却" }));

    await waitFor(() => expect(getHealth).toHaveBeenCalledTimes(2));
    expect(screen.getByRole("alert")).toHaveTextContent(
      "路由组已重新发布或模型网关已切换，状态已刷新",
    );
  });

  it("renders degraded partial-protocol account, unmetered RPM, and clock-skew-immune countdown (P2-10/P2-13/P2-14)", async () => {
    const skewedUntil = new Date(Date.now() - 240_000).toISOString();
    renderPanel({
      ...LIVE_HEALTH,
      members: [
        {
          ...LIVE_HEALTH.members[0]!,
          provider_kind: "external_connector",
          status: "degraded",
          accounts: [
            {
              account_id: "",
              account_label: "Sub2API Backend",
              account_status: "connection",
              status: "degraded",
              inflight: 3,
              queued: 0,
              max_concurrency: 0,
              max_rpm: 0,
              decayed_tokens: 0,
              sunk: false,
              slow_starts: 0,
              cooldown: {
                scope: "protocol",
                reason: "auth",
                by: "auth",
                protocol: "anthropic",
                until: skewedUntil,
                remaining_seconds: 60,
                failures: 1,
              },
            },
          ],
        },
      ],
    });

    const panel = await screen.findByTestId("route-group-health-panel");
    expect(within(panel).getAllByText("部分降级").length).toBeGreaterThanOrEqual(2);
    expect(within(panel).getByText("1m")).toBeInTheDocument();
    expect(within(panel).queryByText("即将恢复")).not.toBeInTheDocument();
    expect(within(panel).getByText("并发 3（不限）")).toBeInTheDocument();
    expect(within(panel).getByText("RPM 不限（未计量）")).toBeInTheDocument();
  });

  it("sends explicit cooling protocol on external-connector row reset and omits protocol on member-level reset", async () => {
    const user = userEvent.setup();
    const { resetCooldown } = renderPanel({
      ...LIVE_HEALTH,
      members: [
        {
          ...LIVE_HEALTH.members[0]!,
          provider_kind: "external_connector",
          protocol: "chat",
          status: "degraded",
          accounts: [
            {
              account_id: "",
              account_label: "Sub2API Backend",
              account_status: "connection",
              status: "degraded",
              inflight: 0,
              queued: 0,
              max_concurrency: 0,
              max_rpm: 0,
              decayed_tokens: 0,
              sunk: false,
              slow_starts: 0,
              cooldown: {
                scope: "protocol",
                reason: "auth",
                by: "auth",
                protocol: "anthropic",
                until: new Date(Date.now() + 60_000).toISOString(),
                remaining_seconds: 60,
                failures: 1,
              },
            },
          ],
        },
      ],
    });

    const panel = await screen.findByTestId("route-group-health-panel");
    const row = within(panel).getByText("Sub2API Backend").closest("tr")!;
    await user.click(within(row).getByRole("button", { name: "重置冷却" }));
    await waitFor(() => expect(resetCooldown).toHaveBeenCalledTimes(1));
    expect(resetCooldown).toHaveBeenLastCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      path: { route_group: "mrg_health" },
      body: {
        expected_revision_id: "mrr_2",
        expected_gateway_instance_id: "mgwinst_test_primary",
        member_id: "mrm_1",
        provider_id: "mgw_a",
        backend_model: "claude-sonnet-5",
        protocol: "anthropic",
      },
    });

    await user.click(within(panel).getByRole("button", { name: "重置成员冷却" }));
    await waitFor(() => expect(resetCooldown).toHaveBeenCalledTimes(2));
    expect(resetCooldown).toHaveBeenLastCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      path: { route_group: "mrg_health" },
      body: {
        expected_revision_id: "mrr_2",
        expected_gateway_instance_id: "mgwinst_test_primary",
        member_id: "mrm_1",
        provider_id: "mgw_a",
        backend_model: "claude-sonnet-5",
      },
    });
  });

  it("shows offline banner, hides misleading Ready/RPM-unlimited labels, and disables reset controls when Gateway is unreachable", async () => {
    renderPanel({
      ...LIVE_HEALTH,
      gateway_reachable: false,
      members: [
        {
          ...LIVE_HEALTH.members[0]!,
          status: "unknown",
          accounts: [
            {
              ...LIVE_HEALTH.members[0]!.accounts[0]!,
              status: "unknown",
              inflight: 0,
              max_concurrency: 0,
              recent_rpm: undefined,
              max_rpm: 25,
              cooldown: undefined,
              sunk: false,
              slow_starts: 0,
            },
          ],
        },
      ],
    });

    const panel = await screen.findByTestId("route-group-health-panel");
    expect(screen.getByRole("alert")).toHaveTextContent("当前无法连接模型网关");
    expect(screen.getByRole("button", { name: "重置全部冷却" })).toBeDisabled();
    expect(screen.getByRole("button", { name: "重置用尽切换" })).toBeDisabled();
    expect(within(panel).queryByText("正常可调度")).not.toBeInTheDocument();
    expect(within(panel).queryByText(/RPM 不限/)).not.toBeInTheDocument();
    expect(within(panel).getAllByText("暂不可用").length).toBeGreaterThanOrEqual(2);
    expect(within(panel).getByText("RPM 上限 25（实时未知）")).toBeInTheDocument();
  });

  it("keeps live health read-only and disables all reset controls when legacy Gateway omits gateway_instance_id (P2-1)", async () => {
    const { resetCooldown } = renderPanel({
      ...LIVE_HEALTH,
      gateway_instance_id: undefined,
    });

    const panel = await screen.findByTestId("route-group-health-panel");
    expect(within(panel).getByText("模型网关在线")).toBeInTheDocument();
    expect(within(panel).getByText("触发限流")).toBeInTheDocument();
    expect(within(panel).getByText("限流后移")).toBeInTheDocument();

    expect(screen.getByRole("alert")).toHaveTextContent(
      "当前连接的模型网关是旧版本，实时健康视图只读",
    );
    expect(within(panel).getByRole("button", { name: "重置全部冷却" })).toBeDisabled();
    expect(within(panel).getByRole("button", { name: "重置用尽切换" })).toBeDisabled();
    expect(within(panel).queryByRole("button", { name: "重置成员冷却" })).not.toBeInTheDocument();
    expect(within(panel).queryByRole("button", { name: "重置冷却" })).not.toBeInTheDocument();
    expect(resetCooldown).not.toHaveBeenCalled();
  });

  it("refreshes health view and displays partial-effect warning when reset fails with outcome_unknown (P2-3)", async () => {
    const user = userEvent.setup();
    const { getHealth, resetCooldown } = renderPanel(LIVE_HEALTH);
    resetCooldown.mockRejectedValueOnce(
      new OpenGentApiError(503, "UNAVAILABLE", "cooldown reset outcome is unknown", {
        reason: "outcome_unknown",
        outcome_unknown: true,
        cleared_cooldowns: 1,
      }),
    );

    const panel = await screen.findByTestId("route-group-health-panel");
    expect(getHealth).toHaveBeenCalledTimes(1);
    await user.click(within(panel).getByRole("button", { name: "重置全部冷却" }));

    await waitFor(() => expect(getHealth).toHaveBeenCalledTimes(2));
    expect(screen.getByRole("alert")).toHaveTextContent("冷却可能只重置了一部分，状态已刷新");
  });

  it("omits protocol for account-wide cooldown resets on legacy external-connector snapshots without member_id (v14 P2-3)", async () => {
    const user = userEvent.setup();
    const { resetCooldown } = renderPanel({
      ...LIVE_HEALTH,
      members: [
        {
          ...LIVE_HEALTH.members[0]!,
          member_id: undefined,
          provider_kind: "external_connector",
          provider_name: "Sub2API Legacy",
          protocol: "chat",
          accounts: [
            {
              account_id: "",
              account_label: "Sub2API Legacy Connection",
              account_status: "active",
              status: "cooling",
              inflight: 0,
              queued: 0,
              decayed_tokens: 0,
              max_concurrency: 0,
              max_rpm: 0,
              sunk: false,
              slow_starts: 0,
              cooldown: {
                scope: "account",
                reason: "rate_limited",
                by: "retry-after",
                until: new Date(Date.now() + 60_000).toISOString(),
                remaining_seconds: 60,
                failures: 1,
              },
            },
          ],
        },
      ],
    });

    const panel = await screen.findByTestId("route-group-health-panel");
    const row = within(panel).getByText("Sub2API Legacy Connection").closest("tr")!;
    await user.click(within(row).getByRole("button", { name: "重置冷却" }));
    await waitFor(() => expect(resetCooldown).toHaveBeenCalledTimes(1));
    expect(resetCooldown).toHaveBeenLastCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      path: { route_group: "mrg_health" },
      body: {
        expected_revision_id: "mrr_2",
        expected_gateway_instance_id: "mgwinst_test_primary",
        member_index: 0,
        provider_id: "mgw_a",
        backend_model: "claude-sonnet-5",
      },
    });

    await user.click(within(panel).getByRole("button", { name: "重置成员冷却" }));
    await waitFor(() => expect(resetCooldown).toHaveBeenCalledTimes(2));
    expect(resetCooldown).toHaveBeenLastCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      path: { route_group: "mrg_health" },
      body: {
        expected_revision_id: "mrr_2",
        expected_gateway_instance_id: "mgwinst_test_primary",
        member_index: 0,
        provider_id: "mgw_a",
        backend_model: "claude-sonnet-5",
      },
    });
  });

  it("keeps Refresh and Retry controls visible after a failed manual health refresh and recovers on Retry (v15 P3-4)", async () => {
    const user = userEvent.setup();
    const { getHealth } = renderPanel(LIVE_HEALTH);

    const panel = await screen.findByTestId("route-group-health-panel");
    expect(getHealth).toHaveBeenCalledTimes(1);

    getHealth.mockRejectedValueOnce(new Error("transient gateway blip"));
    await user.click(within(panel).getByRole("button", { name: "刷新" }));

    const retryBtn = await screen.findByRole("button", { name: "重试" });
    expect(screen.getByRole("alert")).toBeInTheDocument();
    expect(within(panel).getByRole("button", { name: "刷新" })).toBeInTheDocument();
    expect(within(panel).getByRole("button", { name: "重置全部冷却" })).toBeDisabled();

    getHealth.mockResolvedValueOnce(LIVE_HEALTH);
    await user.click(retryBtn);
    await waitFor(() => expect(getHealth).toHaveBeenCalledTimes(3));
    await waitFor(() =>
      expect(screen.queryByRole("button", { name: "重试" })).not.toBeInTheDocument(),
    );
    expect(within(panel).getByRole("button", { name: "重置全部冷却" })).toBeEnabled();
  });

  it("shows error alert and Retry button when a refetch fails on a cached unpublished draft snapshot (v16 P3-2)", async () => {
    const user = userEvent.setup();
    const draftHealth = {
      ...LIVE_HEALTH,
      published: false,
      route_group_status: "draft" as const,
      revision_id: undefined,
      revision_no: undefined,
      members: [],
    };
    const qc = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    const getHealth = vi
      .spyOn(api.modelRouteGroups, "getHealth")
      .mockResolvedValueOnce(draftHealth)
      .mockRejectedValueOnce(new Error("post-publish refetch failed"))
      .mockResolvedValueOnce(LIVE_HEALTH);
    render(
      <QueryClientProvider client={qc}>
        <RouteGroupHealthPanel tenant="acme" group={BASE_GROUP} />
      </QueryClientProvider>,
    );

    expect(await screen.findByText("尚未发布，暂无运行态健康数据")).toBeInTheDocument();

    await qc.invalidateQueries({
      queryKey: modelGatewayKeys.routeGroupHealth("acme", BASE_GROUP.id),
    });

    const retryBtn = await screen.findByRole("button", { name: "重试" });
    expect(screen.getByRole("alert")).toBeInTheDocument();

    await user.click(retryBtn);
    expect(await screen.findByTestId("route-group-health-panel")).toBeInTheDocument();
    expect(getHealth).toHaveBeenCalledTimes(3);
  });

  it("exposes Refresh in the unpublished view and transitions to live health after another admin publishes (v19 P3)", async () => {
    const user = userEvent.setup();
    const draftHealth = {
      ...LIVE_HEALTH,
      published: false,
      route_group_status: "draft" as const,
      revision_id: undefined,
      revision_no: undefined,
      members: [],
    };
    const qc = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    const getHealth = vi
      .spyOn(api.modelRouteGroups, "getHealth")
      .mockResolvedValueOnce(draftHealth)
      .mockResolvedValueOnce(LIVE_HEALTH);
    render(
      <QueryClientProvider client={qc}>
        <RouteGroupHealthPanel tenant="acme" group={BASE_GROUP} />
      </QueryClientProvider>,
    );

    expect(await screen.findByText("尚未发布，暂无运行态健康数据")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "刷新" }));
    expect(await screen.findByTestId("route-group-health-panel")).toBeInTheDocument();
    expect(getHealth).toHaveBeenCalledTimes(2);
  });

  it("virtualizes member accounts above 40 rows with sticky header and updates visible slice on scroll", async () => {
    const accounts = Array.from({ length: 80 }, (_, idx) => ({
      account_id: `mga_${idx}`,
      account_label: `acct-${String(idx).padStart(3, "0")}`,
      account_status: "active" as const,
      status: "healthy" as const,
      inflight: 0,
      queued: 0,
      max_concurrency: 10,
      recent_rpm: 1,
      max_rpm: 60,
      decayed_tokens: 0,
      sunk: false,
      slow_starts: 0,
    }));

    const { container } = renderPanel({
      ...LIVE_HEALTH,
      members: [
        {
          ...LIVE_HEALTH.members[0]!,
          status: "healthy",
          accounts,
        },
      ],
    });

    const memberCard = await screen.findByTestId("route-member-health-0");
    expect(within(memberCard).queryByRole("button", { expanded: true })).not.toBeInTheDocument();
    expect(within(memberCard).getByText("acct-000")).toBeInTheDocument();
    expect(within(memberCard).queryByText("acct-079")).not.toBeInTheDocument();
    const initialRows = memberCard.querySelectorAll("tbody tr:not([aria-hidden='true'])").length;
    expect(initialRows).toBeLessThan(30);

    const thead = memberCard.querySelector("thead");
    expect(thead?.className).toContain("sticky");
    expect(thead?.className).toContain("top-0");

    const scroller = container.querySelector('[data-slot="table-container"]') as HTMLDivElement;
    expect(scroller.className).toContain("max-h-96");
    scroller.scrollTop = 64 * 70;
    fireEvent.scroll(scroller);

    await waitFor(() => expect(within(memberCard).getByText("acct-079")).toBeInTheDocument());
    expect(within(memberCard).queryByText("acct-000")).not.toBeInTheDocument();
  });

  it("collapses healthy secondary members when total rows exceed 100 and leaks zero 1Hz countdown timers when unmounted", async () => {
    vi.useFakeTimers({
      toFake: ["setInterval", "clearInterval", "Date"],
    });
    const makeAccounts = (prefix: string, count: number, cooling: boolean) =>
      Array.from({ length: count }, (_, idx) => ({
        account_id: `${prefix}_${idx}`,
        account_label: `${prefix}-key-${idx}`,
        account_status: "active" as const,
        status: cooling ? ("cooling" as const) : ("healthy" as const),
        inflight: 0,
        queued: 0,
        max_concurrency: 10,
        recent_rpm: 1,
        max_rpm: 60,
        decayed_tokens: 0,
        sunk: false,
        slow_starts: 0,
        ...(cooling
          ? {
              cooldown: {
                scope: "model" as const,
                reason: "rate_limited" as const,
                by: "retry-after" as const,
                until: new Date(Date.now() + 90_000).toISOString(),
                remaining_seconds: 90,
                failures: 1,
              },
            }
          : {}),
      }));

    const { unmount } = renderPanel({
      ...LIVE_HEALTH,
      members: [
        {
          ...LIVE_HEALTH.members[0]!,
          member_index: 0,
          provider_id: "mgw_0",
          provider_name: "Primary Healthy",
          status: "healthy",
          accounts: makeAccounts("m0", 40, false),
        },
        {
          ...LIVE_HEALTH.members[0]!,
          member_index: 1,
          provider_id: "mgw_1",
          provider_name: "Secondary Cooling",
          status: "degraded",
          accounts: makeAccounts("m1", 35, true),
        },
        {
          ...LIVE_HEALTH.members[0]!,
          member_index: 2,
          provider_id: "mgw_2",
          provider_name: "Secondary Healthy",
          status: "healthy",
          accounts: makeAccounts("m2", 40, false),
        },
      ],
    });

    const m0 = await screen.findByTestId("route-member-health-0");
    const m1 = screen.getByTestId("route-member-health-1");
    const m2 = screen.getByTestId("route-member-health-2");

    expect(within(m0).getByText("m0-key-0")).toBeInTheDocument();
    expect(within(m1).getByText("m1-key-0")).toBeInTheDocument();
    expect(within(m2).queryByText("m2-key-0")).not.toBeInTheDocument();

    const m2Toggle = within(m2).getByRole("button", { name: /Secondary Healthy/ });
    expect(m2Toggle).toHaveAttribute("aria-expanded", "false");
    fireEvent.click(m2Toggle);
    expect(m2Toggle).toHaveAttribute("aria-expanded", "true");
    expect(within(m2).getByText("m2-key-0")).toBeInTheDocument();

    expect(vi.getTimerCount()).toBeGreaterThan(0);

    const m1Toggle = within(m1).getByRole("button", { name: /Secondary Cooling/ });
    act(() => {
      fireEvent.click(m1Toggle);
    });
    expect(m1Toggle).toHaveAttribute("aria-expanded", "false");
    expect(within(m1).queryByText("m1-key-0")).not.toBeInTheDocument();
    expect(vi.getTimerCount()).toBe(0);

    unmount();
    vi.useRealTimers();
  });

  it("auto-expands a manually collapsed healthy member when a refresh transitions it to degraded/cooling", async () => {
    const makeAccounts = (prefix: string, count: number, cooling: boolean) =>
      Array.from({ length: count }, (_, idx) => ({
        account_id: `${prefix}_${idx}`,
        account_label: `${prefix}-key-${idx}`,
        account_status: "active" as const,
        status: cooling && idx === 0 ? ("cooling" as const) : ("healthy" as const),
        inflight: 0,
        queued: 0,
        max_concurrency: 10,
        recent_rpm: 1,
        max_rpm: 60,
        decayed_tokens: 0,
        sunk: false,
        slow_starts: 0,
        ...(cooling && idx === 0
          ? {
              cooldown: {
                scope: "model" as const,
                reason: "rate_limited" as const,
                by: "retry-after" as const,
                until: new Date(Date.now() + 90_000).toISOString(),
                remaining_seconds: 90,
                failures: 1,
              },
            }
          : {}),
      }));

    const buildHealth = (member0Degraded: boolean): RouteGroupHealth => ({
      ...LIVE_HEALTH,
      members: [
        {
          ...LIVE_HEALTH.members[0]!,
          member_index: 0,
          provider_id: "mgw_0",
          provider_name: "Primary Member",
          status: member0Degraded ? "degraded" : "healthy",
          accounts: makeAccounts("m0", 55, member0Degraded),
        },
        {
          ...LIVE_HEALTH.members[0]!,
          member_index: 1,
          provider_id: "mgw_1",
          provider_name: "Backup Member",
          status: "healthy",
          accounts: makeAccounts("m1", 55, false),
        },
      ],
    });

    const getHealth = vi
      .spyOn(api.modelRouteGroups, "getHealth")
      .mockResolvedValueOnce(buildHealth(false))
      .mockResolvedValueOnce(buildHealth(false))
      .mockResolvedValueOnce(buildHealth(true));
    const qc = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });

    render(
      <QueryClientProvider client={qc}>
        <RouteGroupHealthPanel tenant="acme" group={BASE_GROUP} />
      </QueryClientProvider>,
    );

    const m0 = await screen.findByTestId("route-member-health-0");
    expect(within(m0).getByText("m0-key-0")).toBeInTheDocument();

    const m0Toggle = within(m0).getByRole("button", { name: /Primary Member/ });
    fireEvent.click(m0Toggle);
    expect(m0Toggle).toHaveAttribute("aria-expanded", "false");
    expect(within(m0).queryByText("m0-key-0")).not.toBeInTheDocument();

    await qc.invalidateQueries({
      queryKey: modelGatewayKeys.routeGroupHealth("acme", BASE_GROUP.id),
    });
    await waitFor(() => expect(getHealth).toHaveBeenCalledTimes(2));
    expect(m0Toggle).toHaveAttribute("aria-expanded", "false");
    expect(within(m0).queryByText("m0-key-0")).not.toBeInTheDocument();

    await qc.invalidateQueries({
      queryKey: modelGatewayKeys.routeGroupHealth("acme", BASE_GROUP.id),
    });
    await waitFor(() => expect(getHealth).toHaveBeenCalledTimes(3));
    await waitFor(() => expect(m0Toggle).toHaveAttribute("aria-expanded", "true"));
    expect(within(m0).getByText("m0-key-0")).toBeInTheDocument();
  });

  it("virtualizes 500 outage members, caps auto-expanded degraded cards at 5, and supports the degraded-only filter", async () => {
    const user = userEvent.setup();
    const members = Array.from({ length: 500 }, (_, i) => ({
      ...LIVE_HEALTH.members[0]!,
      member_index: i,
      member_id: `mrm_outage_${i}`,
      provider_id: `mgw_${i}`,
      provider_name: `Outage Provider ${String(i).padStart(3, "0")}`,
      status: i % 2 === 0 ? ("degraded" as const) : ("healthy" as const),
      accounts: [
        {
          ...LIVE_HEALTH.members[0]!.accounts[0]!,
          account_id: `acct_${i}`,
          account_label: `key-${String(i).padStart(3, "0")}`,
          status: i % 2 === 0 ? ("cooling" as const) : ("healthy" as const),
          sunk: i % 2 === 0,
          slow_starts: i % 2 === 0 ? 1 : 0,
          cooldown: i % 2 === 0 ? LIVE_HEALTH.members[0]!.accounts[0]!.cooldown : undefined,
        },
      ],
    }));

    renderPanel({ ...LIVE_HEALTH, members });

    const list = await screen.findByTestId("route-health-members-list");
    expect(list.querySelectorAll("[data-virtual-index]").length).toBeLessThan(30);
    const expandedCards = list.querySelectorAll('button[aria-expanded="true"]');
    expect(expandedCards.length).toBeLessThanOrEqual(5);
    const bottomSpacer = list.querySelector('div[data-slot="list-spacer"]:last-child');
    expect(bottomSpacer?.className).toContain("shrink-0");

    const filterBtn = screen.getByTestId("route-health-degraded-filter");
    expect(filterBtn).toHaveAttribute("aria-pressed", "false");
    await user.click(filterBtn);
    expect(filterBtn).toHaveAttribute("aria-pressed", "true");
    expect(within(list).queryByText("Outage Provider 001")).toBeNull();
    expect(within(list).getByText("Outage Provider 000")).toBeVisible();
  });
});
