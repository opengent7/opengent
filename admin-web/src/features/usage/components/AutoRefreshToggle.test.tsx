import { act, fireEvent, screen } from "@testing-library/react";
import { afterEach, it, vi, expect } from "vite-plus/test";
import { renderWithQueryClient } from "~/test/render";
import { buildQuery, buildsQuery, recentBuildsPageQuery } from "~/features/custom-images/api";
import { sshInstallQuery } from "~/features/machines/api";
import { AutoRefreshToggle } from "./AutoRefreshToggle";

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

it("backs off active builds and installs on 503 and stops offline", () => {
  const online = vi.spyOn(navigator, "onLine", "get");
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
      data: { status: "building", items: [{ status: "building" }] },
      error: new Error("503"),
    };
    const query = { state } as never;
    online.mockReturnValue(true);
    const base = interval(query);
    expect(base).toBeGreaterThan(0);
    state.status = "error";
    expect(interval(query)).toBeGreaterThan(Number(base));
    online.mockReturnValue(false);
    expect(interval(query)).toBe(false);
  }
});

it("skips offline, fetching and backed-off usage ticks and resumes", async () => {
  vi.useFakeTimers();
  const online = vi.spyOn(navigator, "onLine", "get").mockReturnValue(false);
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
  await tick();
  online.mockReturnValue(true);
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
  unmount();
});
