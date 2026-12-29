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

import { dashboardKeys } from "~/features/dashboard/api";
import {
  instanceEventsQuery,
  instanceKeys,
  instanceOperationsQuery,
  instanceSnapshotsQuery,
} from "~/features/instances/api";
import {
  abortActiveOperationPollers,
  BULK_ACTION_CONCURRENCY,
  BULK_POLL_BATCH_SIZE,
  invalidateInstanceViews,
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

  it("polls only page 0 (1 HTTP request) while keeping all loaded pages live for snapshots, operations, and events", async () => {
    vi.useFakeTimers();
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });

    let snapUploading = true;
    mocks.listSnapshots.mockImplementation(async (args: { query?: { page_token?: string } }) => {
      const token = args.query?.page_token;
      if (!token) {
        return {
          items: [
            { id: "snp_0", status: snapUploading ? "uploading" : "available" },
            { id: "snp_1", status: "available" },
          ],
          next_page_token: "c1",
        };
      }
      const n = Number(token.slice(1));
      return {
        items: [{ id: `snp_${n * 2}`, status: "available" }],
        next_page_token: n < 5 ? `c${n + 1}` : undefined,
      };
    });

    const snapObs = new InfiniteQueryObserver(qc, instanceSnapshotsQuery("acme", "ins_1"));
    const unsubSnap = snapObs.subscribe(() => {});
    await act(async () => {
      await vi.advanceTimersByTimeAsync(50);
    });
    for (let i = 0; i < 4; i += 1) {
      await snapObs.fetchNextPage();
    }
    expect(snapObs.getCurrentResult().data?.pages).toHaveLength(5);
    expect(mocks.listSnapshots).toHaveBeenCalledTimes(5);

    mocks.listSnapshots.mockClear();
    snapUploading = false;
    await act(async () => {
      await vi.advanceTimersByTimeAsync(15_100);
    });
    expect(mocks.listSnapshots).toHaveBeenCalledTimes(1);
    expect(mocks.listSnapshots).toHaveBeenCalledWith(
      expect.objectContaining({ query: { page_size: 50, page_token: undefined } }),
    );
    expect(snapObs.getCurrentResult().data?.pages).toHaveLength(5);
    expect(snapObs.getCurrentResult().data?.pages[0]?.items[0]?.status).toBe("available");

    mocks.listSnapshots.mockClear();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(30_000);
    });
    expect(mocks.listSnapshots).not.toHaveBeenCalled();

    await snapObs.fetchNextPage();
    expect(mocks.listSnapshots).toHaveBeenCalledTimes(1);
    expect(mocks.listSnapshots).toHaveBeenLastCalledWith(
      expect.objectContaining({ query: { page_size: 50, page_token: "c5" } }),
    );
    expect(snapObs.getCurrentResult().data?.pages).toHaveLength(6);
    unsubSnap();

    let opInserted = false;
    mocks.listOperations.mockImplementation(async (args: { query?: { page_token?: string } }) => {
      const token = args.query?.page_token;
      if (!token) {
        return opInserted
          ? {
              items: [
                { id: "op_new", status: "succeeded" },
                { id: "op_0", status: "succeeded" },
              ],
              next_page_token: "c1_shifted",
            }
          : {
              items: [
                { id: "op_0", status: "running" },
                { id: "op_1", status: "succeeded" },
              ],
              next_page_token: "c1",
            };
      }
      const n = Number(token.slice(1));
      return {
        items: [{ id: `op_${n + 1}`, status: "succeeded" }],
        next_page_token: n < 5 ? `c${n + 1}` : undefined,
      };
    });

    const opsObs = new InfiniteQueryObserver(qc, instanceOperationsQuery("acme", "ins_1", true));
    const unsubOps = opsObs.subscribe(() => {});
    await act(async () => {
      await vi.advanceTimersByTimeAsync(50);
    });
    for (let i = 0; i < 4; i += 1) {
      await opsObs.fetchNextPage();
    }
    expect(opsObs.getCurrentResult().data?.pages).toHaveLength(5);

    mocks.listOperations.mockClear();
    opInserted = true;
    await act(async () => {
      await vi.advanceTimersByTimeAsync(15_100);
    });
    expect(mocks.listOperations).toHaveBeenCalledTimes(1);
    const opPages = opsObs.getCurrentResult().data?.pages ?? [];
    expect(opPages).toHaveLength(5);
    expect(opPages[0]?.items.map((o) => o.id)).toEqual(["op_new", "op_0"]);
    const allOpIds = opPages.flatMap((p) => p.items.map((o) => o.id));
    expect(allOpIds).toContain("op_1");
    expect(new Set(allOpIds).size).toBe(allOpIds.length);
    unsubOps();

    let evtInserted = false;
    mocks.listEvents.mockImplementation(async (args: { query?: { page_token?: string } }) => {
      const token = args.query?.page_token;
      if (!token) {
        return evtInserted
          ? { items: [{ seq: 10 }, { seq: 9 }], next_page_token: "e1_shifted" }
          : { items: [{ seq: 9 }, { seq: 8 }], next_page_token: "e1" };
      }
      const n = Number(token.slice(1));
      return { items: [{ seq: 8 - n }], next_page_token: n < 4 ? `e${n + 1}` : undefined };
    });

    const evtsObs = new InfiniteQueryObserver(qc, instanceEventsQuery("acme", "ins_1", true));
    const unsubEvts = evtsObs.subscribe(() => {});
    await act(async () => {
      await vi.advanceTimersByTimeAsync(50);
    });
    for (let i = 0; i < 3; i += 1) {
      await evtsObs.fetchNextPage();
    }
    mocks.listEvents.mockClear();
    evtInserted = true;
    await act(async () => {
      await vi.advanceTimersByTimeAsync(15_100);
    });
    expect(mocks.listEvents).toHaveBeenCalledTimes(1);
    const evtPages = evtsObs.getCurrentResult().data?.pages ?? [];
    expect(evtPages).toHaveLength(4);
    expect(evtPages[0]?.items.map((e) => e.seq)).toEqual([10, 9]);
    const allSeqs = evtPages.flatMap((p) => p.items.map((e) => e.seq));
    expect(allSeqs).toContain(8);
    expect(new Set(allSeqs).size).toBe(allSeqs.length);
    unsubEvts();

    let snapDeleted = false;
    mocks.listSnapshots.mockImplementation(async (args: { query?: { page_token?: string } }) => {
      const token = args.query?.page_token;
      if (!token) {
        return snapDeleted
          ? {
              items: [
                { id: "snp_keep", status: "available" },
                { id: "snp_promoted", status: "available" },
              ],
              next_page_token: "d1_new",
            }
          : {
              items: [
                { id: "snp_del", status: "deleting" },
                { id: "snp_keep", status: "available" },
              ],
              next_page_token: "d1",
            };
      }
      return {
        items: [
          { id: "snp_promoted", status: "available" },
          { id: "snp_tail", status: "available" },
        ],
      };
    });

    const delObs = new InfiniteQueryObserver(qc, instanceSnapshotsQuery("acme", "ins_del"));
    const unsubDel = delObs.subscribe(() => {});
    await act(async () => {
      await vi.advanceTimersByTimeAsync(50);
    });
    await delObs.fetchNextPage();
    expect(delObs.getCurrentResult().data?.pages).toHaveLength(2);

    mocks.listSnapshots.mockClear();
    snapDeleted = true;
    await act(async () => {
      await vi.advanceTimersByTimeAsync(15_100);
    });
    expect(mocks.listSnapshots).toHaveBeenCalledTimes(1);
    const remainingIds =
      delObs.getCurrentResult().data?.pages.flatMap((p) => p.items.map((s) => s.id)) ?? [];
    expect(remainingIds).toEqual(["snp_keep", "snp_promoted", "snp_tail"]);
    unsubDel();
    qc.clear();
  });

  it("refetches all loaded infinite pages on direct invalidateQueries instead of serving stale tail pages", async () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    let version = 1;
    mocks.listSnapshots.mockImplementation(async (args: { query?: { page_token?: string } }) => {
      const token = args.query?.page_token;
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

    const obs = new InfiniteQueryObserver(qc, instanceSnapshotsQuery("acme", "ins_inv"));
    const unsub = obs.subscribe(() => {});
    await waitFor(() => expect(obs.getCurrentResult().isSuccess).toBe(true));
    await obs.fetchNextPage();
    await obs.fetchNextPage();
    expect(obs.getCurrentResult().data?.pages).toHaveLength(3);

    mocks.listSnapshots.mockClear();
    version = 2;
    await qc.invalidateQueries({ queryKey: instanceKeys.detail("acme", "ins_inv") });

    expect(mocks.listSnapshots).toHaveBeenCalledTimes(3);
    expect(obs.getCurrentResult().data?.pages.flatMap((p) => p.items.map((s) => s.id))).toEqual([
      "snp_0_v2",
      "snp_1_v2",
      "snp_2_v2",
    ]);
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

    mocks.getOperation.mockRejectedValueOnce(new Error("network offline"));
    await act(() => result.current("restore", { id: "ins_2", name: "Staging" }));
    await waitFor(() =>
      expect(mocks.toastUpdate).toHaveBeenCalledWith(
        "toast",
        expect.objectContaining({ type: "warning" }),
      ),
    );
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

    mocks.restore.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          resolveRestore = resolve;
        }),
    );
    const hook2 = renderHook(() => useInstanceAction("acme"));
    const pending2 = hook2.result.current("restore", { id: "ins_2", name: "Staging" });
    abortActiveOperationPollers();
    resolveRestore?.({ operation: { id: "op_late_2", status: "queued" } });
    await act(async () => {
      await pending2;
    });
    expect(mocks.getOperation).not.toHaveBeenCalled();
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
    await act(() =>
      result.current("restore", [
        { id: "ins_1", name: "One" },
        { id: "ins_2", name: "Two" },
        { id: "ins_3", name: "Three" },
      ]),
    );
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
