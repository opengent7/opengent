import { QueryClient } from "@tanstack/react-query";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api, ApiError } from "~/api/client";
import { LIST_QUERY_GC_TIME_MS } from "~/api/queryClient";
import { projectKeys } from "~/features/projects/api";
import { tenantHasActiveProjectWithMemberQuery, tenantKeys } from "~/features/tenants/api";

type ProjectItem = {
  id: string;
  status: "active" | "archived";
  member_count: number;
};

type PageSpec = {
  items: ProjectItem[];
  next_page_token?: string;
};

afterEach(() => {
  vi.restoreAllMocks();
});

describe("tenantHasActiveProjectWithMemberQuery", () => {
  it("uses the expected queryKey under projects prefix and bounded gcTime", () => {
    const opts = tenantHasActiveProjectWithMemberQuery("acme");
    expect(opts.queryKey).toEqual(tenantKeys.activeProjectWithMemberProbe("acme"));
    expect(opts.queryKey).toEqual([
      ...tenantKeys.all("acme"),
      "projects",
      "probe",
      "active-with-member",
    ]);
    expect(opts.gcTime).toBe(LIST_QUERY_GC_TIME_MS);
    expect(opts.staleTime).toBe(60_000);
  });

  it("is automatically invalidated by non-exact projectKeys.list(slug) invalidations", async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const probeKey = tenantKeys.activeProjectWithMemberProbe("acme");
    const otherTenantProbeKey = tenantKeys.activeProjectWithMemberProbe("beta");
    client.setQueryData(probeKey, false);
    client.setQueryData(otherTenantProbeKey, false);

    await client.invalidateQueries({ queryKey: projectKeys.list("acme") });

    expect(client.getQueryState(probeKey)?.isInvalidated).toBe(true);
    expect(client.getQueryState(otherTenantProbeKey)?.isInvalidated).toBe(false);
  });

  it.each<{
    name: string;
    pages: PageSpec[];
    expected: boolean;
    expectedCalls: number;
    expectedPageSizes: number[];
  }>([
    {
      name: "matches on page 1 in a single request with page_size 20",
      pages: [
        {
          items: [
            { id: "prj_archived", status: "archived", member_count: 5 },
            { id: "prj_empty", status: "active", member_count: 0 },
            { id: "prj_ok", status: "active", member_count: 2 },
          ],
          next_page_token: "tok_2",
        },
        {
          items: [{ id: "prj_never", status: "active", member_count: 1 }],
        },
      ],
      expected: true,
      expectedCalls: 1,
      expectedPageSizes: [20],
    },
    {
      name: "matches on page 3 using page_size 20 then 200 on fallback pages",
      pages: [
        {
          items: [{ id: "prj_1", status: "active", member_count: 0 }],
          next_page_token: "tok_2",
        },
        {
          items: [{ id: "prj_2", status: "archived", member_count: 3 }],
          next_page_token: "tok_3",
        },
        {
          items: [{ id: "prj_3", status: "active", member_count: 1 }],
          next_page_token: "tok_4",
        },
      ],
      expected: true,
      expectedCalls: 3,
      expectedPageSizes: [20, 200, 200],
    },
    {
      name: "returns false when no page contains an active project with members",
      pages: [
        {
          items: [{ id: "prj_1", status: "active", member_count: 0 }],
          next_page_token: "tok_2",
        },
        {
          items: [{ id: "prj_2", status: "archived", member_count: 4 }],
          next_page_token: "",
        },
      ],
      expected: false,
      expectedCalls: 2,
      expectedPageSizes: [20, 200],
    },
    {
      name: "stops immediately on empty items even if next_page_token is present",
      pages: [
        {
          items: [],
          next_page_token: "tok_unexpected",
        },
      ],
      expected: false,
      expectedCalls: 1,
      expectedPageSizes: [20],
    },
    {
      name: "stops when next_page_token repeats adjacently instead of looping forever",
      pages: [
        {
          items: [{ id: "prj_1", status: "active", member_count: 0 }],
          next_page_token: "same_tok",
        },
        {
          items: [{ id: "prj_2", status: "active", member_count: 0 }],
          next_page_token: "same_tok",
        },
      ],
      expected: false,
      expectedCalls: 2,
      expectedPageSizes: [20, 200],
    },
    {
      name: "stops when next_page_token forms a non-adjacent A -> B -> A cycle",
      pages: [
        {
          items: [{ id: "prj_1", status: "active", member_count: 0 }],
          next_page_token: "tok_a",
        },
        {
          items: [{ id: "prj_2", status: "active", member_count: 0 }],
          next_page_token: "tok_b",
        },
        {
          items: [{ id: "prj_3", status: "active", member_count: 0 }],
          next_page_token: "tok_a",
        },
      ],
      expected: false,
      expectedCalls: 3,
      expectedPageSizes: [20, 200, 200],
    },
  ])("$name", async ({ pages, expected, expectedCalls, expectedPageSizes }) => {
    const listSpy = vi.spyOn(api.projects, "list");
    for (const page of pages) {
      listSpy.mockResolvedValueOnce(page as never);
    }

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const result = await client.fetchQuery(tenantHasActiveProjectWithMemberQuery("acme"));

    expect(result).toBe(expected);
    expect(listSpy).toHaveBeenCalledTimes(expectedCalls);
    expect(listSpy.mock.calls.map((c) => c[0]?.query?.page_size)).toEqual(expectedPageSizes);
    for (const [opts] of listSpy.mock.calls) {
      expect(opts?.headers).toEqual({ "X-OpenGent-Tenant": "acme" });
      expect(opts?.signal).toBeInstanceOf(AbortSignal);
    }
    if (expectedCalls >= 2) {
      expect(listSpy.mock.calls[0]?.[0]?.query?.page_token).toBeUndefined();
      expect(listSpy.mock.calls[1]?.[0]?.query?.page_token).toBe(pages[0]?.next_page_token);
    }
  });

  it("aborts immediately when signal is already aborted before fetching", async () => {
    const listSpy = vi.spyOn(api.projects, "list");
    const controller = new AbortController();
    controller.abort();

    const opts = tenantHasActiveProjectWithMemberQuery("acme");
    await expect(
      opts.queryFn!({
        client: new QueryClient(),
        queryKey: opts.queryKey,
        signal: controller.signal,
        meta: undefined,
      }),
    ).rejects.toMatchObject({ name: "AbortError" });
    expect(listSpy).not.toHaveBeenCalled();
  });

  it("stops paging when signal aborts between pages", async () => {
    const controller = new AbortController();
    const listSpy = vi.spyOn(api.projects, "list").mockImplementationOnce(async () => {
      controller.abort();
      return {
        items: [{ id: "prj_1", status: "active", member_count: 0 }],
        next_page_token: "tok_2",
      } as never;
    });

    const opts = tenantHasActiveProjectWithMemberQuery("acme");
    await expect(
      opts.queryFn!({
        client: new QueryClient(),
        queryKey: opts.queryKey,
        signal: controller.signal,
        meta: undefined,
      }),
    ).rejects.toMatchObject({ name: "AbortError" });
    expect(listSpy).toHaveBeenCalledTimes(1);
  });

  it("propagates API errors without swallowing them", async () => {
    const err = new ApiError(500, "INTERNAL", "boom", {}, "req_probe");
    vi.spyOn(api.projects, "list")
      .mockResolvedValueOnce({
        items: [{ id: "prj_1", status: "active", member_count: 0 }],
        next_page_token: "tok_2",
      } as never)
      .mockRejectedValueOnce(err);

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    await expect(client.fetchQuery(tenantHasActiveProjectWithMemberQuery("acme"))).rejects.toBe(
      err,
    );
  });
});
