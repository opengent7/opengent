import { OpenGentApiError } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import {
  useInstanceEvents,
  useInstanceOperations,
  useInstanceSnapshots,
} from "~/features/instances/api";

function setOnline(online: boolean): void {
  Object.defineProperty(navigator, "onLine", { value: online, configurable: true });
  window.dispatchEvent(new Event(online ? "online" : "offline"));
}

afterEach(() => {
  setOnline(true);
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("startInfinitePage0Poll offline and 429 Retry-After resilience", () => {
  it("fires 0 doomed page-0 polls over 10 minutes offline across all 3 feeds and resumes on online", async () => {
    vi.useFakeTimers();
    const qc = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: 60_000 } },
    });
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={qc}>{children}</QueryClientProvider>
    );

    const listSnapshots = vi
      .spyOn(api.snapshots, "listInstance")
      .mockImplementation(
        async (args) =>
          (args.query?.page_token
            ? { items: [{ id: "snp_1", status: "available" }] }
            : { items: [{ id: "snp_0", status: "uploading" }], next_page_token: "s1" }) as never,
      );
    const listOperations = vi
      .spyOn(api.instances, "listOperations")
      .mockImplementation(
        async (args) =>
          (args.query?.page_token
            ? { items: [{ id: "op_1", status: "succeeded" }] }
            : { items: [{ id: "op_0", status: "running" }], next_page_token: "o1" }) as never,
      );
    const listEvents = vi
      .spyOn(api.instances, "listEvents")
      .mockImplementation(
        async (args) =>
          (args.query?.page_token
            ? { items: [{ seq: 1 }] }
            : { items: [{ seq: 2 }], next_page_token: "e1" }) as never,
      );

    const snapHook = renderHook(() => useInstanceSnapshots("acme", "ins_1"), { wrapper });
    const opsHook = renderHook(() => useInstanceOperations("acme", "ins_1", true), { wrapper });
    const evtHook = renderHook(() => useInstanceEvents("acme", "ins_1", true), { wrapper });

    await act(async () => {
      await vi.advanceTimersByTimeAsync(50);
    });
    await act(async () => {
      await Promise.all([
        snapHook.result.current.fetchNextPage(),
        opsHook.result.current.fetchNextPage(),
        evtHook.result.current.fetchNextPage(),
      ]);
    });

    listSnapshots.mockClear();
    listOperations.mockClear();
    listEvents.mockClear();

    setOnline(false);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(10 * 60_000);
    });
    const offlineCalls =
      listSnapshots.mock.calls.length +
      listOperations.mock.calls.length +
      listEvents.mock.calls.length;
    expect(offlineCalls).toBe(0);

    setOnline(true);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(16_000);
    });
    expect(listSnapshots.mock.calls.length).toBeGreaterThanOrEqual(1);
    expect(listOperations.mock.calls.length).toBeGreaterThanOrEqual(1);
    expect(listEvents.mock.calls.length).toBeGreaterThanOrEqual(1);

    snapHook.unmount();
    opsHook.unmount();
    evtHook.unmount();
    qc.clear();
  });

  it("honors 429 Retry-After cooldown in startInfinitePage0Poll even across online toggles", async () => {
    vi.useFakeTimers();
    const qc = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: 60_000 } },
    });
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={qc}>{children}</QueryClientProvider>
    );

    let pollCount = 0;
    const listOperations = vi
      .spyOn(api.instances, "listOperations")
      .mockImplementation(async (args) => {
        if (args.query?.page_token) {
          return { items: [{ id: "op_1", status: "succeeded" }] } as never;
        }
        pollCount += 1;
        if (pollCount === 2) {
          throw new OpenGentApiError(429, "RATE_LIMITED", "slow down", {
            retry_after_seconds: 90,
          });
        }
        return { items: [{ id: "op_0", status: "running" }], next_page_token: "o1" } as never;
      });

    const hook = renderHook(() => useInstanceOperations("acme", "ins_429", true), { wrapper });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(50);
    });
    await act(async () => {
      await hook.result.current.fetchNextPage();
    });
    listOperations.mockClear();

    await act(async () => {
      await vi.advanceTimersByTimeAsync(15_500);
    });
    expect(listOperations).toHaveBeenCalledTimes(1);

    setOnline(false);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(5_000);
    });
    setOnline(true);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(75_000);
    });
    expect(listOperations).toHaveBeenCalledTimes(1);

    await act(async () => {
      await vi.advanceTimersByTimeAsync(15_000);
    });
    expect(listOperations).toHaveBeenCalledTimes(2);

    hook.unmount();
    qc.clear();
  });
});
