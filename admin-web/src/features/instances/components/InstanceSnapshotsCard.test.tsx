import { OpenGentApiError } from "@opengent/sdk";
import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, renderHook, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { toast } from "~/components/ui/toast";
import { instanceKeys, useInstanceSnapshots } from "~/features/instances/api";
import { InstanceSnapshotsCard } from "~/features/instances/components/InstanceSnapshotsCard";
import { renderWithQueryClient } from "~/test/render";

type Instance = components["schemas"]["Instance"];
type Snapshot = components["schemas"]["Snapshot"];

const INSTANCE: Instance = {
  id: "ins_1",
  project_id: "prj_1",
  owner_id: "usr_1",
  name: "dev-1",
  state: "running",
  desired_state: "running",
  status_reason: "",
  status_message: "",
  pinned: false,
  instance_class: "medium",
  resources: { cpu_millis: 2000, memory_bytes: 4 * 1024 ** 3, disk_bytes: 20 * 1024 ** 3 },
  runtime_version_id: "rv_1",
  created_at: "2026-10-01T00:00:00Z",
  updated_at: "2026-10-01T00:00:00Z",
};

const makeSnap = (
  id: string,
  createdAt: string,
  status: Snapshot["status"] = "available",
): Snapshot => ({
  id,
  instance_id: "ins_1",
  project_id: "prj_1",
  owner_id: "usr_1",
  type: "manual",
  status,
  size_bytes: 1024,
  referenced_bytes: 1024,
  format_version: 2,
  created_at: createdAt,
});

describe("InstanceSnapshotsCard pagination", () => {
  beforeEach(() => {
    vi.restoreAllMocks();
  });

  afterEach(() => {
    vi.useRealTimers();
    Object.defineProperty(document, "hidden", { value: false, configurable: true });
  });

  it("windows snapshots and keeps the last action menu accessible", async () => {
    vi.spyOn(api.snapshots, "listInstance").mockResolvedValue({
      items: Array.from({ length: 1000 }, (_, i) => makeSnap("snap_" + i, INSTANCE.created_at)),
    });
    renderWithQueryClient(
      <InstanceSnapshotsCard tenant="acme" instance={INSTANCE} onRebuildFrom={vi.fn()} />,
    );
    const table = await screen.findByRole("table");
    expect(screen.getAllByRole("row").length).toBeLessThan(30);
    fireEvent.scroll(table.parentElement!, { target: { scrollTop: 64000 } });
    await userEvent.setup().click(await screen.findByRole("button", { name: /snap_999/ }));
    expect(await screen.findByRole("menu")).toBeVisible();
  });
  it("loads additional snapshot pages when next_page_token is returned", async () => {
    const user = userEvent.setup();
    const listSpy = vi
      .spyOn(api.snapshots, "listInstance")
      .mockResolvedValueOnce({
        items: [makeSnap("snp_newest", "2026-10-20T00:00:00Z")],
        next_page_token: "cursor_page_2",
      })
      .mockResolvedValueOnce({
        items: [makeSnap("snp_older", "2026-10-01T00:00:00Z")],
      });

    renderWithQueryClient(
      <InstanceSnapshotsCard tenant="acme" instance={INSTANCE} onRebuildFrom={vi.fn()} />,
    );

    const loadMore = await screen.findByRole("button", { name: /加载更多|Load more/ });
    expect(loadMore).toBeVisible();
    await user.click(loadMore);

    await waitFor(() =>
      expect(listSpy).toHaveBeenNthCalledWith(
        2,
        expect.objectContaining({
          query: expect.objectContaining({ page_size: 50, page_token: "cursor_page_2" }),
        }),
      ),
    );
    await waitFor(() =>
      expect(screen.queryByRole("button", { name: /加载更多|Load more/ })).not.toBeInTheDocument(),
    );
    expect(screen.getAllByRole("row")).toHaveLength(3);
  });

  it("clears confirm loading state, shows error toast, and invalidates views when snapshot deletion fails", async () => {
    const user = userEvent.setup();
    const listSpy = vi.spyOn(api.snapshots, "listInstance").mockResolvedValue({
      items: [makeSnap("snp_fail", "2026-10-20T00:00:00Z")],
    });
    const toastSpy = vi.spyOn(toast, "add");
    let rejectDelete!: (err: Error) => void;
    vi.spyOn(api.snapshots, "deleteInstance").mockImplementation(
      () =>
        new Promise<never>((_resolve, reject) => {
          rejectDelete = reject;
        }),
    );

    renderWithQueryClient(
      <InstanceSnapshotsCard tenant="acme" instance={INSTANCE} onRebuildFrom={vi.fn()} />,
    );

    await user.click(await screen.findByRole("button", { name: /snp_fail/ }));
    await user.click(await screen.findByRole("menuitem", { name: /删除|Delete/ }));

    const dialog = await screen.findByRole("alertdialog");
    const confirmBtn = dialog.querySelector<HTMLButtonElement>("button:last-of-type")!;
    expect(confirmBtn).toBeEnabled();

    await user.click(confirmBtn);
    await waitFor(() => expect(confirmBtn).toBeDisabled());

    rejectDelete(new OpenGentApiError(409, "CONFLICT", "snapshot delete failed"));

    await waitFor(() => expect(confirmBtn).toBeEnabled());
    expect(screen.getByRole("alertdialog")).toBeVisible();
    expect(toastSpy).toHaveBeenCalledWith(
      expect.objectContaining({ type: "error", title: expect.any(String) }),
    );
    await waitFor(() => expect(listSpy).toHaveBeenCalledTimes(2));
  });

  it("closes confirm dialog, shows success toast, and invalidates views when snapshot deletion succeeds", async () => {
    const user = userEvent.setup();
    const listSpy = vi.spyOn(api.snapshots, "listInstance").mockResolvedValue({
      items: [makeSnap("snp_ok", "2026-10-20T00:00:00Z")],
    });
    const toastSpy = vi.spyOn(toast, "add");
    const deleteSpy = vi
      .spyOn(api.snapshots, "deleteInstance")
      .mockResolvedValue(undefined as never);

    renderWithQueryClient(
      <InstanceSnapshotsCard tenant="acme" instance={INSTANCE} onRebuildFrom={vi.fn()} />,
    );

    await user.click(await screen.findByRole("button", { name: /snp_ok/ }));
    await user.click(await screen.findByRole("menuitem", { name: /删除|Delete/ }));

    const dialog = await screen.findByRole("alertdialog");
    const confirmBtn = dialog.querySelector<HTMLButtonElement>("button:last-of-type")!;
    await user.click(confirmBtn);

    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(deleteSpy).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      path: { instance: "ins_1", snapshot: "snp_ok" },
    });
    expect(toastSpy).toHaveBeenCalledWith(expect.objectContaining({ type: "success" }));
    await waitFor(() => expect(listSpy).toHaveBeenCalledTimes(2));
  });

  it("polls only page 0 (1 request/tick) on multi-page transitional snapshots, updates live, pauses while hidden, and stops once settled", async () => {
    vi.useFakeTimers();
    let uploading = true;
    const listSpy = vi.spyOn(api.snapshots, "listInstance").mockImplementation(async (args) => {
      const token = args.query?.page_token;
      if (!token) {
        return {
          items: [
            makeSnap("snp_0", "2026-10-20T00:00:00Z", uploading ? "uploading" : "available"),
            makeSnap("snp_1", "2026-10-19T00:00:00Z"),
          ],
          next_page_token: "p2",
        };
      }
      if (token === "p2") {
        return {
          items: [makeSnap("snp_2", "2026-10-18T00:00:00Z")],
          next_page_token: "p3",
        };
      }
      return {
        items: [makeSnap("snp_3", "2026-10-17T00:00:00Z")],
      };
    });

    renderWithQueryClient(
      <InstanceSnapshotsCard tenant="acme" instance={INSTANCE} onRebuildFrom={vi.fn()} />,
    );

    await act(async () => {
      await vi.advanceTimersByTimeAsync(50);
    });
    expect(screen.getByText("上传中")).toBeVisible();

    fireEvent.click(screen.getByRole("button", { name: /加载更多|Load more/ }));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(50);
    });
    expect(listSpy).toHaveBeenCalledTimes(2);
    expect(screen.getAllByRole("row")).toHaveLength(4);

    listSpy.mockClear();
    Object.defineProperty(document, "hidden", { value: true, configurable: true });
    document.dispatchEvent(new Event("visibilitychange"));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(30_000);
    });
    expect(listSpy).not.toHaveBeenCalled();

    uploading = false;
    Object.defineProperty(document, "hidden", { value: false, configurable: true });
    document.dispatchEvent(new Event("visibilitychange"));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(15_200);
    });

    expect(listSpy).toHaveBeenCalledTimes(1);
    expect(listSpy).toHaveBeenCalledWith(
      expect.objectContaining({
        query: { page_size: 50, page_token: undefined },
      }),
    );
    expect(screen.queryByText("上传中")).toBeNull();
    expect(screen.getAllByRole("row")).toHaveLength(4);

    listSpy.mockClear();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(45_000);
    });
    expect(listSpy).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole("button", { name: /加载更多|Load more/ }));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(50);
    });
    expect(listSpy).toHaveBeenCalledTimes(1);
    expect(listSpy).toHaveBeenLastCalledWith(
      expect.objectContaining({ query: { page_size: 50, page_token: "p3" } }),
    );
    expect(screen.getAllByRole("row")).toHaveLength(5);
  });

  it("disables Load More while an invalidation refetch is in flight so refreshing all pages is not cancelled", async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    let version = 1;
    let releaseV2Page0: (() => void) | undefined;
    vi.spyOn(api.snapshots, "listInstance").mockImplementation(async (args) => {
      const token = args.query?.page_token;
      if (version === 2 && !token) {
        await new Promise<void>((resolve) => {
          releaseV2Page0 = resolve;
        });
      }
      if (!token) {
        return {
          items: [makeSnap(`snp_p1_v${version}`, "2026-10-20T00:00:00Z")],
          next_page_token: "p2",
        };
      }
      return {
        items: [makeSnap(`snp_p2_v${version}`, "2026-10-19T00:00:00Z")],
        next_page_token: "p3",
      };
    });

    render(
      <QueryClientProvider client={client}>
        <InstanceSnapshotsCard tenant="acme" instance={INSTANCE} onRebuildFrom={vi.fn()} />
      </QueryClientProvider>,
    );

    const loadMore = await screen.findByRole("button", { name: /加载更多|Load more/ });
    fireEvent.click(loadMore);
    await waitFor(() => expect(screen.getAllByRole("row")).toHaveLength(3));

    version = 2;
    const invalidatePromise = client.invalidateQueries({
      queryKey: instanceKeys.detail("acme", "ins_1"),
    });
    await waitFor(() => expect(releaseV2Page0).toBeDefined());
    expect(screen.getByRole("button", { name: /加载更多|Load more/ })).toBeDisabled();

    releaseV2Page0?.();
    await invalidatePromise;
    await waitFor(() =>
      expect(screen.getByRole("button", { name: /加载更多|Load more/ })).toBeEnabled(),
    );
    expect(
      client.getQueryState([...instanceKeys.detail("acme", "ins_1"), "snapshots"])?.isInvalidated,
    ).toBe(false);
    client.clear();
  });

  it("recovers automatically from a multi-page error state via backoff refetch and resumes 1-request page-0 polling", async () => {
    vi.useFakeTimers();
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    let phase: "initial" | "fail" | "recover" | "settled" = "initial";
    const listSpy = vi.spyOn(api.snapshots, "listInstance").mockImplementation(async (args) => {
      const token = args.query?.page_token;
      if (phase === "fail") {
        throw new Error("503 temporary outage");
      }
      if (!token) {
        return {
          items: [
            makeSnap(
              "snp_4",
              "2026-10-20T00:00:00Z",
              phase === "settled" ? "available" : "uploading",
            ),
            makeSnap("snp_3", "2026-10-19T00:00:00Z"),
          ],
          next_page_token: "p2",
        };
      }
      return {
        items: [
          makeSnap("snp_2", "2026-10-18T00:00:00Z"),
          makeSnap("snp_1", "2026-10-17T00:00:00Z"),
        ],
      };
    });

    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    );
    const { result, unmount } = renderHook(() => useInstanceSnapshots("acme", "ins_err"), {
      wrapper,
    });

    await act(async () => {
      await vi.advanceTimersByTimeAsync(50);
    });
    await act(async () => {
      await result.current.fetchNextPage({ cancelRefetch: false });
      await vi.advanceTimersByTimeAsync(50);
    });
    expect(result.current.data?.pages).toHaveLength(2);

    phase = "fail";
    await act(async () => {
      await result.current.refetch();
      await vi.advanceTimersByTimeAsync(50);
    });
    expect(result.current.status).toBe("error");

    listSpy.mockClear();
    phase = "recover";
    await act(async () => {
      await vi.advanceTimersByTimeAsync(36_000);
    });
    expect(result.current.status).toBe("success");
    expect(listSpy).toHaveBeenCalledTimes(2);

    listSpy.mockClear();
    phase = "settled";
    await act(async () => {
      await vi.advanceTimersByTimeAsync(15_200);
    });
    expect(listSpy).toHaveBeenCalledTimes(1);
    expect(listSpy).toHaveBeenCalledWith(
      expect.objectContaining({ query: { page_size: 50, page_token: undefined } }),
    );
    expect(result.current.data?.pages[0]?.items[0]?.status).toBe("available");
    expect(result.current.data?.pages).toHaveLength(2);

    unmount();
    client.clear();
  });

  it("triggers a full refresh when a new snapshot head insertion shifts the page-0 boundary so no snapshot is dropped", async () => {
    vi.useFakeTimers();
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    let inserted = false;
    const listSpy = vi.spyOn(api.snapshots, "listInstance").mockImplementation(async (args) => {
      const token = args.query?.page_token;
      if (!inserted) {
        if (!token) {
          return {
            items: [
              makeSnap("snp_4", "2026-10-20T00:00:00Z", "uploading"),
              makeSnap("snp_3", "2026-10-19T00:00:00Z"),
            ],
            next_page_token: "t1",
          };
        }
        return {
          items: [
            makeSnap("snp_2", "2026-10-18T00:00:00Z"),
            makeSnap("snp_1", "2026-10-17T00:00:00Z"),
          ],
        };
      }
      if (!token) {
        return {
          items: [
            makeSnap("snp_5", "2026-10-21T00:00:00Z", "available"),
            makeSnap("snp_4", "2026-10-20T00:00:00Z", "available"),
          ],
          next_page_token: "t1_shifted",
        };
      }
      if (token === "t1_shifted") {
        return {
          items: [
            makeSnap("snp_3", "2026-10-19T00:00:00Z"),
            makeSnap("snp_2", "2026-10-18T00:00:00Z"),
          ],
          next_page_token: "t2_shifted",
        };
      }
      return {
        items: [makeSnap("snp_1", "2026-10-17T00:00:00Z")],
      };
    });

    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    );
    const { result, unmount } = renderHook(() => useInstanceSnapshots("acme", "ins_shift"), {
      wrapper,
    });

    await act(async () => {
      await vi.advanceTimersByTimeAsync(50);
    });
    await act(async () => {
      await result.current.fetchNextPage({ cancelRefetch: false });
      await vi.advanceTimersByTimeAsync(50);
    });
    expect(result.current.data?.pages.flatMap((p) => p.items.map((s) => s.id))).toEqual([
      "snp_4",
      "snp_3",
      "snp_2",
      "snp_1",
    ]);

    listSpy.mockClear();
    inserted = true;
    await act(async () => {
      await vi.advanceTimersByTimeAsync(15_200);
    });

    expect(result.current.data?.pages.flatMap((p) => p.items.map((s) => s.id))).toEqual([
      "snp_5",
      "snp_4",
      "snp_3",
      "snp_2",
    ]);
    await act(async () => {
      await result.current.fetchNextPage({ cancelRefetch: false });
      await vi.advanceTimersByTimeAsync(50);
    });
    expect(result.current.data?.pages.flatMap((p) => p.items.map((s) => s.id))).toEqual([
      "snp_5",
      "snp_4",
      "snp_3",
      "snp_2",
      "snp_1",
    ]);

    unmount();
    client.clear();
  });

  it("shares a single page-0 poller across concurrent useInstanceSnapshots hooks on the same query", async () => {
    vi.useFakeTimers();
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const listSpy = vi.spyOn(api.snapshots, "listInstance").mockImplementation(async (args) => {
      if (!args.query?.page_token) {
        return {
          items: [makeSnap("snp_live", "2026-10-20T00:00:00Z", "uploading")],
          next_page_token: "p2",
        };
      }
      return {
        items: [makeSnap("snp_old", "2026-10-19T00:00:00Z")],
      };
    });

    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    );
    const hookA = renderHook(() => useInstanceSnapshots("acme", "ins_shared"), { wrapper });
    const hookB = renderHook(() => useInstanceSnapshots("acme", "ins_shared"), { wrapper });

    await act(async () => {
      await vi.advanceTimersByTimeAsync(50);
    });
    await act(async () => {
      await hookA.result.current.fetchNextPage({ cancelRefetch: false });
    });

    listSpy.mockClear();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(15_200);
    });
    expect(listSpy).toHaveBeenCalledTimes(1);

    hookA.unmount();
    listSpy.mockClear();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(15_200);
    });
    expect(listSpy).toHaveBeenCalledTimes(1);

    hookB.unmount();
    listSpy.mockClear();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(30_000);
    });
    expect(listSpy).not.toHaveBeenCalled();

    client.clear();
  });

  it("mounts zero dropdown menus at rest and restores focus to the snapshot trigger on Escape", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.snapshots, "listInstance").mockResolvedValue({
      items: [
        makeSnap("snp_focus_1", "2026-10-20T00:00:00Z"),
        makeSnap("snp_focus_2", "2026-10-19T00:00:00Z"),
      ],
    });

    const { container } = renderWithQueryClient(
      <InstanceSnapshotsCard tenant="acme" instance={INSTANCE} onRebuildFrom={vi.fn()} />,
    );

    const trigger = await screen.findByRole("button", { name: /snp_focus_1/ });
    expect(container.querySelectorAll('[data-slot="dropdown-menu-trigger"]')).toHaveLength(0);

    trigger.focus();
    await user.keyboard("{ArrowDown}");
    expect(await screen.findByRole("menu")).toBeVisible();
    expect(container.querySelectorAll('[data-slot="dropdown-menu-trigger"]')).toHaveLength(1);

    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("menu")).toBeNull());
    await waitFor(() =>
      expect(document.activeElement).toBe(screen.getByRole("button", { name: /snp_focus_1/ })),
    );
  });
});
