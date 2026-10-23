import { describe, expect, it } from "vite-plus/test";

import { isNavActive, TENANT_NAV, tenantSection } from "~/features/shell/nav";

describe("tenantSection", () => {
  it.each([
    ["/t/acme", "/t/$tenantSlug"],
    ["/t/acme/", "/t/$tenantSlug"],
    ["/t/acme/service-accounts", "/t/$tenantSlug/service-accounts"],
    ["/t/acme/projects", "/t/$tenantSlug/projects"],
    ["/t/acme/projects/prj_1", "/t/$tenantSlug/projects"],
    ["/t/acme/config/quotas", "/t/$tenantSlug/config/quotas"],
    ["/t/acme/config/custom-images/cim_1", "/t/$tenantSlug/config/custom-images"],
    ["/t/acme/unknown", "/t/$tenantSlug"],
    ["/platform/tenants", "/t/$tenantSlug"],
  ])("%s", (path, want) => {
    expect(tenantSection(path)).toBe(want);
  });
});

describe("isNavActive", () => {
  it.each([
    ["/t/$tenantSlug", "/t/acme", true],
    ["/t/$tenantSlug", "/t/acme/projects", false],
    ["/t/$tenantSlug/projects", "/t/acme/projects/prj_1", true],
    ["/t/$tenantSlug/projects", "/t/acme/projectsx", false],
    ["/platform", "/platform/tenants", false],
    ["/platform/tenants", "/platform/tenants", true],
  ])("%s at %s", (to, pathname, want) => {
    expect(isNavActive(to, { tenantSlug: "acme" }, pathname)).toBe(want);
  });
});

describe("service account navigation", () => {
  it("places service accounts beside users with tenant admin permission", () => {
    const group = TENANT_NAV.find((entry) => entry.items.some((item) => item.key === "users"));
    expect(group?.items.find((item) => item.key === "serviceAccounts")).toMatchObject({
      to: "/t/$tenantSlug/service-accounts",
      action: "service_accounts.view",
    });
  });
});
