import "~/i18n";

import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { EgressReapplyCard } from "~/features/machines/components/EgressReapplyCard";
import { i18n } from "~/i18n";

vi.mock("@tanstack/react-router", () => ({
  Link: ({
    children,
    params,
  }: {
    children?: ReactNode;
    params?: { tenantSlug?: string; instanceId?: string };
  }) => (
    <a href={`/t/${params?.tenantSlug ?? ""}/instances/${params?.instanceId ?? ""}`}>{children}</a>
  ),
}));

type ReapplyItem = components["schemas"]["EgressReapplyItem"];

function makeItems(count: number, prefix = "box"): ReapplyItem[] {
  const statuses: ReapplyItem["status"][] = ["applied", "not_running", "unsupported", "failed"];
  return Array.from({ length: count }, (_, i) => ({
    instance_id: `${prefix}_${i}`,
    name: `${prefix}-${i}`,
    state: i % 4 === 1 ? "stopped" : "running",
    status: statuses[i % statuses.length]!,
    message: i % 4 === 3 ? `err-${i}` : "",
  }));
}

function setup(tenant = "acme") {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  return render(
    <QueryClientProvider client={client}>
      <EgressReapplyCard tenant={tenant} targetId="tgt_1" />
    </QueryClientProvider>,
  );
}

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("EgressReapplyCard", () => {
  it("renders all rows without virtual spacers for <= 50 items and counts statuses in a single pass", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.targets, "reapplySandboxEgress").mockResolvedValue({
      target_id: "tgt_1",
      driver: "docker",
      supported: true,
      items: makeItems(8),
    });

    const { container } = setup();
    await user.click(
      screen.getByRole("button", { name: i18n.t("sandboxSwitches:reapply.action") }),
    );

    expect(
      await screen.findByText(
        i18n.t("sandboxSwitches:reapply.summary", {
          applied: 2,
          notRunning: 2,
          unsupported: 2,
          failed: 2,
        }),
      ),
    ).toBeVisible();
    expect(container.querySelectorAll("tbody tr")).toHaveLength(8);
    expect(container.querySelectorAll("tbody tr[aria-hidden='true']")).toHaveLength(0);
    expect(screen.getByRole("link", { name: "box-0" })).toHaveAttribute(
      "href",
      "/t/acme/instances/box_0",
    );
  });

  it("virtualizes tbody rows when items exceed 50 while summarizing all items", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.targets, "reapplySandboxEgress").mockResolvedValue({
      target_id: "tgt_1",
      driver: "docker",
      supported: true,
      items: makeItems(200),
    });

    const { container } = setup();
    await user.click(
      screen.getByRole("button", { name: i18n.t("sandboxSwitches:reapply.action") }),
    );

    expect(
      await screen.findByText(
        i18n.t("sandboxSwitches:reapply.summary", {
          applied: 50,
          notRunning: 50,
          unsupported: 50,
          failed: 50,
        }),
      ),
    ).toBeVisible();

    const dataRows = container.querySelectorAll("tbody tr[data-slot='table-row']");
    expect(dataRows.length).toBeGreaterThan(0);
    expect(dataRows.length).toBeLessThan(40);
    expect(screen.getByText("box-0")).toBeVisible();
    expect(screen.queryByText("box-199")).toBeNull();

    const scroller = container.querySelector("[data-slot='table-container']") as HTMLDivElement;
    expect(scroller).not.toBeNull();
    Object.defineProperty(scroller, "scrollTop", { value: 180 * 48, writable: true });
    fireEvent.scroll(scroller);

    await vi.waitFor(() => {
      expect(screen.getByText("box-185")).toBeVisible();
    });
    expect(screen.queryByText("box-0")).toBeNull();
    expect(container.querySelectorAll("tbody tr[aria-hidden='true']").length).toBeGreaterThan(0);
  });

  it("resets scrollTop and virtual window to row 0 on consecutive > 50-item results", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.targets, "reapplySandboxEgress")
      .mockResolvedValueOnce({
        target_id: "tgt_1",
        driver: "docker",
        supported: true,
        items: makeItems(200, "run1"),
      })
      .mockResolvedValueOnce({
        target_id: "tgt_1",
        driver: "docker",
        supported: true,
        items: makeItems(200, "run2"),
      });

    const { container } = setup();
    const button = screen.getByRole("button", { name: i18n.t("sandboxSwitches:reapply.action") });
    await user.click(button);
    expect(await screen.findByText("run1-0")).toBeVisible();

    const firstScroller = container.querySelector(
      "[data-slot='table-container']",
    ) as HTMLDivElement;
    Object.defineProperty(firstScroller, "scrollTop", { value: 180 * 48, writable: true });
    fireEvent.scroll(firstScroller);
    await vi.waitFor(() => {
      expect(screen.getByText("run1-185")).toBeVisible();
    });
    expect(screen.queryByText("run1-0")).toBeNull();

    await user.click(button);
    expect(await screen.findByText("run2-0")).toBeVisible();
    expect(screen.queryByText("run2-185")).toBeNull();
    expect(screen.queryByText("run1-185")).toBeNull();

    const nextScroller = container.querySelector("[data-slot='table-container']") as HTMLDivElement;
    expect(nextScroller.scrollTop).toBe(0);
    const spacerRows = container.querySelectorAll("tbody tr[aria-hidden='true']");
    expect(spacerRows).toHaveLength(1);
  });
});
