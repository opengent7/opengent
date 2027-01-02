import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { advanceSessionEpoch } from "~/features/auth/session";
import {
  clearMemberNameCache,
  getMemberNameCacheSize,
  MEMBER_NAME_CACHE_MAX,
  MEMBER_NAME_CACHE_TTL_MS,
  patchProjectInCache,
  projectKeys,
  projectMemberNonVerifyFilter,
  removeProjectFromCache,
  seedMemberNameCache,
  type TenantMemberSummary,
  upsertProjectInCache,
  useMemberNames,
} from "~/features/projects/api";
import { membersPageQuery } from "~/features/users/api";

function makeMember(id: string, name = `Name ${id}`): TenantMemberSummary {
  return {
    user_id: id,
    name,
    email: `${id}@example.com`,
    role: "member",
    status: "active",
    joined_at: "2026-10-01T00:00:00Z",
  };
}

function makeWrapper(client: QueryClient) {
  return function Wrapper({ children }: { children: ReactNode }) {
    return <QueryClientProvider client={client}>{children}</QueryClientProvider>;
  };
}

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("useMemberNames cache, microtask coalescing, and isolation", () => {
  it("coalesces concurrent useMemberNames calls in the same microtask into one batched /members request", async () => {
    const listSpy = vi.spyOn(api.members, "listTenant").mockImplementation((async (opts: {
      query?: { user_id?: string[] };
    }) => ({
      items: (opts.query?.user_id ?? []).map((id) => makeMember(id)),
    })) as never);

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { result } = renderHook(
      () => ({
        tasks: useMemberNames("acme", ["usr_1", "usr_2"]),
        audit: useMemberNames("acme", ["usr_2", "usr_3"]),
      }),
      { wrapper: makeWrapper(client) },
    );

    await waitFor(() => {
      expect(result.current.tasks.name("usr_1")).toBe("Name usr_1");
      expect(result.current.tasks.name("usr_2")).toBe("Name usr_2");
      expect(result.current.audit.name("usr_3")).toBe("Name usr_3");
    });
    expect(listSpy).toHaveBeenCalledTimes(1);
    expect(listSpy).toHaveBeenCalledWith(
      expect.objectContaining({
        path: { tenant: "acme" },
        query: { user_id: ["usr_1", "usr_2", "usr_3"], page_size: 200 },
        signal: expect.any(AbortSignal),
      }),
    );
  });

  it("seeds cache from membersPageQuery so subsequent useMemberNames calls make zero HTTP requests", async () => {
    const listSpy = vi.spyOn(api.members, "listTenant").mockResolvedValue({
      items: [makeMember("usr_1", "Alice"), makeMember("usr_2", "Bob")],
    } as never);

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    await client.fetchQuery(membersPageQuery("acme", undefined));
    expect(listSpy).toHaveBeenCalledTimes(1);
    listSpy.mockClear();

    const { result } = renderHook(() => useMemberNames("acme", ["usr_1", "usr_2"]), {
      wrapper: makeWrapper(client),
    });

    expect(result.current.name("usr_1")).toBe("Alice");
    expect(result.current.name("usr_2")).toBe("Bob");
    await waitFor(() => expect(result.current.query.isSuccess).toBe(true));
    expect(listSpy).not.toHaveBeenCalled();
  });

  it("isolates cache strictly across tenants so acme never bleeds into globex", async () => {
    const listSpy = vi.spyOn(api.members, "listTenant").mockImplementation((async (opts: {
      path: { tenant: string };
      query?: { user_id?: string[] };
    }) => ({
      items: (opts.query?.user_id ?? []).map((id) => makeMember(id, `${opts.path.tenant}:${id}`)),
    })) as never);

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    seedMemberNameCache("acme", [makeMember("usr_1", "Acme Alice")], client);

    const acmeHook = renderHook(() => useMemberNames("acme", ["usr_1"]), {
      wrapper: makeWrapper(client),
    });
    expect(acmeHook.result.current.name("usr_1")).toBe("Acme Alice");
    await waitFor(() => expect(acmeHook.result.current.query.isSuccess).toBe(true));
    expect(listSpy).not.toHaveBeenCalled();

    const globexHook = renderHook(() => useMemberNames("globex", ["usr_1"]), {
      wrapper: makeWrapper(client),
    });
    expect(globexHook.result.current.name("usr_1")).not.toBe("Acme Alice");
    await waitFor(() => expect(globexHook.result.current.name("usr_1")).toBe("globex:usr_1"));
    expect(listSpy).toHaveBeenCalledTimes(1);
  });

  it("clears and isolates cache when session epoch advances, and ignores stale in-flight responses", async () => {
    let resolveInFlight!: (val: { items: TenantMemberSummary[] }) => void;
    const listSpy = vi
      .spyOn(api.members, "listTenant")
      .mockImplementationOnce(
        () =>
          new Promise((resolve) => {
            resolveInFlight = resolve as never;
          }) as never,
      )
      .mockResolvedValueOnce({ items: [makeMember("usr_1", "Session2 Alice")] } as never);

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    seedMemberNameCache("acme", [makeMember("usr_cached", "Session1 Cached")], client);
    expect(getMemberNameCacheSize(client)).toBe(1);

    const inFlight = renderHook(() => useMemberNames("acme", ["usr_1"]), {
      wrapper: makeWrapper(client),
    });
    await waitFor(() => expect(listSpy).toHaveBeenCalledTimes(1));

    advanceSessionEpoch();
    expect(getMemberNameCacheSize(client)).toBe(0);

    resolveInFlight({ items: [makeMember("usr_1", "Stale Session1 Alice")] });
    await Promise.resolve();
    await Promise.resolve();
    expect(getMemberNameCacheSize(client)).toBe(0);
    inFlight.unmount();

    client.clear();
    const fresh = renderHook(() => useMemberNames("acme", ["usr_1"]), {
      wrapper: makeWrapper(client),
    });
    await waitFor(() => expect(fresh.result.current.name("usr_1")).toBe("Session2 Alice"));
    expect(listSpy).toHaveBeenCalledTimes(2);
  });

  it("keeps sibling callers alive when one caller in a coalesced batch aborts, and aborts upstream only when all callers abort", async () => {
    const signals: AbortSignal[] = [];
    let resolveFirstBatch!: (val: { items: TenantMemberSummary[] }) => void;
    const listSpy = vi
      .spyOn(api.members, "listTenant")
      .mockImplementationOnce(((opts: { signal: AbortSignal }) => {
        signals.push(opts.signal);
        return new Promise((resolve) => {
          resolveFirstBatch = resolve as never;
        });
      }) as never)
      .mockImplementationOnce(((opts: { signal: AbortSignal }) => {
        signals.push(opts.signal);
        return new Promise((_resolve, reject) => {
          opts.signal.addEventListener("abort", () =>
            reject(new DOMException("Aborted", "AbortError")),
          );
        });
      }) as never);

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const wrapper = makeWrapper(client);

    const hookA = renderHook(() => useMemberNames("acme", ["usr_a"]), { wrapper });
    const hookB = renderHook(() => useMemberNames("acme", ["usr_b"]), { wrapper });

    await waitFor(() => expect(listSpy).toHaveBeenCalledTimes(1));
    expect(signals[0]?.aborted).toBe(false);

    await client.cancelQueries({
      queryKey: ["tenant", "acme", "members", "byId", ["usr_a"]],
      exact: true,
    });
    expect(signals[0]?.aborted).toBe(false);

    resolveFirstBatch({ items: [makeMember("usr_a", "Alice"), makeMember("usr_b", "Bob")] });
    await waitFor(() => expect(hookB.result.current.name("usr_b")).toBe("Bob"));
    hookA.unmount();
    hookB.unmount();

    const hookC = renderHook(() => useMemberNames("acme", ["usr_c"]), { wrapper });
    await waitFor(() => expect(listSpy).toHaveBeenCalledTimes(2));
    expect(signals[1]?.aborted).toBe(false);
    await client.cancelQueries({
      queryKey: ["tenant", "acme", "members", "byId", ["usr_c"]],
      exact: true,
    });
    expect(signals[1]?.aborted).toBe(true);
    hookC.unmount();
  });

  it("splits >200 coalesced IDs cleanly into <=200-ID batches", async () => {
    const requestedChunkSizes: number[] = [];
    const listSpy = vi.spyOn(api.members, "listTenant").mockImplementation((async (opts: {
      query?: { user_id?: string[] };
    }) => {
      const ids = opts.query?.user_id ?? [];
      requestedChunkSizes.push(ids.length);
      return { items: ids.map((id) => makeMember(id)) };
    }) as never);

    const idsA = Array.from({ length: 150 }, (_, i) => `u_${String(i).padStart(3, "0")}`);
    const idsB = Array.from({ length: 300 }, (_, i) => `u_${String(i + 150).padStart(3, "0")}`);
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });

    const { result } = renderHook(
      () => ({
        a: useMemberNames("acme", idsA),
        b: useMemberNames("acme", idsB),
      }),
      { wrapper: makeWrapper(client) },
    );

    await waitFor(() => {
      expect(result.current.a.name("u_000")).toBe("Name u_000");
      expect(result.current.b.name("u_449")).toBe("Name u_449");
    });
    expect(listSpy).toHaveBeenCalledTimes(3);
    expect(requestedChunkSizes).toEqual([200, 200, 50]);
  });

  it("enforces bounded LRU capacity (MAX=2000) and 60s TTL expiration", async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const baseTime = 1_700_000_000_000;
    const dateSpy = vi.spyOn(Date, "now").mockReturnValue(baseTime);

    const initial = Array.from({ length: MEMBER_NAME_CACHE_MAX }, (_, i) =>
      makeMember(`u_${i}`, `Initial ${i}`),
    );
    seedMemberNameCache("acme", initial, client, baseTime);
    expect(getMemberNameCacheSize(client)).toBe(MEMBER_NAME_CACHE_MAX);

    const listSpy = vi.spyOn(api.members, "listTenant").mockImplementation((async (opts: {
      query?: { user_id?: string[] };
    }) => ({
      items: (opts.query?.user_id ?? []).map((id) => makeMember(id, `Refetched ${id}`)),
    })) as never);

    const touch = renderHook(() => useMemberNames("acme", ["u_0"]), {
      wrapper: makeWrapper(client),
    });
    await waitFor(() => expect(touch.result.current.query.isSuccess).toBe(true));
    expect(listSpy).not.toHaveBeenCalled();
    touch.unmount();

    const extra = Array.from({ length: 50 }, (_, i) => makeMember(`u_extra_${i}`, `Extra ${i}`));
    seedMemberNameCache("acme", extra, client, baseTime);
    expect(getMemberNameCacheSize(client)).toBe(MEMBER_NAME_CACHE_MAX);

    client.clear();
    const check = renderHook(() => useMemberNames("acme", ["u_0", "u_1"]), {
      wrapper: makeWrapper(client),
    });
    await waitFor(() => expect(check.result.current.name("u_1")).toBe("Refetched u_1"));
    expect(check.result.current.name("u_0")).toBe("Initial 0");
    expect(listSpy).toHaveBeenCalledTimes(1);
    expect(listSpy).toHaveBeenCalledWith(
      expect.objectContaining({ query: { user_id: ["u_1"], page_size: 200 } }),
    );
    check.unmount();

    listSpy.mockClear();
    client.clear();
    dateSpy.mockReturnValue(baseTime + MEMBER_NAME_CACHE_TTL_MS + 1);
    const expired = renderHook(() => useMemberNames("acme", ["u_0"]), {
      wrapper: makeWrapper(client),
    });
    await waitFor(() => expect(expired.result.current.name("u_0")).toBe("Refetched u_0"));
    expect(listSpy).toHaveBeenCalledTimes(1);

    clearMemberNameCache(client);
    expect(getMemberNameCacheSize(client)).toBe(0);
  });

  it("caps flushMemberBucket concurrency to 6 when coalescing >1200 missing IDs", async () => {
    let inFlight = 0;
    let peakInFlight = 0;
    const listSpy = vi.spyOn(api.members, "listTenant").mockImplementation((async (opts: {
      query?: { user_id?: string[] };
    }) => {
      inFlight += 1;
      if (inFlight > peakInFlight) peakInFlight = inFlight;
      await new Promise((r) => setTimeout(r, 15));
      inFlight -= 1;
      return { items: (opts.query?.user_id ?? []).map((id) => makeMember(id)) };
    }) as never);

    const ids = Array.from({ length: 1650 }, (_, i) => `u_bulk_${String(i).padStart(4, "0")}`);
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { result } = renderHook(() => useMemberNames("acme", ids), {
      wrapper: makeWrapper(client),
    });

    await waitFor(() => {
      expect(result.current.name("u_bulk_1649")).toBe("Name u_bulk_1649");
    });
    expect(listSpy).toHaveBeenCalledTimes(9);
    expect(peakInFlight).toBeLessThanOrEqual(6);
    expect(peakInFlight).toBeGreaterThan(1);
  });

  it("patches project cache helpers and excludes byId queries in projectMemberNonVerifyFilter", async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const p1 = {
      id: "prj_1",
      slug: "alpha",
      name: "Alpha",
      description: "",
      status: "active" as const,
      member_count: 1,
      instance_count: 0,
      created_at: "2026-10-01T00:00:00Z",
    };
    const p2 = { ...p1, id: "prj_2", slug: "beta", name: "Beta" };
    client.setQueryData(projectKeys.list("acme"), [p1]);

    upsertProjectInCache(client, "acme", p2);
    expect(client.getQueryData(projectKeys.detail("acme", "prj_2"))).toEqual(p2);
    expect(
      (client.getQueryData(projectKeys.list("acme")) as (typeof p1)[]).map((p) => p.id),
    ).toEqual(["prj_2", "prj_1"]);

    patchProjectInCache(client, "acme", "prj_1", { status: "archived" });
    expect(
      (client.getQueryData(projectKeys.list("acme")) as (typeof p1)[]).find((p) => p.id === "prj_1")
        ?.status,
    ).toBe("archived");

    removeProjectFromCache(client, "acme", "prj_2");
    expect(client.getQueryData(projectKeys.detail("acme", "prj_2"))).toBeUndefined();
    expect(
      (client.getQueryData(projectKeys.list("acme")) as (typeof p1)[]).map((p) => p.id),
    ).toEqual(["prj_1"]);

    const pageKey = [...projectKeys.members("acme", "prj_1"), "page", "", ""];
    const verifyKey = [...projectKeys.members("acme", "prj_1"), "byId", ["usr_1"]];
    client.setQueryData(pageKey, { items: [] });
    client.setQueryData(verifyKey, { items: [] });
    await client.invalidateQueries(projectMemberNonVerifyFilter("acme", "prj_1"));
    expect(client.getQueryState(pageKey)?.isInvalidated).toBe(true);
    expect(client.getQueryState(verifyKey)?.isInvalidated).toBe(false);
  });
});
