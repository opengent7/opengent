import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { toast } from "~/components/ui/toast";
import {
  MySessionsPage,
  runSettledWithConcurrency,
} from "~/features/auth/components/MySessionsPage";
import "~/i18n";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

function makeSession(id: string, current: boolean) {
  return {
    id,
    device: current ? "MacBook Pro" : `Device ${id}`,
    ip: current ? "192.0.2.1" : "198.51.100.7",
    user_agent: current ? "Mozilla/5.0" : "ogctl/1.0",
    created_at: "2026-10-09T08:00:00Z",
    last_used_at: "2026-10-09T10:00:00Z",
    expires_at: "2026-11-09T08:00:00Z",
    current,
  };
}

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MySessionsPage />
    </QueryClientProvider>,
  );
}

describe("runSettledWithConcurrency", () => {
  it.each<{
    name: string;
    count: number;
    failIndices: number[];
    expectedPeakMax: number;
    expectedSucceeded: number;
    expectedFailed: number;
  }>([
    {
      name: "handles N=0 without invoking task",
      count: 0,
      failIndices: [],
      expectedPeakMax: 0,
      expectedSucceeded: 0,
      expectedFailed: 0,
    },
    {
      name: "handles N=1",
      count: 1,
      failIndices: [],
      expectedPeakMax: 1,
      expectedSucceeded: 1,
      expectedFailed: 0,
    },
    {
      name: "caps N=20 all-succeed runs at concurrency 6",
      count: 20,
      failIndices: [],
      expectedPeakMax: 6,
      expectedSucceeded: 20,
      expectedFailed: 0,
    },
    {
      name: "reports partial failures accurately while capping concurrency at 6",
      count: 20,
      failIndices: [0, 4, 7, 13, 19],
      expectedPeakMax: 6,
      expectedSucceeded: 15,
      expectedFailed: 5,
    },
    {
      name: "reports all failures accurately while capping concurrency at 6",
      count: 20,
      failIndices: Array.from({ length: 20 }, (_, i) => i),
      expectedPeakMax: 6,
      expectedSucceeded: 0,
      expectedFailed: 20,
    },
  ])(
    "$name",
    async ({ count, failIndices, expectedPeakMax, expectedSucceeded, expectedFailed }) => {
      const failSet = new Set(failIndices);
      const items = Array.from({ length: count }, (_, i) => i);
      const seen: number[] = [];
      let inFlight = 0;
      let peakInFlight = 0;

      const result = await runSettledWithConcurrency(items, 6, async (i) => {
        inFlight += 1;
        peakInFlight = Math.max(peakInFlight, inFlight);
        seen.push(i);
        await new Promise((resolve) => setTimeout(resolve, 2));
        inFlight -= 1;
        if (failSet.has(i)) throw new Error(`fail-${i}`);
      });

      expect(result).toEqual({ succeeded: expectedSucceeded, failed: expectedFailed });
      expect(peakInFlight).toBeLessThanOrEqual(expectedPeakMax);
      if (count >= 6) expect(peakInFlight).toBe(6);
      expect(seen.sort((a, b) => a - b)).toEqual(items);
    },
  );
});

describe("MySessionsPage", () => {
  it("lists active sessions, marks current device, and revokes another device with confirmation", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.me, "listMySessions").mockResolvedValue({
      items: [
        {
          id: "ses_cur",
          device: "MacBook Pro",
          ip: "192.0.2.1",
          user_agent: "Mozilla/5.0",
          created_at: "2026-10-10T08:00:00Z",
          last_used_at: "2026-10-10T09:00:00Z",
          expires_at: "2026-11-10T08:00:00Z",
          current: true,
        },
        {
          id: "ses_other",
          device: "Linux CLI",
          ip: "198.51.100.7",
          user_agent: "ogctl/1.0",
          created_at: "2026-10-09T08:00:00Z",
          last_used_at: "2026-10-09T10:00:00Z",
          expires_at: "2026-11-09T08:00:00Z",
          current: false,
        },
      ],
    });
    const revokeSpy = vi.spyOn(api.me, "revokeMySession").mockResolvedValue(undefined);

    renderPage();

    const curRow = await screen.findByRole("row", { name: /MacBook Pro/ });
    expect(within(curRow).getByText("当前设备")).toBeVisible();
    expect(within(curRow).queryByRole("button", { name: "注销设备" })).toBeNull();

    const otherRow = screen.getByRole("row", { name: /Linux CLI/ });
    await user.click(within(otherRow).getByRole("button", { name: "注销设备" }));

    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent("Linux CLI");
    await user.click(within(dialog).getByRole("button", { name: "注销设备" }));

    await waitFor(() => expect(revokeSpy).toHaveBeenCalledWith({ path: { session: "ses_other" } }));
  });

  it("hides revoke-others action when only the current session exists", async () => {
    vi.spyOn(api.me, "listMySessions").mockResolvedValue({
      items: [makeSession("ses_cur", true)],
    });

    renderPage();

    await screen.findByRole("row", { name: /MacBook Pro/ });
    expect(screen.queryByRole("button", { name: /注销其他/ })).toBeNull();
  });

  it.each<{
    name: string;
    otherCount: number;
    failCount: number;
    toastType: "success" | "warning";
  }>([
    {
      name: "revokes 1 other session and shows success toast",
      otherCount: 1,
      failCount: 0,
      toastType: "success",
    },
    {
      name: "revokes 20 other sessions with bounded concurrency <= 6 and shows success toast",
      otherCount: 20,
      failCount: 0,
      toastType: "success",
    },
    {
      name: "shows warning toast on partial failures across 20 sessions",
      otherCount: 20,
      failCount: 4,
      toastType: "warning",
    },
    {
      name: "shows warning toast when all 20 session revocations fail",
      otherCount: 20,
      failCount: 20,
      toastType: "warning",
    },
  ])("$name", async ({ otherCount, failCount, toastType }) => {
    const user = userEvent.setup();
    const others = Array.from({ length: otherCount }, (_, i) => makeSession(`ses_${i}`, false));
    vi.spyOn(api.me, "listMySessions").mockResolvedValue({
      items: [makeSession("ses_cur", true), ...others],
    });
    const toastSpy = vi.spyOn(toast, "add");
    let inFlight = 0;
    let peakInFlight = 0;
    const failIds = new Set(others.slice(0, failCount).map((s) => s.id));
    const revokeSpy = vi.spyOn(api.me, "revokeMySession").mockImplementation(async ({ path }) => {
      inFlight += 1;
      peakInFlight = Math.max(peakInFlight, inFlight);
      await new Promise((resolve) => setTimeout(resolve, 2));
      inFlight -= 1;
      if (failIds.has(path.session)) {
        throw new Error("revoke failed");
      }
      return undefined;
    });

    renderPage();

    await user.click(await screen.findByRole("button", { name: /注销其他/ }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "注销设备" }));

    await waitFor(() => expect(revokeSpy).toHaveBeenCalledTimes(otherCount));
    expect(peakInFlight).toBeLessThanOrEqual(6);
    if (otherCount >= 6) expect(peakInFlight).toBe(6);
    await waitFor(() =>
      expect(toastSpy).toHaveBeenCalledWith(expect.objectContaining({ type: toastType })),
    );
  });
});
