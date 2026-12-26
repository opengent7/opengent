import { describe, expect, it, vi } from "vite-plus/test";

import { createQueryClient } from "~/api/queryClient";
import { tenantKeys } from "~/features/tenants/api";
import { llmUsageKeys, usageKeys } from "~/features/usage/api";
import { createAppRouter, evictPreviousTenantCache } from "~/router";
import { extractTenantSlugFromPath } from "~/routes/_app";

describe("evictPreviousTenantCache", () => {
  it("removes both slug and id tenant query namespaces while keeping next tenant and platform caches", () => {
    const qc = createQueryClient();

    qc.setQueryData(tenantKeys.detail("acme"), { id: "tnt_acme", slug: "acme" });
    qc.setQueryData([...tenantKeys.all("acme"), "instances", "list", {}], { items: ["a"] });
    qc.setQueryData(
      usageKeys.report("tnt_acme", {
        from: "2026-10-01",
        to: "2026-10-22",
        tz: "UTC",
        group_by: "project",
      }),
      {
        items: ["u"],
      },
    );
    qc.setQueryData(
      llmUsageKeys.requests("tnt_acme", { from: "2026-10-01", to: "2026-10-22", tz: "UTC" }),
      { items: ["r"] },
    );

    qc.setQueryData(tenantKeys.detail("globex"), { id: "tnt_globex", slug: "globex" });
    qc.setQueryData(
      llmUsageKeys.requests("tnt_globex", { from: "2026-10-01", to: "2026-10-22", tz: "UTC" }),
      { items: ["g"] },
    );
    qc.setQueryData(["platform", "plans"], { items: [] });
    qc.setQueryData(["me"], { user: { id: "usr_1" } });

    const evicted = evictPreviousTenantCache(
      qc,
      { id: "tnt_acme", slug: "acme" },
      { id: "tnt_globex", slug: "globex" },
    );
    expect(evicted).toBe(true);

    expect(qc.getQueriesData({ queryKey: tenantKeys.all("acme") })).toEqual([]);
    expect(qc.getQueriesData({ queryKey: tenantKeys.all("tnt_acme") })).toEqual([]);

    expect(qc.getQueryData(tenantKeys.detail("globex"))).toEqual({
      id: "tnt_globex",
      slug: "globex",
    });
    expect(qc.getQueriesData({ queryKey: tenantKeys.all("tnt_globex") })).toHaveLength(1);
    expect(qc.getQueryData(["platform", "plans"])).toEqual({ items: [] });
    expect(qc.getQueryData(["me"])).toEqual({ user: { id: "usr_1" } });
  });

  it("is a no-op when staying within the same tenant or when there is no previous tenant", () => {
    const qc = createQueryClient();
    qc.setQueryData(tenantKeys.detail("acme"), { id: "tnt_acme", slug: "acme" });

    expect(evictPreviousTenantCache(qc, null, { id: "tnt_acme", slug: "acme" })).toBe(false);
    expect(
      evictPreviousTenantCache(
        qc,
        { id: "tnt_acme", slug: "acme" },
        { id: "tnt_acme", slug: "acme" },
      ),
    ).toBe(false);
    expect(qc.getQueryData(tenantKeys.detail("acme"))).toEqual({ id: "tnt_acme", slug: "acme" });
  });
});

describe("createAppRouter", () => {
  it("disables TanStack Router scrollRestoration to avoid document capture scroll DOM leaks", () => {
    const docAddSpy = vi.spyOn(document, "addEventListener");
    const qc = createQueryClient();
    const router = createAppRouter(qc);

    expect(router.options.scrollRestoration).toBe(false);
    expect(docAddSpy).not.toHaveBeenCalledWith("scroll", expect.anything(), expect.anything());
    docAddSpy.mockRestore();
  });
});

describe("extractTenantSlugFromPath", () => {
  it.each([
    ["/t/acme", "acme"],
    ["/t/acme/", "acme"],
    ["/t/acme/instances", "acme"],
    ["/t/my%20org/settings", "my org"],
    ["/t/%E0%A4%A/settings", "%E0%A4%A"],
    ["/platform", undefined],
    ["/account/sessions", undefined],
    ["/", undefined],
  ])("extractTenantSlugFromPath(%s) -> %s", (pathname, expected) => {
    expect(extractTenantSlugFromPath(pathname)).toBe(expected);
  });
});
