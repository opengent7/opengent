import { renderHook, waitFor } from "@testing-library/react";
import { QueryClient } from "@tanstack/react-query";
import { act } from "react";
import { beforeEach, describe, expect, it, vi } from "vite-plus/test";

const mocks = vi.hoisted(() => ({
  upgrade: vi.fn(),
  archive: vi.fn(),
  rebuild: vi.fn(),
  invalidateQueries: vi.fn(() => Promise.resolve()),
  navigate: vi.fn(),
  restore: vi.fn(),
  toastAdd: vi.fn(() => "toast"),
  toastUpdate: vi.fn(),
  transfer: vi.fn(),
  waitForOperation: vi.fn(),
}));

vi.mock("~/api/client", () => ({
  api: {
    instances: {
      upgrade: mocks.upgrade,
      archive: mocks.archive,
      rebuild: mocks.rebuild,
      restore: mocks.restore,
      transfer: mocks.transfer,
    },
  },
}));

vi.mock("~/components/ui/toast", () => ({
  toast: { add: mocks.toastAdd, update: mocks.toastUpdate },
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

vi.mock("@opengent/sdk", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@opengent/sdk")>();
  return { ...actual, waitForOperation: mocks.waitForOperation };
});

import { dashboardKeys } from "~/features/dashboard/api";
import { instanceKeys } from "~/features/instances/api";
import { invalidateInstanceViews, useInstanceAction } from "~/features/instances/useInstanceAction";

beforeEach(() => {
  vi.clearAllMocks();
  mocks.archive.mockResolvedValue({ operation: { id: "op_archive", status: "queued" } });
  mocks.restore.mockResolvedValue({ operation: { id: "op_restore", status: "queued" } });
  mocks.transfer.mockResolvedValue({ id: "ins_1", name: "Development" });
  mocks.waitForOperation.mockResolvedValue({ id: "op_1", status: "succeeded" });
});

describe("invalidateInstanceViews", () => {
  it("invalidates instance pages and the dashboard card without invalidating usage", async () => {
    const queryClient = new QueryClient();
    const listKey = instanceKeys.list("acme", {});
    const detailKey = instanceKeys.detail("acme", "ins_1");
    const dashboardKey = dashboardKeys.instanceStats("acme");
    const usageKey = dashboardKeys.usage("acme", "Asia/Shanghai");
    for (const key of [listKey, detailKey, dashboardKey, usageKey]) {
      queryClient.setQueryData(key, {});
    }

    await invalidateInstanceViews(queryClient, "acme");

    expect(queryClient.getQueryState(listKey)?.isInvalidated).toBe(true);
    expect(queryClient.getQueryState(detailKey)?.isInvalidated).toBe(true);
    expect(queryClient.getQueryState(dashboardKey)?.isInvalidated).toBe(true);
    expect(queryClient.getQueryState(usageKey)?.isInvalidated).toBe(false);
  });
});

describe("useInstanceAction", () => {
  it("offers to confirm restoring an earlier snapshot when the tenant requires it", async () => {
    const { OpenGentOperationError } = await import("@opengent/sdk");
    mocks.rebuild.mockResolvedValue({ operation: { id: "op_rebuild", status: "queued" } });
    mocks.waitForOperation.mockRejectedValueOnce(
      new OpenGentOperationError("op_rebuild", "SNAPSHOT_FALLBACK_NOT_CONFIRMED", "confirm"),
    );
    const { result } = renderHook(() => useInstanceAction("acme"));

    await act(() => result.current("rebuild", { id: "ins_1", name: "Development" }));

    expect(mocks.rebuild).toHaveBeenCalledWith({
      path: { instance: "ins_1" },
      headers: { "Idempotency-Key": expect.any(String) },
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

  it("restores an archived instance without a request body", async () => {
    const { result } = renderHook(() => useInstanceAction("acme"));

    await act(() => result.current("restore", { id: "ins_1", name: "Development" }));

    expect(mocks.restore).toHaveBeenCalledWith({
      path: { instance: "ins_1" },
      headers: { "Idempotency-Key": expect.any(String) },
    });
    expect(mocks.toastAdd).toHaveBeenCalledWith(expect.objectContaining({ type: "loading" }));
    expect(mocks.waitForOperation).toHaveBeenCalledWith(expect.any(Object), "op_restore", {
      intervalMs: 1500,
    });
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
      headers: { "Idempotency-Key": expect.any(String) },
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
      headers: { "Idempotency-Key": expect.any(String) },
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
      headers: { "Idempotency-Key": expect.any(String) },
    });

    await act(() =>
      result.current("restore", { id: "ins_1", name: "Development" }, { targetId: "tgt_2" }),
    );
    expect(mocks.restore).toHaveBeenLastCalledWith({
      path: { instance: "ins_1" },
      headers: { "Idempotency-Key": expect.any(String) },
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
      headers: { "Idempotency-Key": expect.any(String) },
      body: { reason: "Offboarding" },
    });
    expect(mocks.toastAdd).toHaveBeenCalledWith(expect.objectContaining({ type: "loading" }));
    expect(mocks.waitForOperation).toHaveBeenCalledWith(expect.any(Object), "op_archive", {
      intervalMs: 1500,
    });
  });

  it("sends the new owner and invalidates the instance views", async () => {
    const { result } = renderHook(() => useInstanceAction("acme"));

    await act(() =>
      result.current("transfer", { id: "ins_1", name: "Development" }, { ownerId: "usr_2" }),
    );

    expect(mocks.transfer).toHaveBeenCalledWith({
      path: { instance: "ins_1" },
      headers: { "Idempotency-Key": expect.any(String) },
      body: { owner_id: "usr_2" },
    });
    expect(mocks.invalidateQueries).toHaveBeenCalledWith({
      queryKey: instanceKeys.all("acme"),
    });
    expect(mocks.invalidateQueries).toHaveBeenCalledWith({
      queryKey: dashboardKeys.instanceStats("acme"),
    });
    expect(mocks.waitForOperation).not.toHaveBeenCalled();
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
    expect(mocks.waitForOperation).not.toHaveBeenCalled();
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
    expect(mocks.waitForOperation).not.toHaveBeenCalled();
    expect(mocks.toastAdd).toHaveBeenCalledWith(
      expect.objectContaining({
        type: "info",
        title: "镜像就绪后生效",
        description: expect.stringContaining("已排队构建"),
      }),
    );
  });

  it("tracks the restart operation for asynchronous upgrades without blocking caller resolution", async () => {
    let finishOp: (() => void) | undefined;
    mocks.upgrade.mockResolvedValue({ operation: { id: "op_upgrade", status: "running" } });
    mocks.waitForOperation.mockImplementationOnce(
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
    expect(mocks.waitForOperation).toHaveBeenCalledWith(expect.anything(), "op_upgrade", {
      intervalMs: 1500,
    });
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
});
