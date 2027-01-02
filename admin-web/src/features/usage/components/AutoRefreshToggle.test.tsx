import { act, fireEvent, screen } from "@testing-library/react";
import { afterEach, it, vi, expect } from "vite-plus/test";
import { renderWithQueryClient } from "~/test/render";
import { buildQuery, buildsQuery, recentBuildsPageQuery } from "~/features/custom-images/api";
import { sshInstallQuery } from "~/features/machines/api";
import { AutoRefreshToggle } from "./AutoRefreshToggle";

function setDocumentHidden(hidden: boolean) {
  Object.defineProperty(document, "hidden", { value: hidden, configurable: true });
  Object.defineProperty(document, "visibilityState", {
    value: hidden ? "hidden" : "visible",
    configurable: true,
  });
  document.dispatchEvent(new Event("visibilitychange"));
}

function setOnlineState(online: boolean) {
  Object.defineProperty(navigator, "onLine", { value: online, configurable: true });
  window.dispatchEvent(new Event(online ? "online" : "offline"));
}

afterEach(() => {
  setDocumentHidden(false);
  setOnlineState(true);
  vi.useRealTimers();
  vi.restoreAllMocks();
});

it("backs off active builds and installs on 503 and pauses only when fetchStatus is paused", () => {
  const ssh = sshInstallQuery("a", "t", "i");
  expect(ssh.refetchOnWindowFocus).toBe(false);
  for (const options of [
    buildQuery("a", "b"),
    buildsQuery("a", "i"),
    recentBuildsPageQuery("a", "i"),
    ssh,
  ]) {
    const interval = options.refetchInterval;
    if (typeof interval !== "function") throw new Error("missing interval");
    const state = {
      status: "success",
      fetchStatus: "idle",
      data: { status: "building", items: [{ status: "building" }] },
      error: new Error("503"),
    };
    const query = { state } as never;
    setOnlineState(true);
    const base = interval(query);
    expect(base).toBeGreaterThan(0);
    state.status = "error";
    expect(interval(query)).toBeGreaterThan(Number(base));
    setOnlineState(false);
    expect(interval(query)).toBeGreaterThan(Number(base));
    state.fetchStatus = "paused";
    expect(interval(query)).toBe(false);
  }
});

it("pauses interval timer while offline and resumes cleanly on online, skipping fetching and backed-off ticks", async () => {
  vi.useFakeTimers();
  let intervalCallbackCalls = 0;
  const origSetInterval = window.setInterval.bind(window);
  vi.spyOn(window, "setInterval").mockImplementation(((fn: TimerHandler, ms?: number) => {
    return origSetInterval(() => {
      intervalCallbackCalls += 1;
      if (typeof fn === "function") fn();
    }, ms);
  }) as typeof window.setInterval);

  setOnlineState(false);
  const queryKey = ["tenant", "a", "usage"];
  const { queryClient, unmount } = renderWithQueryClient(
    <AutoRefreshToggle queryKey={queryKey} label="Refresh" intervalMs={1000} />,
  );
  const refetch = vi.spyOn(queryClient, "refetchQueries").mockResolvedValue();
  queryClient.setQueryData(queryKey, 1);
  const query = queryClient.getQueryCache().find({ queryKey })!;
  fireEvent.click(screen.getByRole("button"));
  const tick = () =>
    act(async () => {
      await vi.advanceTimersByTimeAsync(1000);
    });
  await act(async () => {
    await vi.advanceTimersByTimeAsync(60_000);
  });
  expect(intervalCallbackCalls).toBe(0);
  expect(refetch).not.toHaveBeenCalled();

  setOnlineState(true);
  query.setState({ fetchStatus: "fetching" });
  await tick();
  query.setState({
    fetchStatus: "idle",
    status: "error",
    errorUpdatedAt: Date.now(),
    errorUpdateCount: 1,
  });
  await tick();
  expect(refetch).not.toHaveBeenCalled();
  await tick();
  await tick();
  expect(refetch).toHaveBeenCalled();

  intervalCallbackCalls = 0;
  refetch.mockClear();
  setOnlineState(false);
  await act(async () => {
    await vi.advanceTimersByTimeAsync(60_000);
  });
  expect(intervalCallbackCalls).toBe(0);
  expect(refetch).not.toHaveBeenCalled();
  unmount();
});

it("clears the interval timer when the tab is hidden and resumes when visible again", async () => {
  vi.useFakeTimers();
  let intervalCallbackCalls = 0;
  const origSetInterval = window.setInterval.bind(window);
  vi.spyOn(window, "setInterval").mockImplementation(((fn: TimerHandler, ms?: number) => {
    return origSetInterval(() => {
      intervalCallbackCalls += 1;
      if (typeof fn === "function") fn();
    }, ms);
  }) as typeof window.setInterval);

  const queryKey = ["tenant", "a", "usage-visibility"];
  const { queryClient, unmount } = renderWithQueryClient(
    <AutoRefreshToggle queryKey={queryKey} label="Refresh" intervalMs={10_000} />,
  );
  const refetch = vi.spyOn(queryClient, "refetchQueries").mockResolvedValue();
  queryClient.setQueryData(queryKey, 1);

  setDocumentHidden(true);
  fireEvent.click(screen.getByRole("button"));
  await act(async () => {
    await vi.advanceTimersByTimeAsync(60_000);
  });
  expect(intervalCallbackCalls).toBe(0);
  expect(refetch).not.toHaveBeenCalled();

  setDocumentHidden(false);
  await act(async () => {
    await vi.advanceTimersByTimeAsync(10_000);
  });
  expect(intervalCallbackCalls).toBe(1);
  expect(refetch).toHaveBeenCalledTimes(1);

  setDocumentHidden(true);
  intervalCallbackCalls = 0;
  refetch.mockClear();
  await act(async () => {
    await vi.advanceTimersByTimeAsync(60_000);
  });
  expect(intervalCallbackCalls).toBe(0);
  expect(refetch).not.toHaveBeenCalled();

  unmount();
});
