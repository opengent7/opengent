import { OpenGentApiError, OpenGentOperationError } from "@opengent/sdk";
import { InfiniteQueryObserver, QueryClient } from "@tanstack/react-query";
import { renderHook, waitFor } from "@testing-library/react";
import { act } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";

const mocks = vi.hoisted(() => ({
  upgrade: vi.fn(),
  archive: vi.fn(),
  rebuild: vi.fn(),
  stop: vi.fn(),
  getOperation: vi.fn(),
  listSnapshots: vi.fn(),
  listOperations: vi.fn(),
  listEvents: vi.fn(),
  invalidateQueries: vi.fn(() => Promise.resolve()),
  navigate: vi.fn(),
  restore: vi.fn(),
  toastAdd: vi.fn(() => "toast"),
  toastUpdate: vi.fn(),
  toastClose: vi.fn(),
  transfer: vi.fn(),
}));

vi.mock("~/api/client", () => ({
  api: {
    instances: {
      upgrade: mocks.upgrade,
      archive: mocks.archive,
      rebuild: mocks.rebuild,
      restore: mocks.restore,
      stop: mocks.stop,
      transfer: mocks.transfer,
      getOperation: mocks.getOperation,
      listOperations: mocks.listOperations,
      listEvents: mocks.listEvents,
    },
    snapshots: {
      listInstance: mocks.listSnapshots,
    },
  },
}));

vi.mock("~/components/ui/toast", () => ({
  toast: { add: mocks.toastAdd, update: mocks.toastUpdate, close: mocks.toastClose },
}));

vi.mock("@tanstack/react-router", () => ({
  useRouter: () => ({ navigate: mocks.navigate }),
}));

vi.mock("@tanstack/react-query", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@tanstack/react-query")>();
  return {
    ...actual,
    useQueryClient: () => ({ invalidateQueries: mocks.invalidateQueries }),
  };
});

import { advanceSessionEpoch } from "~/features/auth/session";
import { dashboardKeys } from "~/features/dashboard/api";
import {
  instanceEventsQuery,
  instanceKeys,
  instanceOperationsQuery,
  instanceSnapshotsQuery,
  mergeInfiniteFirstPage,
} from "~/features/instances/api";
import {
  abortActiveOperationPollers,
  BULK_ACTION_CONCURRENCY,
  BULK_POLL_BATCH_SIZE,
  invalidateInstanceViews,
  isTransientPollError,
  MAX_CONSECUTIVE_POLL_ERRORS,
  useBulkInstanceAction,
  useInstanceAction,
} from "~/features/instances/useInstanceAction";
import { operationKeys } from "~/features/operations/api";

function setDocumentHidden(hidden: boolean): void {
  Object.defineProperty(document, "hidden", { value: hidden, configurable: true });
  Object.defineProperty(document, "visibilityState", {
    value: hidden ? "hidden" : "visible",
    configurable: true,
  });
  document.dispatchEvent(new Event("visibilitychange"));
}

beforeEach(() => {
  vi.clearAllMocks();
  setDocumentHidden(false);
  mocks.archive.mockResolvedValue({ operation: { id: "op_archive", status: "queued" } });
  mocks.restore.mockResolvedValue({ operation: { id: "op_restore", status: "queued" } });
  mocks.transfer.mockResolvedValue({ id: "ins_1", name: "Development" });
  mocks.getOperation.mockResolvedValue({ id: "op_1", status: "succeeded" });
});

afterEach(() => {
  abortActiveOperationPollers();
  setDocumentHidden(false);
  vi.useRealTimers();
});

describe("invalidateInstanceViews", () => {
  it("invalidates the affected instance and dashboard without touching unrelated details or usage", async () => {
    const queryClient = new QueryClient();
    const listKey = instanceKeys.list("acme", {});
    const detailKey = instanceKeys.detail("acme", "ins_1");
    const otherDetail = instanceKeys.detail("acme", "ins_2");
    const logsKey = instanceKeys.logs("acme", "ins_1", 200);
    const dashboardKey = dashboardKeys.instanceStats("acme");
    const dashboardOpsUserKey = dashboardKeys.operations("acme", "user");
    const dashboardOpsAllKey = dashboardKeys.operations("acme");
    const opsListKey = operationKeys.list("acme", {});
    const opDetailKey = operationKeys.detail("acme", "op_1");
    const usageKey = dashboardKeys.usage("acme", "Asia/Shanghai");
    for (const key of [
      listKey,
      detailKey,
      otherDetail,
      logsKey,
      dashboardKey,
      dashboardOpsUserKey,
      dashboardOpsAllKey,
      opsListKey,
      opDetailKey,
      usageKey,
    ]) {
      queryClient.setQueryData(key, {});
    }

    await invalidateInstanceViews(queryClient, "acme", ["ins_1"]);

    expect(queryClient.getQueryState(listKey)?.isInvalidated).toBe(true);
    expect(queryClient.getQueryState(detailKey)?.isInvalidated).toBe(true);
    expect(queryClient.getQueryState(otherDetail)?.isInvalidated).toBe(false);
    expect(queryClient.getQueryState(logsKey)?.isInvalidated).toBe(false);
    expect(queryClient.getQueryState(dashboardKey)?.isInvalidated).toBe(true);
    expect(queryClient.getQueryState(dashboardOpsUserKey)?.isInvalidated).toBe(true);
    expect(queryClient.getQueryState(dashboardOpsAllKey)?.isInvalidated).toBe(true);
    expect(queryClient.getQueryState(opsListKey)?.isInvalidated).toBe(true);
    expect(queryClient.getQueryState(opDetailKey)?.isInvalidated).toBe(false);
    expect(queryClient.getQueryState(usageKey)?.isInvalidated).toBe(false);
  });

  it("narrows detail subqueries per action and trims multi-page infinite feeds to page 0 before invalidating", async () => {
    const queryClient = new QueryClient();
    const detail = instanceKeys.detail("acme", "ins_1");
    const snapshotsKey = [...detail, "snapshots"];
    const operationsKey = [...detail, "operations"];
    const eventsKey = [...detail, "events"];
    const capsKey = [...detail, "capabilities"];
    const secretsKey = [...detail, "secret-bindings"];
    const agentVersionsKey = [...detail, "agent-versions"];

    const tenPages = {
      pages: Array.from({ length: 10 }, (_, i) => ({
        items: [{ id: `item_${i}` }],
        next_page_token: i < 9 ? `p${i + 1}` : undefined,
      })),
      pageParams: [undefined, ...Array.from({ length: 9 }, (_, i) => `p${i + 1}`)],
    };

    const seed = () => {
      queryClient.setQueryData(detail, { id: "ins_1" });
      queryClient.setQueryData(snapshotsKey, tenPages);
      queryClient.setQueryData(operationsKey, tenPages);
      queryClient.setQueryData(eventsKey, tenPages);
      queryClient.setQueryData(capsKey, { items: [] });
      queryClient.setQueryData(secretsKey, { items: [] });
      queryClient.setQueryData(agentVersionsKey, { items: [] });
    };

    seed();
    await invalidateInstanceViews(queryClient, "acme", ["ins_1"], { action: "stop" });

    expect(queryClient.getQueryState(detail)?.isInvalidated).toBe(true);
    expect(queryClient.getQueryState(operationsKey)?.isInvalidated).toBe(true);
    expect(queryClient.getQueryState(eventsKey)?.isInvalidated).toBe(true);
    expect(queryClient.getQueryState(snapshotsKey)?.isInvalidated).toBe(false);
    expect(queryClient.getQueryState(capsKey)?.isInvalidated).toBe(false);
    expect(queryClient.getQueryState(secretsKey)?.isInvalidated).toBe(false);
    expect(queryClient.getQueryState(agentVersionsKey)?.isInvalidated).toBe(false);
    expect((queryClient.getQueryData(operationsKey) as typeof tenPages).pages).toHaveLength(1);
    expect((queryClient.getQueryData(eventsKey) as typeof tenPages).pages).toHaveLength(1);
    expect((queryClient.getQueryData(snapshotsKey) as typeof tenPages).pages).toHaveLength(10);

    seed();
    await invalidateInstanceViews(queryClient, "acme", ["ins_1"], { action: "snapshot" });
    expect(queryClient.getQueryState(snapshotsKey)?.isInvalidated).toBe(true);
    expect((queryClient.getQueryData(snapshotsKey) as typeof tenPages).pages).toHaveLength(1);
    expect(queryClient.getQueryState(agentVersionsKey)?.isInvalidated).toBe(false);

    seed();
    await invalidateInstanceViews(queryClient, "acme", ["ins_1"], { action: "upgrade" });
    expect(queryClient.getQueryState(agentVersionsKey)?.isInvalidated).toBe(true);
    expect(queryClient.getQueryState(snapshotsKey)?.isInvalidated).toBe(false);
    expect(queryClient.getQueryState(capsKey)?.isInvalidated).toBe(false);
    expect(queryClient.getQueryState(secretsKey)?.isInvalidated).toBe(false);
  });

  it("stops TanStack multi-page refetchInterval when pages.length > 1 and refreshes all loaded pages on manual refetch, stale remount, and invalidateQueries", async () => {
    vi.useFakeTimers();
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 0 } } });
    let version = 1;
    mocks.listSnapshots.mockImplementation(async (args: { query?: { page_token?: string } }) => {
      const token = args.query?.page_token;
      if (!token) {
        return {
          items: [{ id: `snp_0_v${version}`, status: "uploading" }],
          next_page_token: "p1",
        };
      }
      return {
        items: [{ id: `snp_1_v${version}`, status: "available" }],
      };
    });

    const obs = new InfiniteQueryObserver(qc, instanceSnapshotsQuery("acme", "ins_full"));
    const unsub = obs.subscribe(() => {});
    await act(async () => {
      await vi.advanceTimersByTimeAsync(50);
    });
    await obs.fetchNextPage();
    expect(obs.getCurrentResult().data?.pages).toHaveLength(2);
    expect(mocks.listSnapshots).toHaveBeenCalledTimes(2);

    mocks.listSnapshots.mockClear();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(20_000);
    });
    expect(mocks.listSnapshots).not.toHaveBeenCalled();

    version = 2;
    await obs.refetch();
    expect(mocks.listSnapshots).toHaveBeenCalledTimes(2);
    expect(obs.getCurrentResult().data?.pages.flatMap((p) => p.items.map((s) => s.id))).toEqual([
      "snp_0_v2",
      "snp_1_v2",
    ]);

    unsub();
    mocks.listSnapshots.mockClear();
    version = 3;
    const remountObs = new InfiniteQueryObserver(qc, instanceSnapshotsQuery("acme", "ins_full"));
    const unsubRemount = remountObs.subscribe(() => {});
    await act(async () => {
      await vi.advanceTimersByTimeAsync(50);
    });
    expect(mocks.listSnapshots).toHaveBeenCalledTimes(2);
    expect(
      remountObs.getCurrentResult().data?.pages.flatMap((p) => p.items.map((s) => s.id)),
    ).toEqual(["snp_0_v3", "snp_1_v3"]);

    mocks.listSnapshots.mockClear();
    version = 4;
    await qc.invalidateQueries({ queryKey: instanceKeys.detail("acme", "ins_full") });
    expect(mocks.listSnapshots).toHaveBeenCalledTimes(2);
    expect(
      remountObs.getCurrentResult().data?.pages.flatMap((p) => p.items.map((s) => s.id)),
    ).toEqual(["snp_0_v4", "snp_1_v4"]);
    unsubRemount();

    const opsObs = new InfiniteQueryObserver(qc, instanceOperationsQuery("acme", "ins_full", true));
    mocks.listOperations.mockImplementation(async (args: { query?: { page_token?: string } }) =>
      args.query?.page_token
        ? { items: [{ id: "op_1", status: "succeeded" }] }
        : { items: [{ id: "op_0", status: "running" }], next_page_token: "o1" },
    );
    const unsubOps = opsObs.subscribe(() => {});
    await act(async () => {
      await vi.advanceTimersByTimeAsync(50);
    });
    await opsObs.fetchNextPage();
    mocks.listOperations.mockClear();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(20_000);
    });
    expect(mocks.listOperations).not.toHaveBeenCalled();
    unsubOps();

    const evtsObs = new InfiniteQueryObserver(qc, instanceEventsQuery("acme", "ins_full", true));
    mocks.listEvents.mockImplementation(async (args: { query?: { page_token?: string } }) =>
      args.query?.page_token
        ? { items: [{ seq: 1 }] }
        : { items: [{ seq: 2 }], next_page_token: "e1" },
    );
    const unsubEvts = evtsObs.subscribe(() => {});
    await act(async () => {
      await vi.advanceTimersByTimeAsync(50);
    });
    await evtsObs.fetchNextPage();
    mocks.listEvents.mockClear();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(20_000);
    });
    expect(mocks.listEvents).not.toHaveBeenCalled();
    unsubEvts();
    qc.clear();
  });

  it("merges fresh page 0 across the full boundary matrix and requests full refetch on ambiguous boundary shifts", () => {
    const twoPageBase = {
      pages: [
        {
          items: [
            { id: "6", status: "uploading" },
            { id: "5", status: "available" },
          ],
          next_page_token: "t1",
        },
        {
          items: [
            { id: "4", status: "available" },
            { id: "3", status: "available" },
          ],
        },
      ],
      pageParams: [undefined, "t1"] as (string | undefined)[],
    };

    const inPlaceUpdate = mergeInfiniteFirstPage(
      twoPageBase,
      {
        items: [
          { id: "6", status: "available" },
          { id: "5", status: "available" },
        ],
        next_page_token: "t1",
      },
      (s) => s.id,
    );
    expect(inPlaceUpdate.kind).toBe("merged");
    if (inPlaceUpdate.kind === "merged") {
      expect(inPlaceUpdate.data.pages.flatMap((p) => p.items)).toEqual([
        { id: "6", status: "available" },
        { id: "5", status: "available" },
        { id: "4", status: "available" },
        { id: "3", status: "available" },
      ]);
      expect(inPlaceUpdate.data.pageParams).toEqual([undefined, "t1"]);
    }

    const singlePage0Delete = mergeInfiniteFirstPage(
      twoPageBase,
      {
        items: [
          { id: "5", status: "available" },
          { id: "4", status: "available" },
        ],
        next_page_token: "t1_del",
      },
      (s) => s.id,
    );
    expect(singlePage0Delete.kind).toBe("merged");
    if (singlePage0Delete.kind === "merged") {
      expect(singlePage0Delete.data.pages.map((p) => p.items.map((s) => s.id))).toEqual([
        ["5", "4"],
        ["3"],
      ]);
      expect(singlePage0Delete.data.pageParams).toEqual([undefined, "t1"]);
    }

    const crossPageDelete = mergeInfiniteFirstPage(
      twoPageBase,
      {
        items: [
          { id: "5", status: "available" },
          { id: "3", status: "available" },
        ],
        next_page_token: "t_after_3",
      },
      (s) => s.id,
    );
    expect(crossPageDelete.kind).toBe("merged");
    if (crossPageDelete.kind === "merged") {
      expect(crossPageDelete.data.pages.map((p) => p.items.map((s) => s.id))).toEqual([["5", "3"]]);
      expect(crossPageDelete.data.pageParams).toEqual([undefined]);
    }

    const crossPageDeleteThreePages = mergeInfiniteFirstPage(
      {
        pages: [
          { items: [{ id: "6" }, { id: "5" }], next_page_token: "t1" },
          { items: [{ id: "4" }, { id: "3" }], next_page_token: "t2" },
          { items: [{ id: "2" }, { id: "1" }], next_page_token: "t3" },
        ],
        pageParams: [undefined, "t1", "t2"],
      },
      { items: [{ id: "5" }, { id: "3" }], next_page_token: "t2" },
      (s) => s.id,
    );
    expect(crossPageDeleteThreePages.kind).toBe("merged");
    if (crossPageDeleteThreePages.kind === "merged") {
      expect(crossPageDeleteThreePages.data.pages.map((p) => p.items.map((s) => s.id))).toEqual([
        ["5", "3"],
        ["2", "1"],
      ]);
      expect(crossPageDeleteThreePages.data.pageParams).toEqual([undefined, "t2"]);
      expect(crossPageDeleteThreePages.data.pages[1]?.next_page_token).toBe("t3");
    }

    const fullPage0Delete = mergeInfiniteFirstPage(
      twoPageBase,
      {
        items: [
          { id: "4", status: "available" },
          { id: "3", status: "available" },
        ],
        next_page_token: "t_after_3",
      },
      (s) => s.id,
    );
    expect(fullPage0Delete.kind).toBe("merged");
    if (fullPage0Delete.kind === "merged") {
      expect(fullPage0Delete.data.pages.map((p) => p.items.map((s) => s.id))).toEqual([["4", "3"]]);
      expect(fullPage0Delete.data.pageParams).toEqual([undefined]);
    }

    const massDeletionWithUnloaded = mergeInfiniteFirstPage(
      {
        pages: [
          { items: [{ id: "6" }, { id: "5" }], next_page_token: "t1" },
          { items: [{ id: "4" }, { id: "3" }], next_page_token: "t2" },
        ],
        pageParams: [undefined, "t1"],
      },
      { items: [{ id: "3" }, { id: "2" }], next_page_token: "t3" },
      (s) => s.id,
    );
    expect(massDeletionWithUnloaded).toEqual({ kind: "refetch" });

    const deleteAll = mergeInfiniteFirstPage(twoPageBase, { items: [] }, (s) => s.id);
    expect(deleteAll.kind).toBe("merged");
    if (deleteAll.kind === "merged") {
      expect(deleteAll.data.pages.map((p) => p.items)).toEqual([[]]);
      expect(deleteAll.data.pageParams).toEqual([undefined]);
    }

    const headInsertion = mergeInfiniteFirstPage(
      twoPageBase,
      {
        items: [
          { id: "7", status: "available" },
          { id: "6", status: "available" },
        ],
        next_page_token: "t1_shifted",
      },
      (s) => s.id,
    );
    expect(headInsertion).toEqual({ kind: "refetch" });

    const reordered = mergeInfiniteFirstPage(
      twoPageBase,
      {
        items: [
          { id: "5", status: "available" },
          { id: "6", status: "available" },
        ],
        next_page_token: "t1",
      },
      (s) => s.id,
    );
    expect(reordered).toEqual({ kind: "refetch" });

    const mergedAppend = mergeInfiniteFirstPage(
      {
        pages: [
          { items: [{ id: "op_0" }, { id: "op_1" }], next_page_token: "c1" },
          { items: [{ id: "op_2" }], next_page_token: "c2" },
        ],
        pageParams: [undefined, "c1"],
      },
      { items: [{ id: "op_new" }, { id: "op_0" }], next_page_token: "c1_shifted" },
      (o) => o.id,
      { preserveDisplaced: true },
    );
    expect(mergedAppend.kind).toBe("merged");
    if (mergedAppend.kind === "merged") {
      expect(mergedAppend.data.pages.map((p) => p.items.map((o) => o.id))).toEqual([
        ["op_new", "op_0"],
        ["op_1", "op_2"],
      ]);
      expect(mergedAppend.data.pages[1]?.next_page_token).toBe("c2");
    }

    const appendBurstNoOverlap = mergeInfiniteFirstPage(
      {
        pages: [
          { items: [{ id: "op_1" }, { id: "op_0" }], next_page_token: "c1" },
          { items: [{ id: "op_-1" }] },
        ],
        pageParams: [undefined, "c1"],
      },
      { items: [{ id: "op_5" }, { id: "op_4" }], next_page_token: "c_burst" },
      (o) => o.id,
      { preserveDisplaced: true },
    );
    expect(appendBurstNoOverlap).toEqual({ kind: "refetch" });

    const mergedShrunk = mergeInfiniteFirstPage(
      {
        pages: [{ items: [{ id: "snp_1" }], next_page_token: "d1" }, { items: [{ id: "snp_2" }] }],
        pageParams: [undefined, "d1"],
      },
      { items: [{ id: "snp_2" }] },
      (s) => s.id,
    );
    expect(mergedShrunk.kind).toBe("merged");
    if (mergedShrunk.kind === "merged") {
      expect(mergedShrunk.data.pages).toHaveLength(1);
      expect(mergedShrunk.data.pageParams).toEqual([undefined]);
    }
  });

  it("does not cancel an in-flight invalidateQueries refresh when fetchNextPage uses cancelRefetch: false", async () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    let version = 1;
    let releasePage0V2: (() => void) | undefined;
    mocks.listSnapshots.mockImplementation(async (args: { query?: { page_token?: string } }) => {
      const token = args.query?.page_token;
      if (version === 2 && !token) {
        await new Promise<void>((resolve) => {
          releasePage0V2 = resolve;
        });
      }
      if (!token) {
        return {
          items: [{ id: `snp_0_v${version}`, status: "available" }],
          next_page_token: "p1",
        };
      }
      if (token === "p1") {
        return {
          items: [{ id: `snp_1_v${version}`, status: "available" }],
          next_page_token: "p2",
        };
      }
      return {
        items: [{ id: `snp_2_v${version}`, status: "available" }],
      };
    });

    const obs = new InfiniteQueryObserver(qc, instanceSnapshotsQuery("acme", "ins_race"));
    const unsub = obs.subscribe(() => {});
    await waitFor(() => expect(obs.getCurrentResult().isSuccess).toBe(true));
    await obs.fetchNextPage({ cancelRefetch: false });
    expect(obs.getCurrentResult().data?.pages).toHaveLength(2);

    version = 2;
    const invalidatePromise = qc.invalidateQueries({
      queryKey: instanceKeys.detail("acme", "ins_race"),
    });
    await waitFor(() => expect(releasePage0V2).toBeDefined());

    const nextPagePromise = obs.fetchNextPage({ cancelRefetch: false });
    releasePage0V2?.();
    await Promise.all([invalidatePromise, nextPagePromise]);

    expect(obs.getCurrentResult().data?.pages.flatMap((p) => p.items.map((s) => s.id))).toEqual([
      "snp_0_v2",
      "snp_1_v2",
    ]);
    expect(
      qc.getQueryState([...instanceKeys.detail("acme", "ins_race"), "snapshots"])?.isInvalidated,
    ).toBe(false);
    unsub();
    qc.clear();
  });
});

describe("useInstanceAction", () => {
  it("offers to confirm restoring an earlier snapshot when the tenant requires it", async () => {
    mocks.rebuild.mockResolvedValue({ operation: { id: "op_rebuild", status: "queued" } });
    mocks.getOperation.mockResolvedValueOnce({
      id: "op_rebuild",
      status: "failed",
      error_code: "SNAPSHOT_FALLBACK_NOT_CONFIRMED",
      error_message: "confirm",
    });
    const { result } = renderHook(() => useInstanceAction("acme"));

    await act(() => result.current("rebuild", { id: "ins_1", name: "Development" }));

    expect(mocks.rebuild).toHaveBeenCalledWith({
      path: { instance: "ins_1" },
      headers: { "X-OpenGent-Tenant": "acme", "Idempotency-Key": expect.any(String) },
      body: { skip_snapshot: false, snapshot_id: undefined },
    });
    await waitFor(() => expect(mocks.toastUpdate).toHaveBeenCalled());
    const update = mocks.toastUpdate.mock.calls.at(-1) as unknown as [
      string,
      { type: string; actionProps: { onClick: () => void } },
    ];
    expect(update[1].type).toBe("warning");
    await act(async () => {
      update[1].actionProps.onClick();
      await Promise.resolve();
    });
    expect(mocks.rebuild).toHaveBeenLastCalledWith(
      expect.objectContaining({
        body: { skip_snapshot: false, snapshot_id: undefined, confirm_snapshot_fallback: true },
      }),
    );
  });

  it("explains a failed operation with a reason, next step and raw detail", async () => {
    mocks.rebuild.mockResolvedValue({ operation: { id: "op_rebuild", status: "queued" } });
    mocks.getOperation.mockResolvedValueOnce({
      id: "op_rebuild",
      status: "failed",
      error_code: "NODE_TIMEOUT",
      error_message: "no reply",
    });
    const { result } = renderHook(() => useInstanceAction("acme"));

    await act(() => result.current("rebuild", { id: "ins_1", name: "Development" }));

    await waitFor(() =>
      expect(mocks.toastUpdate).toHaveBeenCalledWith(
        "toast",
        expect.objectContaining({
          type: "error",
          description:
            "等待节点响应超时。请到节点页确认该节点在线，然后重试。（NODE_TIMEOUT: no reply）",
        }),
      ),
    );
  });

  it("restores an archived instance without a request body", async () => {
    const { result } = renderHook(() => useInstanceAction("acme"));

    await act(() => result.current("restore", { id: "ins_1", name: "Development" }));

    expect(mocks.restore).toHaveBeenCalledWith({
      path: { instance: "ins_1" },
      headers: { "X-OpenGent-Tenant": "acme", "Idempotency-Key": expect.any(String) },
    });
    expect(mocks.toastAdd).toHaveBeenCalledWith(expect.objectContaining({ type: "loading" }));
    await waitFor(() =>
      expect(mocks.getOperation).toHaveBeenCalledWith({
        path: { operation: "op_restore" },
        headers: { "X-OpenGent-Tenant": "acme" },
        signal: expect.any(AbortSignal),
      }),
    );
  });

  it("includes target_id for cross-target rebuild and omits it when empty", async () => {
    mocks.rebuild.mockResolvedValue({ operation: { id: "op_rebuild", status: "queued" } });
    const { result } = renderHook(() => useInstanceAction("acme"));

    await act(() =>
      result.current(
        "rebuild",
        { id: "ins_1", name: "Development" },
        { snapshotId: "snp_1", targetId: "" },
      ),
    );
    expect(mocks.rebuild).toHaveBeenLastCalledWith({
      path: { instance: "ins_1" },
      headers: { "X-OpenGent-Tenant": "acme", "Idempotency-Key": expect.any(String) },
      body: { skip_snapshot: false, snapshot_id: "snp_1" },
    });

    await act(() =>
      result.current(
        "rebuild",
        { id: "ins_1", name: "Development" },
        { snapshotId: "snp_1", targetId: "tgt_2" },
      ),
    );
    expect(mocks.rebuild).toHaveBeenLastCalledWith({
      path: { instance: "ins_1" },
      headers: { "X-OpenGent-Tenant": "acme", "Idempotency-Key": expect.any(String) },
      body: { skip_snapshot: false, snapshot_id: "snp_1", target_id: "tgt_2" },
    });
  });

  it("includes target_id for cross-target restore and omits body when empty", async () => {
    const { result } = renderHook(() => useInstanceAction("acme"));

    await act(() =>
      result.current("restore", { id: "ins_1", name: "Development" }, { targetId: "" }),
    );
    expect(mocks.restore).toHaveBeenLastCalledWith({
      path: { instance: "ins_1" },
      headers: { "X-OpenGent-Tenant": "acme", "Idempotency-Key": expect.any(String) },
    });

    await act(() =>
      result.current("restore", { id: "ins_1", name: "Development" }, { targetId: "tgt_2" }),
    );
    expect(mocks.restore).toHaveBeenLastCalledWith({
      path: { instance: "ins_1" },
      headers: { "X-OpenGent-Tenant": "acme", "Idempotency-Key": expect.any(String) },
      body: { target_id: "tgt_2" },
    });
  });

  it("sends the archive reason", async () => {
    const { result } = renderHook(() => useInstanceAction("acme"));

    await act(() =>
      result.current("archive", { id: "ins_1", name: "Development" }, { reason: "Offboarding" }),
    );

    expect(mocks.archive).toHaveBeenCalledWith({
      path: { instance: "ins_1" },
      headers: { "X-OpenGent-Tenant": "acme", "Idempotency-Key": expect.any(String) },
      body: { reason: "Offboarding" },
    });
    expect(mocks.toastAdd).toHaveBeenCalledWith(expect.objectContaining({ type: "loading" }));
    await waitFor(() =>
      expect(mocks.getOperation).toHaveBeenCalledWith({
        path: { operation: "op_archive" },
        headers: { "X-OpenGent-Tenant": "acme" },
        signal: expect.any(AbortSignal),
      }),
    );
  });

  it("sends the new owner and invalidates the instance views", async () => {
    const { result } = renderHook(() => useInstanceAction("acme"));

    await act(() =>
      result.current("transfer", { id: "ins_1", name: "Development" }, { ownerId: "usr_2" }),
    );

    expect(mocks.transfer).toHaveBeenCalledWith({
      path: { instance: "ins_1" },
      headers: { "X-OpenGent-Tenant": "acme", "Idempotency-Key": expect.any(String) },
      body: { owner_id: "usr_2" },
    });
    expect(mocks.invalidateQueries).toHaveBeenCalledWith({
      queryKey: instanceKeys.lists("acme"),
    });
    expect(mocks.invalidateQueries).toHaveBeenCalledWith({
      queryKey: dashboardKeys.instanceStats("acme"),
    });
    expect(mocks.getOperation).not.toHaveBeenCalled();
    expect(mocks.toastAdd).toHaveBeenCalledWith(expect.objectContaining({ type: "success" }));
  });
});

describe("Runtime upgrade responses", () => {
  it("shows next-start feedback without polling for synchronous upgrades", async () => {
    mocks.upgrade.mockResolvedValue({
      instance: { id: "ins_1", pending_runtime_version_id: "rtv_2" },
    });
    const { result } = renderHook(() => useInstanceAction("acme"));
    await act(() =>
      result.current(
        "upgrade",
        { id: "ins_1", name: "Development" },
        { runtimeVersionId: "rtv_2" },
      ),
    );
    expect(mocks.upgrade).toHaveBeenCalledWith(
      expect.objectContaining({
        path: { instance: "ins_1" },
        body: { runtime_version_id: "rtv_2" },
        headers: expect.objectContaining({ "X-OpenGent-Tenant": "acme" }),
      }),
    );
    expect(mocks.getOperation).not.toHaveBeenCalled();
    expect(mocks.toastAdd).toHaveBeenCalledWith(
      expect.objectContaining({ type: "success", title: "将在下次启动时生效" }),
    );
  });

  it("explains that the change waits for the image build", async () => {
    mocks.upgrade.mockResolvedValue({
      instance: { id: "ins_1", pending_runtime_version_id: "rtv_2" },
      waiting_image: true,
    });
    const { result } = renderHook(() => useInstanceAction("acme"));
    await act(() =>
      result.current(
        "upgrade",
        { id: "ins_1", name: "Development" },
        { runtimeVersionId: "rtv_2" },
      ),
    );
    expect(mocks.getOperation).not.toHaveBeenCalled();
    expect(mocks.toastAdd).toHaveBeenCalledWith(
      expect.objectContaining({
        type: "info",
        title: "镜像就绪后生效",
        description: expect.stringContaining("镜像正在为目标 Runtime 版本构建"),
      }),
    );
  });

  it("tracks the restart operation for asynchronous upgrades without blocking caller resolution", async () => {
    let finishOp: (() => void) | undefined;
    mocks.upgrade.mockResolvedValue({ operation: { id: "op_upgrade", status: "running" } });
    mocks.getOperation.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          finishOp = () => resolve({ id: "op_upgrade", status: "succeeded" });
        }),
    );
    const { result } = renderHook(() => useInstanceAction("acme"));
    await act(() =>
      result.current(
        "upgrade",
        { id: "ins_1", name: "Development" },
        { runtimeVersionId: "rtv_2" },
      ),
    );
    await waitFor(() =>
      expect(mocks.getOperation).toHaveBeenCalledWith({
        path: { operation: "op_upgrade" },
        headers: { "X-OpenGent-Tenant": "acme" },
        signal: expect.any(AbortSignal),
      }),
    );
    expect(mocks.toastAdd).toHaveBeenCalledWith(
      expect.objectContaining({
        type: "loading",
        actionProps: expect.objectContaining({ onClick: expect.any(Function) }),
      }),
    );
    expect(mocks.toastUpdate).not.toHaveBeenCalled();
    finishOp?.();
    await waitFor(() =>
      expect(mocks.toastUpdate).toHaveBeenCalledWith(
        "toast",
        expect.objectContaining({ type: "success" }),
      ),
    );
  });

  it("aborts active operation polling on tenant switch and distinguishes network poll failure from operation failure", async () => {
    let capturedSignal: AbortSignal | undefined;
    mocks.getOperation.mockImplementationOnce((opts?: { signal?: AbortSignal }) => {
      capturedSignal = opts?.signal;
      return new Promise((_resolve, reject) => {
        opts?.signal?.addEventListener("abort", () =>
          reject(new DOMException("Aborted", "AbortError")),
        );
      });
    });
    const { result, rerender } = renderHook(({ tenant }) => useInstanceAction(tenant), {
      initialProps: { tenant: "acme" },
    });
    await act(() => result.current("restore", { id: "ins_1", name: "Development" }));
    await waitFor(() => expect(capturedSignal).toBeDefined());
    expect(capturedSignal?.aborted).toBe(false);

    rerender({ tenant: "beta" });
    expect(capturedSignal?.aborted).toBe(true);
    await waitFor(() => expect(mocks.toastClose).toHaveBeenCalledWith("toast"));
    expect(mocks.toastUpdate).not.toHaveBeenCalled();

    mocks.getOperation.mockRejectedValue(new OpenGentApiError(404, "NOT_FOUND", "missing"));
    await act(() => result.current("restore", { id: "ins_2", name: "Staging" }));
    await waitFor(() =>
      expect(mocks.toastUpdate).toHaveBeenCalledWith(
        "toast",
        expect.objectContaining({ type: "warning" }),
      ),
    );
  });

  it("retries bounded transient errors in single and bulk operation polling while failing fast on 4xx and AbortError", async () => {
    const matrix: Array<[string, unknown, boolean]> = [
      ["OpenGentOperationError", new OpenGentOperationError("op_1", "FAIL", "failed"), false],
      ["AbortError", new DOMException("Aborted", "AbortError"), false],
      ["400", new OpenGentApiError(400, "INVALID", "bad"), false],
      ["401", new OpenGentApiError(401, "UNAUTH", "unauth"), false],
      ["403", new OpenGentApiError(403, "FORBIDDEN", "denied"), false],
      ["404", new OpenGentApiError(404, "NOT_FOUND", "missing"), false],
      ["408", new OpenGentApiError(408, "TIMEOUT", "timeout"), true],
      ["429", new OpenGentApiError(429, "RATE_LIMITED", "slow", { retry_after_seconds: 6 }), true],
      ["500", new OpenGentApiError(500, "INTERNAL", "err"), true],
      ["503", new OpenGentApiError(503, "UNAVAILABLE", "down"), true],
      ["TimeoutError", new DOMException("Timed out", "TimeoutError"), true],
      ["TypeError network", new TypeError("Failed to fetch"), true],
    ];
    for (const [label, err, expected] of matrix) {
      expect(isTransientPollError(err), label).toBe(expected);
    }

    vi.useFakeTimers();
    let singleAttempt = 0;
    mocks.getOperation.mockImplementation(async () => {
      singleAttempt += 1;
      if (singleAttempt <= MAX_CONSECUTIVE_POLL_ERRORS) {
        throw new TypeError("Failed to fetch");
      }
      if (singleAttempt === MAX_CONSECUTIVE_POLL_ERRORS + 1) {
        return { id: "op_restore", status: "running" };
      }
      if (singleAttempt === MAX_CONSECUTIVE_POLL_ERRORS + 2) {
        throw new OpenGentApiError(503, "UNAVAILABLE", "down");
      }
      return { id: "op_restore", status: "succeeded" };
    });

    const single = renderHook(() => useInstanceAction("acme"));
    await act(async () => {
      await single.result.current("restore", { id: "ins_flaky", name: "Flaky" });
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(30_000);
    });
    expect(singleAttempt).toBe(MAX_CONSECUTIVE_POLL_ERRORS + 3);
    expect(mocks.toastUpdate).toHaveBeenLastCalledWith(
      "toast",
      expect.objectContaining({ type: "success" }),
    );
    single.unmount();

    mocks.toastUpdate.mockClear();
    let fourXxCalls = 0;
    mocks.getOperation.mockImplementation(async () => {
      fourXxCalls += 1;
      throw new OpenGentApiError(403, "PERMISSION_DENIED", "denied");
    });
    const fastStop = renderHook(() => useInstanceAction("acme"));
    await act(async () => {
      await fastStop.result.current("restore", { id: "ins_403", name: "Denied" });
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(10_000);
    });
    expect(fourXxCalls).toBe(1);
    expect(mocks.toastUpdate).toHaveBeenLastCalledWith(
      "toast",
      expect.objectContaining({ type: "warning" }),
    );
    fastStop.unmount();

    mocks.toastUpdate.mockClear();
    const bulkCallsByOp = new Map<string, number>();
    mocks.restore
      .mockResolvedValueOnce({ operation: { id: "op_b1", status: "queued" } })
      .mockResolvedValueOnce({ operation: { id: "op_b2", status: "queued" } });
    mocks.getOperation.mockImplementation(async (args: { path: { operation: string } }) => {
      const id = args.path.operation;
      const n = (bulkCallsByOp.get(id) ?? 0) + 1;
      bulkCallsByOp.set(id, n);
      if (n <= 2) throw new TypeError("Failed to fetch");
      return { id, status: "succeeded" };
    });
    const bulk = renderHook(() => useBulkInstanceAction("acme"));
    let bulkPromise!: Promise<void>;
    act(() => {
      bulkPromise = bulk.result.current("restore", [
        { id: "ins_b1", name: "B1" },
        { id: "ins_b2", name: "B2" },
      ]);
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(20_000);
      await bulkPromise;
    });
    expect(mocks.toastUpdate).toHaveBeenLastCalledWith(
      "toast",
      expect.objectContaining({ type: "success" }),
    );
    bulk.unmount();
  });

  it("persists per-op 429 Retry-After deadlines across multiple bulk batches and offline/online transitions", async () => {
    vi.useFakeTimers();
    const startTime = Date.now();
    const targets = Array.from({ length: BULK_POLL_BATCH_SIZE + 1 }, (_, i) => ({
      id: `ins_${i + 1}`,
      name: `Inst ${i + 1}`,
    }));
    mocks.stop.mockImplementation(async (args: { path: { instance: string } }) => ({
      operation: { id: `op_${args.path.instance}`, status: "running" },
    }));

    const op2PollTimes: number[] = [];
    const seenByOp = new Map<string, number>();
    mocks.getOperation.mockImplementation(async (args: { path: { operation: string } }) => {
      const opId = args.path.operation;
      const count = (seenByOp.get(opId) ?? 0) + 1;
      seenByOp.set(opId, count);
      if (opId === "op_ins_1") {
        return { id: opId, status: "succeeded" };
      }
      if (opId === "op_ins_2") {
        op2PollTimes.push(Date.now() - startTime);
        if (count === 1) {
          throw new OpenGentApiError(429, "RATE_LIMITED", "slow down", {
            retry_after_seconds: 90,
          });
        }
        return { id: opId, status: "succeeded" };
      }
      return { id: opId, status: count >= 2 ? "succeeded" : "running" };
    });

    const { result, unmount } = renderHook(() => useBulkInstanceAction("acme"));
    let bulkPromise!: Promise<void>;
    act(() => {
      bulkPromise = result.current("stop", targets);
    });

    await act(async () => {
      await vi.advanceTimersByTimeAsync(15_000);
    });
    expect(seenByOp.get("op_ins_7")).toBeGreaterThanOrEqual(1);
    expect(op2PollTimes).toHaveLength(1);

    Object.defineProperty(navigator, "onLine", { value: false, configurable: true });
    window.dispatchEvent(new Event("offline"));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(30_000);
    });
    Object.defineProperty(navigator, "onLine", { value: true, configurable: true });
    window.dispatchEvent(new Event("online"));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(40_000);
    });
    expect(op2PollTimes).toHaveLength(1);

    await act(async () => {
      await vi.advanceTimersByTimeAsync(10_000);
      await bulkPromise;
    });
    expect(op2PollTimes).toHaveLength(2);
    expect(op2PollTimes[1]! - op2PollTimes[0]!).toBeGreaterThanOrEqual(90_000);
    expect(mocks.toastUpdate).toHaveBeenLastCalledWith(
      "toast",
      expect.objectContaining({ type: "success" }),
    );
    unmount();
  });

  it("does not start polling when a late 202 response resolves after unmount or session expiry", async () => {
    let resolveRestore: ((v: unknown) => void) | undefined;
    mocks.restore.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          resolveRestore = resolve;
        }),
    );
    const { result, unmount } = renderHook(() => useInstanceAction("acme"));

    const pending = result.current("restore", { id: "ins_1", name: "Development" });
    unmount();
    resolveRestore?.({ operation: { id: "op_late", status: "queued" } });
    await act(async () => {
      await pending;
    });
    expect(mocks.getOperation).not.toHaveBeenCalled();
    expect(mocks.toastAdd).not.toHaveBeenCalled();
    expect(mocks.invalidateQueries).toHaveBeenCalledWith({
      queryKey: dashboardKeys.instanceStats("acme"),
    });

    mocks.invalidateQueries.mockClear();
    mocks.restore.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          resolveRestore = resolve;
        }),
    );
    const hook2 = renderHook(() => useInstanceAction("acme"));
    const pending2 = hook2.result.current("restore", { id: "ins_2", name: "Staging" });
    advanceSessionEpoch();
    abortActiveOperationPollers();
    resolveRestore?.({ operation: { id: "op_late_2", status: "queued" } });
    await act(async () => {
      await pending2;
    });
    expect(mocks.getOperation).not.toHaveBeenCalled();
    expect(mocks.invalidateQueries).not.toHaveBeenCalled();
  });

  it("allows two components to poll the same operation without cancelling each other", async () => {
    const signals: AbortSignal[] = [];
    mocks.getOperation.mockImplementation((opts?: { signal?: AbortSignal }) => {
      if (opts?.signal) signals.push(opts.signal);
      return new Promise(() => undefined);
    });
    const a = renderHook(() => useInstanceAction("acme"));
    const b = renderHook(() => useInstanceAction("acme"));

    await act(() => a.result.current("restore", { id: "ins_1", name: "Development" }));
    await act(() => b.result.current("restore", { id: "ins_1", name: "Development" }));

    await waitFor(() => expect(signals).toHaveLength(2));
    expect(signals[0]?.aborted).toBe(false);
    expect(signals[1]?.aborted).toBe(false);

    a.unmount();
    expect(signals[0]?.aborted).toBe(true);
    expect(signals[1]?.aborted).toBe(false);
    b.unmount();
  });

  it("reports unknown bulk poll outcomes separately from confirmed failures", async () => {
    vi.useFakeTimers();
    mocks.restore
      .mockResolvedValueOnce({ operation: { id: "op_ok", status: "queued" } })
      .mockResolvedValueOnce({ operation: { id: "op_fail", status: "queued" } })
      .mockResolvedValueOnce({ operation: { id: "op_unknown", status: "queued" } });
    mocks.getOperation.mockImplementation(async (args: { path: { operation: string } }) => {
      if (args.path.operation === "op_ok") return { id: "op_ok", status: "succeeded" };
      if (args.path.operation === "op_fail") {
        return {
          id: "op_fail",
          status: "failed",
          error_code: "NO_CAPACITY",
          error_message: "boom",
        };
      }
      throw new Error("network offline");
    });

    const { result } = renderHook(() => useBulkInstanceAction("acme"));
    let bulkPromise!: Promise<void>;
    act(() => {
      bulkPromise = result.current("restore", [
        { id: "ins_1", name: "One" },
        { id: "ins_2", name: "Two" },
        { id: "ins_3", name: "Three" },
      ]);
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(30_000);
      await bulkPromise;
    });
    expect(mocks.toastUpdate).toHaveBeenCalledWith(
      "toast",
      expect.objectContaining({
        type: "warning",
        title: expect.stringMatching(/1.*1.*1/),
        description: expect.stringContaining("Two：没有机器放得下这个实例（NO_CAPACITY: boom）"),
      }),
    );
  });

  it("bounds bulk POST concurrency and pauses bulk polling while document is hidden", async () => {
    vi.useFakeTimers();
    let inFlightPosts = 0;
    let maxInFlightPosts = 0;
    const resolvers: Array<() => void> = [];

    mocks.stop.mockImplementation(
      (args: { path: { instance: string } }) =>
        new Promise((resolve) => {
          inFlightPosts += 1;
          maxInFlightPosts = Math.max(maxInFlightPosts, inFlightPosts);
          resolvers.push(() => {
            inFlightPosts -= 1;
            resolve({ operation: { id: `op_${args.path.instance}`, status: "running" } });
          });
        }),
    );

    let finishPolling = false;
    mocks.getOperation.mockImplementation(async (args: { path: { operation: string } }) => ({
      id: args.path.operation,
      status: finishPolling ? "succeeded" : "running",
    }));

    const targets = Array.from({ length: 18 }, (_, i) => ({
      id: `ins_${i + 1}`,
      name: `Inst ${i + 1}`,
    }));
    const { result } = renderHook(() => useBulkInstanceAction("acme"));

    let bulkPromise!: Promise<void>;
    act(() => {
      bulkPromise = result.current("stop", targets);
    });

    await Promise.resolve();
    expect(maxInFlightPosts).toBe(BULK_ACTION_CONCURRENCY);

    while (resolvers.length > 0) {
      const batch = resolvers.splice(0, resolvers.length);
      for (const resolve of batch) resolve();
      await act(async () => {
        await Promise.resolve();
        await Promise.resolve();
      });
    }

    expect(maxInFlightPosts).toBeLessThanOrEqual(BULK_ACTION_CONCURRENCY);
    expect(mocks.stop).toHaveBeenCalledTimes(18);
    expect(mocks.getOperation).toHaveBeenCalledTimes(BULK_POLL_BATCH_SIZE);

    setDocumentHidden(true);
    mocks.getOperation.mockClear();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(20_000);
    });
    expect(mocks.getOperation).not.toHaveBeenCalled();

    finishPolling = true;
    setDocumentHidden(false);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(2_500);
      await bulkPromise;
    });

    expect(mocks.getOperation).toHaveBeenCalledTimes(18);
    expect(mocks.toastUpdate).toHaveBeenCalledWith(
      "toast",
      expect.objectContaining({ type: "success" }),
    );
  });

  it("defers heavy view invalidation until async operation completion instead of blasting twice", async () => {
    let resolveOp!: (v: unknown) => void;
    mocks.stop.mockResolvedValueOnce({ operation: { id: "op_stop", status: "queued" } });
    mocks.getOperation.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          resolveOp = resolve;
        }),
    );

    const { result } = renderHook(() => useInstanceAction("acme"));
    await act(() => result.current("stop", { id: "ins_1", name: "Development" }));

    expect(mocks.invalidateQueries).toHaveBeenCalledTimes(2);
    expect(mocks.invalidateQueries).toHaveBeenCalledWith({
      queryKey: instanceKeys.lists("acme"),
    });
    expect(mocks.invalidateQueries).toHaveBeenCalledWith({
      queryKey: instanceKeys.detail("acme", "ins_1"),
      exact: true,
    });
    expect(mocks.invalidateQueries).not.toHaveBeenCalledWith({
      queryKey: dashboardKeys.instanceStats("acme"),
    });

    mocks.invalidateQueries.mockClear();
    resolveOp({ id: "op_stop", status: "succeeded" });

    await waitFor(() =>
      expect(mocks.invalidateQueries).toHaveBeenCalledWith({
        queryKey: dashboardKeys.instanceStats("acme"),
      }),
    );
    expect(mocks.invalidateQueries).toHaveBeenCalledWith({
      queryKey: operationKeys.lists("acme"),
    });
  });

  it("invalidates dashboard instance stats when unmounting mid-async-operation so TopBar stays fresh", async () => {
    mocks.stop.mockResolvedValueOnce({ operation: { id: "op_unmount", status: "queued" } });
    mocks.getOperation.mockImplementationOnce(
      (opts?: { signal?: AbortSignal }) =>
        new Promise((_resolve, reject) => {
          opts?.signal?.addEventListener("abort", () =>
            reject(new DOMException("Aborted", "AbortError")),
          );
        }),
    );

    const { result, unmount } = renderHook(() => useInstanceAction("acme"));
    await act(() => result.current("stop", { id: "ins_1", name: "Development" }));

    mocks.invalidateQueries.mockClear();
    unmount();

    await waitFor(() =>
      expect(mocks.invalidateQueries).toHaveBeenCalledWith({
        queryKey: dashboardKeys.instanceStats("acme"),
      }),
    );
  });
});
