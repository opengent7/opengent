import type { components } from "@opengent/sdk";
import { QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { createQueryClient } from "~/api/queryClient";
import {
  ALL_NODES_CONCURRENCY,
  ALL_NODES_POLL_INTERVAL_MS,
  k8sRbacManifestQuery,
  machineKeys,
  nodeMutationFilters,
  sandboxDriversQuery,
  useAllNodes,
} from "~/features/machines/api";

type Node = components["schemas"]["Node"];

function makeNode(id: string): Node {
  return {
    id,
    hostname: `host-${id}`,
    status: "ready",
    cordoned: false,
    draining: false,
    firewall_status: "healthy",
    capacity: { cpu_millis: 4000, memory_bytes: 8 * 1024 ** 3, disk_bytes: 40 * 1024 ** 3 },
    used: { cpu_millis: 1000, memory_bytes: 2 * 1024 ** 3, disk_bytes: 10 * 1024 ** 3 },
    running_instances: 1,
    os: "linux",
    arch: "amd64",
    kernel: "6.8.0",
    form_factor: "vm",
    kvm: false,
    cgroup_version: "v2",
    firewall_healthy: true,
    sandbox_runtimes: ["runc"],
    agent_version: "0.5.0",
    last_heartbeat_at: "2026-12-08T00:00:00Z",
    created_at: "2026-12-01T00:00:00Z",
  };
}

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("useAllNodes", () => {
  it("consolidates 50 targets into 1 cache entry, bounds concurrency, avoids idle polling, and preserves unrelated cached queries on unmount", async () => {
    vi.useFakeTimers();
    const qc = createQueryClient();
    for (let i = 0; i < 30; i += 1) {
      await qc.fetchQuery({
        queryKey: ["tenant", "acme", "unrelated", i],
        queryFn: async () => ({ index: i }),
      });
    }

    const targets = Array.from({ length: 50 }, (_, i) => ({
      id: `tgt_${String(i).padStart(2, "0")}`,
      name: `target-${i}`,
      type: "docker",
    }));

    let inFlight = 0;
    let peakConcurrent = 0;
    const seenSignals: AbortSignal[] = [];
    const listNodes = vi.spyOn(api.targets, "listNodes").mockImplementation(async (args) => {
      if (args.signal) seenSignals.push(args.signal);
      inFlight += 1;
      peakConcurrent = Math.max(peakConcurrent, inFlight);
      await new Promise((resolve) => setTimeout(resolve, 20));
      inFlight -= 1;
      return { items: [makeNode(`nod_${args.path.target}`)] };
    });

    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={qc}>{children}</QueryClientProvider>
    );

    const { result, unmount } = renderHook(() => useAllNodes("acme", targets), { wrapper });

    await act(async () => {
      await vi.advanceTimersByTimeAsync(1000);
    });

    expect(result.current.isPending).toBe(false);
    expect(result.current.error).toBeNull();
    expect(result.current.nodes).toHaveLength(50);
    expect(listNodes).toHaveBeenCalledTimes(50);
    expect(peakConcurrent).toBe(ALL_NODES_CONCURRENCY);
    expect(seenSignals).toHaveLength(50);

    const allNodeQueries = qc.getQueryCache().findAll({ queryKey: machineKeys.allNodes("acme") });
    expect(allNodeQueries).toHaveLength(1);
    expect(qc.getQueryCache().findAll({ queryKey: machineKeys.targets("acme") })).toHaveLength(1);

    listNodes.mockClear();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(120_000);
    });
    expect(listNodes).not.toHaveBeenCalled();

    unmount();

    for (let i = 0; i < 30; i += 1) {
      expect(qc.getQueryData(["tenant", "acme", "unrelated", i])).toEqual({ index: i });
    }
    qc.clear();
  });

  it("skips idle polling for healthy targets, polls only transitional targets, pauses when hidden, and supports explicit refetch", async () => {
    vi.useFakeTimers();
    const qc = createQueryClient();
    const targets = [
      { id: "tgt_b", name: "Beta", type: "docker" },
      { id: "tgt_sb", name: "Sandbox", type: "sandbox" },
      { id: "tgt_no_nodes", name: "NoNodes", type: "docker", capabilities: { nodes: false } },
      { id: "tgt_a", name: "Alpha", type: "docker" },
    ];
    const listNodes = vi
      .spyOn(api.targets, "listNodes")
      .mockImplementation(async (args) => ({ items: [makeNode(`nod_${args.path.target}`)] }));

    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={qc}>{children}</QueryClientProvider>
    );

    const { result, rerender, unmount } = renderHook(
      ({ items }) => useAllNodes("acme", items, { poll: true }),
      { initialProps: { items: targets }, wrapper },
    );

    await act(async () => {
      await vi.advanceTimersByTimeAsync(50);
    });

    expect(listNodes).toHaveBeenCalledTimes(2);
    expect(result.current.nodes.map((n) => n.target.id)).toEqual(["tgt_b", "tgt_a"]);

    listNodes.mockClear();
    rerender({ items: [targets[3]!, targets[0]!] });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(ALL_NODES_POLL_INTERVAL_MS * 2 + 2_000);
    });
    expect(listNodes).not.toHaveBeenCalled();

    await act(async () => {
      result.current.refetch();
      await vi.advanceTimersByTimeAsync(50);
    });
    expect(listNodes).toHaveBeenCalledTimes(2);

    unmount();
    qc.clear();
  });

  it("polls only targets with transitional nodes and stops once settled or while hidden", async () => {
    vi.useFakeTimers();
    const qc = createQueryClient();
    const targets = [
      { id: "tgt_healthy", name: "Healthy", type: "docker" },
      { id: "tgt_draining", name: "Draining", type: "docker" },
    ];
    let drainingDone = false;
    const listNodes = vi.spyOn(api.targets, "listNodes").mockImplementation(async (args) => {
      if (args.path.target === "tgt_draining") {
        return {
          items: [{ ...makeNode("nod_drain"), draining: !drainingDone }],
        };
      }
      return { items: [makeNode("nod_healthy")] };
    });

    const visibilityDescriptor = Object.getOwnPropertyDescriptor(document, "visibilityState");
    let visibility: DocumentVisibilityState = "hidden";
    Object.defineProperty(document, "visibilityState", {
      configurable: true,
      get: () => visibility,
    });

    try {
      const wrapper = ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={qc}>{children}</QueryClientProvider>
      );

      const { result, unmount } = renderHook(() => useAllNodes("acme", targets, { poll: true }), {
        wrapper,
      });

      await act(async () => {
        await vi.advanceTimersByTimeAsync(50);
      });
      expect(listNodes).toHaveBeenCalledTimes(2);
      listNodes.mockClear();

      await act(async () => {
        await vi.advanceTimersByTimeAsync(ALL_NODES_POLL_INTERVAL_MS + 2_000);
      });
      expect(listNodes).not.toHaveBeenCalled();

      visibility = "visible";
      act(() => {
        document.dispatchEvent(new Event("visibilitychange"));
      });
      await act(async () => {
        await vi.advanceTimersByTimeAsync(ALL_NODES_POLL_INTERVAL_MS + 50);
      });
      expect(listNodes).toHaveBeenCalledTimes(1);
      expect(listNodes.mock.calls[0]?.[0]?.path.target).toBe("tgt_draining");

      drainingDone = true;
      listNodes.mockClear();
      await act(async () => {
        await vi.advanceTimersByTimeAsync(ALL_NODES_POLL_INTERVAL_MS + 50);
      });
      expect(listNodes).toHaveBeenCalledTimes(1);
      expect(result.current.nodes.find((n) => n.id === "nod_drain")?.draining).toBe(false);

      listNodes.mockClear();
      await act(async () => {
        await vi.advanceTimersByTimeAsync(ALL_NODES_POLL_INTERVAL_MS * 2 + 50);
      });
      expect(listNodes).not.toHaveBeenCalled();

      unmount();
    } finally {
      if (visibilityDescriptor) {
        Object.defineProperty(document, "visibilityState", visibilityDescriptor);
      } else {
        Reflect.deleteProperty(document, "visibilityState");
      }
      qc.clear();
    }
  });

  it("handles undefined and empty target lists without calling listNodes, and cancels in-flight batches on unmount", async () => {
    const qc = createQueryClient();
    const listNodes = vi.spyOn(api.targets, "listNodes");
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={qc}>{children}</QueryClientProvider>
    );

    const { result, rerender } = renderHook(
      ({ items }: { items: { id: string; name: string; type?: string }[] | undefined }) =>
        useAllNodes("acme", items),
      {
        initialProps: {
          items: undefined as { id: string; name: string; type?: string }[] | undefined,
        },
        wrapper,
      },
    );
    expect(result.current.isPending).toBe(true);
    expect(listNodes).not.toHaveBeenCalled();

    rerender({ items: [{ id: "tgt_sb", name: "SB", type: "sandbox" }] });
    expect(result.current.isPending).toBe(false);
    expect(result.current.nodes).toEqual([]);
    expect(listNodes).not.toHaveBeenCalled();

    const signals: AbortSignal[] = [];
    listNodes.mockImplementation(
      (args) =>
        new Promise((_resolve, reject) => {
          if (args.signal) {
            signals.push(args.signal);
            args.signal.addEventListener("abort", () =>
              reject(new DOMException("Aborted", "AbortError")),
            );
          }
        }),
    );

    const many = Array.from({ length: 12 }, (_, i) => ({
      id: `tgt_${i}`,
      name: `t-${i}`,
      type: "docker",
    }));
    const { unmount } = renderHook(() => useAllNodes("acme", many), { wrapper });
    await waitFor(() => expect(signals).toHaveLength(ALL_NODES_CONCURRENCY));
    unmount();
    await qc.cancelQueries({ queryKey: machineKeys.allNodes("acme") });
    expect(signals.every((s) => s.aborted)).toBe(true);
    expect(listNodes).toHaveBeenCalledTimes(ALL_NODES_CONCURRENCY);
    qc.clear();
  });

  it("invalidates allNodes via nodeMutationFilters", async () => {
    const qc = createQueryClient();
    const key = [...machineKeys.allNodes("acme"), ["tgt_1"]];
    qc.setQueryData(key, { tgt_1: [] });
    await Promise.all(
      nodeMutationFilters("acme", "tgt_1").map((filter) => qc.invalidateQueries(filter)),
    );
    expect(qc.getQueryState(key)?.isInvalidated).toBe(true);
    qc.clear();
  });

  it("preserves nodes from surviving targets when one target fails and throws only when all targets fail", async () => {
    const qc = createQueryClient();
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={qc}>{children}</QueryClientProvider>
    );
    const targets = [
      { id: "tgt_1", name: "Alpha", type: "docker" },
      { id: "tgt_2", name: "Broken", type: "docker" },
      { id: "tgt_3", name: "Gamma", type: "docker" },
    ];
    const partialErr = new Error("500 target unavailable");
    const listNodes = vi.spyOn(api.targets, "listNodes").mockImplementation(async (args) => {
      if (args.path.target === "tgt_2") throw partialErr;
      return { items: [makeNode(`nod_${args.path.target}`)] };
    });

    const { result, unmount } = renderHook(() => useAllNodes("acme", targets), { wrapper });

    await waitFor(() => expect(result.current.isPending).toBe(false));
    expect(listNodes).toHaveBeenCalledTimes(3);
    expect(result.current.nodes.map((n) => n.id)).toEqual(["nod_tgt_1", "nod_tgt_3"]);
    expect(result.current.nodes.map((n) => n.target.id)).toEqual(["tgt_1", "tgt_3"]);
    expect(result.current.error).toBe(partialErr);
    expect(result.current.isError).toBe(true);
    unmount();

    const qcAllFail = createQueryClient();
    qcAllFail.setDefaultOptions({ queries: { retry: false } });
    const allFailWrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={qcAllFail}>{children}</QueryClientProvider>
    );
    const totalErr = new Error("503 cluster offline");
    listNodes.mockRejectedValue(totalErr);

    const failHook = renderHook(() => useAllNodes("acme", targets.slice(0, 2)), {
      wrapper: allFailWrapper,
    });
    await waitFor(() => expect(failHook.result.current.isPending).toBe(false), { timeout: 5_000 });
    expect(failHook.result.current.nodes).toEqual([]);
    expect(failHook.result.current.error).toBe(totalErr);
    expect(failHook.result.current.isError).toBe(true);
    failHook.unmount();

    qc.clear();
    qcAllFail.clear();
  });
});

describe("k8sRbacManifestQuery and sandboxDriversQuery staleTime", () => {
  it("configures infinite staleTime on k8sRbacManifestQuery and avoids redundant refetches across 5 remounts spaced 16s apart", async () => {
    vi.useFakeTimers();
    expect(k8sRbacManifestQuery("acme").staleTime).toBe(Number.POSITIVE_INFINITY);

    const getRbac = vi
      .spyOn(api.targets, "getK8sRbacManifest")
      .mockResolvedValue({ manifest: "apiVersion: v1\nkind: Namespace" });
    const qc = createQueryClient();
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={qc}>{children}</QueryClientProvider>
    );

    for (let mount = 0; mount < 5; mount += 1) {
      if (mount > 0) {
        await act(async () => {
          await vi.advanceTimersByTimeAsync(16_000);
        });
      }
      const { result, unmount } = renderHook(() => useQuery(k8sRbacManifestQuery("acme")), {
        wrapper,
      });
      await act(async () => {
        await vi.advanceTimersByTimeAsync(10);
      });
      expect(result.current.data?.manifest).toBe("apiVersion: v1\nkind: Namespace");
      unmount();
    }

    expect(getRbac).toHaveBeenCalledTimes(1);
    qc.clear();
  });

  it("refetches k8sRbacManifestQuery on remount after a failed fetch", async () => {
    const getRbac = vi
      .spyOn(api.targets, "getK8sRbacManifest")
      .mockRejectedValueOnce(new Error("temporary failure"))
      .mockResolvedValueOnce({ manifest: "kind: ClusterRole" });
    const qc = createQueryClient();
    qc.setDefaultOptions({ queries: { retry: false } });
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={qc}>{children}</QueryClientProvider>
    );

    const first = renderHook(() => useQuery(k8sRbacManifestQuery("acme")), { wrapper });
    await waitFor(() => expect(first.result.current.isError).toBe(true));
    first.unmount();

    const second = renderHook(() => useQuery(k8sRbacManifestQuery("acme")), { wrapper });
    await waitFor(() => expect(second.result.current.data?.manifest).toBe("kind: ClusterRole"));
    second.unmount();

    expect(getRbac).toHaveBeenCalledTimes(2);
    qc.clear();
  });

  it("keeps sandboxDriversQuery at default staleTime since plan and relay mutations do not invalidate it", () => {
    expect(sandboxDriversQuery("acme").staleTime).toBeUndefined();
  });
});
