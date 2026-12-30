import type { components } from "@opengent/sdk";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { GatewayHealthOverviewBody } from "~/features/model-gateway/components/GatewayHealthOverviewPage";
import { renderWithQueryClient } from "~/test/render";

type GlobalRouteHealthList = components["schemas"]["ModelRouteGroupGlobalHealthList"];

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children, className }: { children?: ReactNode; className?: string }) => (
    <a href="#mock" className={className}>
      {children}
    </a>
  ),
}));

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

const NOW = "2026-12-10T08:00:00Z";

function makeGlobalHealth(count: number, accountsPerGroup = 1): GlobalRouteHealthList {
  return {
    gateway_reachable: true,
    items: Array.from({ length: count }, (_, i) => ({
      route_group_id: `mrg_${String(i).padStart(4, "0")}`,
      name: `Group ${String(i).padStart(4, "0")}`,
      model_slug: `model-${i}`,
      strategy: "order",
      health: {
        gateway_reachable: true,
        gateway_instance_id: "gw_1",
        revision_id: "rev_1",
        checked_at: NOW,
        members: [
          {
            provider_id: "mgw_1",
            provider_name: "Provider 1",
            backend_model: `gpt-5-${i}`,
            status: "degraded",
            accounts: Array.from({ length: accountsPerGroup }, (_, a) => ({
              account_id: `acc_${i}_${a}`,
              account_label: `Key ${i}-${a}`,
              inflight: 1,
              queued: 0,
              sunk: false,
              slow_starts: 0,
              cooldown: {
                reason: "rate_limited",
                scope: "model",
                remaining_seconds: 10,
              },
            })),
          },
        ],
      },
    })),
  } as unknown as GlobalRouteHealthList;
}

describe("GatewayHealthOverviewBody progressive cap and timers", () => {
  it("renders all 20 route groups at page boundary without a show-more footer", async () => {
    vi.spyOn(api.modelRouteGroups, "listHealth").mockResolvedValue(makeGlobalHealth(20));

    renderWithQueryClient(<GatewayHealthOverviewBody tenant="acme" />);

    expect(await screen.findByTestId("health-overview-group-mrg_0000")).toBeInTheDocument();
    expect(screen.getByTestId("health-overview-group-mrg_0019")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "显示更多" })).toBeNull();
    expect(screen.getByRole("switch", { name: /自动刷新/ })).toBeChecked();
  });

  it("caps 500 cooling groups to 20 initially while preserving global totals and expanding progressively", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.modelRouteGroups, "listHealth").mockResolvedValue(makeGlobalHealth(500));
    const resetSpy = vi.spyOn(api.modelRouteGroups, "resetCooldown").mockResolvedValue({
      cleared_cooldowns: 1,
      cleared_sunk: 0,
      cleared_slow_starts: 0,
    } as never);

    renderWithQueryClient(<GatewayHealthOverviewBody tenant="acme" />);

    expect(await screen.findByTestId("health-overview-group-mrg_0000")).toBeInTheDocument();
    expect(document.querySelectorAll('[data-testid^="health-overview-group-"]')).toHaveLength(20);
    expect(screen.queryByTestId("health-overview-group-mrg_0020")).toBeNull();
    expect(screen.getByText("当前显示 20 / 500 项")).toBeVisible();
    expect(screen.getAllByText("500").length).toBeGreaterThanOrEqual(3);

    const firstCard = screen.getByTestId("health-overview-group-mrg_0000");
    await user.click(within(firstCard).getByRole("button", { name: "重置全部冷却" }));
    await waitFor(() => expect(resetSpy).toHaveBeenCalledTimes(1));

    await user.click(screen.getByRole("button", { name: "显示更多" }));
    expect(document.querySelectorAll('[data-testid^="health-overview-group-"]')).toHaveLength(40);
    expect(screen.getByTestId("health-overview-group-mrg_0039")).toBeInTheDocument();
    expect(screen.getByText("当前显示 40 / 500 项")).toBeVisible();
  });

  it("caps per-card cooling accounts at 12 and advances countdowns cleanly to recovering", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval", "Date"] });
    vi.setSystemTime(new Date(NOW));
    vi.spyOn(api.modelRouteGroups, "listHealth").mockResolvedValue(makeGlobalHealth(1, 20));

    renderWithQueryClient(<GatewayHealthOverviewBody tenant="acme" />);

    const card = await screen.findByTestId("health-overview-group-mrg_0000");
    expect(within(card).getByText("Key 0-0")).toBeInTheDocument();
    expect(within(card).queryByText("Key 0-12")).toBeNull();
    expect(within(card).getByText("当前显示 12 / 20 项")).toBeVisible();
    expect(within(card).getAllByText("10s")).toHaveLength(12);

    await act(async () => {
      vi.advanceTimersByTime(1000);
    });
    expect(within(card).getAllByText("9s")).toHaveLength(12);

    await act(async () => {
      vi.advanceTimersByTime(9000);
    });
    expect(within(card).getAllByText("即将恢复")).toHaveLength(12);
  });
});
