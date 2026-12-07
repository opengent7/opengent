import { OpenGentApiError } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { toast } from "~/components/ui/toast";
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
  it("shows empty state when route group is unpublished", async () => {
    renderPanel({
      route_group_id: BASE_GROUP.id,
      published: false,
      route_group_status: "draft",
      strategy: "order",
      gateway_reachable: true,
      checked_at: "2026-12-05T10:00:00Z",
      members: [],
    });

    expect(await screen.findByText("尚未发布，暂无运行态健康数据")).toBeInTheDocument();
  });

  it("renders live cooldown, sunk, slow-start, drain, TTFT/TPS and triggers scoped & group resets", async () => {
    const user = userEvent.setup();
    const { resetCooldown } = renderPanel(LIVE_HEALTH);

    const panel = await screen.findByTestId("route-group-health-panel");
    expect(within(panel).getByText("Gateway 在线")).toBeInTheDocument();
    expect(within(panel).getByText("Anthropic Primary")).toBeInTheDocument();
    expect(within(panel).getByText("部分降级")).toBeInTheDocument();
    expect(within(panel).getByText("触发限流")).toBeInTheDocument();
    expect(within(panel).getByText("限流沉底")).toBeInTheDocument();
    expect(within(panel).getByText("慢启动 1/2")).toBeInTheDocument();
    expect(within(panel).getAllByText("Drain 当前位").length).toBeGreaterThanOrEqual(1);
    expect(within(panel).getAllByText(/410 ms/).length).toBeGreaterThanOrEqual(1);
    expect(within(panel).getAllByText(/64\.2 tok\/s/).length).toBeGreaterThanOrEqual(1);

    // Per-account reset sends exact expected_revision_id + member_id + provider_id + backend_model + protocol + account_id (P1-3)
    const alphaRow = within(panel).getByText("key-alpha").closest("tr")!;
    await user.click(within(alphaRow).getByRole("button", { name: "重置冷却" }));
    await waitFor(() => expect(resetCooldown).toHaveBeenCalledTimes(1));
    expect(resetCooldown).toHaveBeenLastCalledWith({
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

    // Per-member reset sends exact expected_revision_id + expected_gateway_instance_id + member_id + provider_id + backend_model + protocol (P1-3)
    await user.click(within(panel).getByRole("button", { name: "重置成员冷却" }));
    await waitFor(() => expect(resetCooldown).toHaveBeenCalledTimes(2));
    expect(resetCooldown).toHaveBeenLastCalledWith({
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

    // Group-wide reset sends displayed expected_revision_id + expected_gateway_instance_id preconditions
    await user.click(within(panel).getByRole("button", { name: "重置全部冷却" }));
    await waitFor(() => expect(resetCooldown).toHaveBeenCalledTimes(3));
    expect(resetCooldown).toHaveBeenLastCalledWith({
      path: { route_group: "mrg_health" },
      body: {
        expected_revision_id: "mrr_2",
        expected_gateway_instance_id: "mgwinst_test_primary",
      },
    });

    // Drain cursor reset sends expected_revision_id + expected_gateway_instance_id + reset_drain: true + drain_only: true so cooldowns stay intact (P1-2)
    await user.click(within(panel).getByRole("button", { name: "重置 Drain 游标" }));
    await waitFor(() => expect(resetCooldown).toHaveBeenCalledTimes(4));
    expect(resetCooldown).toHaveBeenLastCalledWith({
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
      "路由组的已发布版本或当前命中的 Gateway 副本已变更",
    );
  });

  it("renders degraded partial-protocol account, unmetered RPM, and clock-skew-immune countdown (P2-10/P2-13/P2-14)", async () => {
    // Simulate severe browser clock skew: browser clock is 5 minutes ahead of server `until`,
    // yet `remaining_seconds: 60` must still display "1m" (not "即将恢复").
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
    expect(screen.getByRole("alert")).toHaveTextContent("当前无法连接 Gateway 运行态端点");
    expect(screen.getByRole("button", { name: "重置全部冷却" })).toBeDisabled();
    expect(screen.getByRole("button", { name: "重置 Drain 游标" })).toBeDisabled();
    expect(within(panel).queryByText("正常可调度")).not.toBeInTheDocument();
    expect(within(panel).queryByText(/RPM 不限/)).not.toBeInTheDocument();
    expect(within(panel).getAllByText("暂不可用").length).toBeGreaterThanOrEqual(2);
    expect(within(panel).getByText("RPM 上限 25（实时未知）")).toBeInTheDocument();
  });

  it("forwards sampled gateway_instance_id as expected_gateway_instance_id precondition on reset (P2-1)", async () => {
    const user = userEvent.setup();
    const { resetCooldown } = renderPanel({
      ...LIVE_HEALTH,
      gateway_instance_id: "mgwinst_replica_alpha",
    });

    await screen.findByTestId("route-group-health-panel");
    const row = screen.getByText("key-alpha").closest("tr")!;
    await user.click(within(row).getByRole("button", { name: "重置冷却" }));

    await waitFor(() => expect(resetCooldown).toHaveBeenCalledTimes(1));
    expect(resetCooldown).toHaveBeenLastCalledWith({
      path: { route_group: "mrg_health" },
      body: expect.objectContaining({
        expected_revision_id: "mrr_2",
        expected_gateway_instance_id: "mgwinst_replica_alpha",
        member_id: "mrm_1",
        provider_id: "mgw_a",
        account_id: "mga_1",
      }),
    });
  });

  it("reports slow-start count when only slow-start counters were cleared (P3-2)", async () => {
    const user = userEvent.setup();
    const toastAdd = vi.spyOn(toast, "add");
    const { resetCooldown } = renderPanel(LIVE_HEALTH);
    resetCooldown.mockResolvedValue({
      route_group_id: "mrg_health",
      revision_id: "mrr_2",
      cleared_cooldowns: 0,
      cleared_sunk: 0,
      cleared_slow_starts: 2,
      drain_reset: false,
      reset_at: "2026-12-05T10:01:00Z",
    });

    const panel = await screen.findByTestId("route-group-health-panel");
    const row = within(panel).getByText("key-alpha").closest("tr")!;
    await user.click(within(row).getByRole("button", { name: "重置冷却" }));

    await waitFor(() =>
      expect(toastAdd).toHaveBeenCalledWith({
        type: "success",
        title: "已清除 0 条冷却、0 条沉底状态与 2 条慢启动计数。",
      }),
    );
  });

  it("keeps live health read-only and disables all reset controls when legacy Gateway omits gateway_instance_id (P2-1)", async () => {
    const { resetCooldown } = renderPanel({
      ...LIVE_HEALTH,
      gateway_instance_id: undefined,
    });

    const panel = await screen.findByTestId("route-group-health-panel");
    // Health rows and live cooldown remain visible read-only
    expect(within(panel).getByText("Gateway 在线")).toBeInTheDocument();
    expect(within(panel).getByText("触发限流")).toBeInTheDocument();
    expect(within(panel).getByText("限流沉底")).toBeInTheDocument();

    // Legacy-replica banner is shown and every reset action is disabled/omitted
    expect(screen.getByRole("alert")).toHaveTextContent("未上报实例标识");
    expect(within(panel).getByRole("button", { name: "重置全部冷却" })).toBeDisabled();
    expect(within(panel).getByRole("button", { name: "重置 Drain 游标" })).toBeDisabled();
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
    expect(screen.getByRole("alert")).toHaveTextContent("可能已部分生效，已自动刷新运行态健康视图");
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

    // Fail the next manual refresh
    getHealth.mockRejectedValueOnce(new Error("transient gateway blip"));
    await user.click(within(panel).getByRole("button", { name: "刷新" }));

    const retryBtn = await screen.findByRole("button", { name: "重试" });
    expect(screen.getByRole("alert")).toBeInTheDocument();
    expect(within(panel).getByRole("button", { name: "刷新" })).toBeInTheDocument();
    expect(within(panel).getByRole("button", { name: "重置全部冷却" })).toBeDisabled();

    // Retry succeeds and clears the error banner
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

    // Simulate a publish-triggered query invalidation whose refetch fails
    await qc.invalidateQueries({
      queryKey: modelGatewayKeys.routeGroupHealth("acme", BASE_GROUP.id),
    });

    const retryBtn = await screen.findByRole("button", { name: "重试" });
    expect(screen.getByRole("alert")).toBeInTheDocument();

    // Clicking Retry recovers directly into the live published health panel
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
});
