import { describe, expect, it } from "vite-plus/test";

import { isNavActive, tenantSection } from "~/features/shell/nav";

describe("tenantSection", () => {
  it.each([
    ["/t/acme", "/t/$tenantSlug"],
    ["/t/acme/", "/t/$tenantSlug"],
    ["/t/acme/projects", "/t/$tenantSlug/projects"],
    ["/t/acme/projects/prj_1", "/t/$tenantSlug/projects"],
    ["/t/acme/config/quotas", "/t/$tenantSlug/config/quotas"],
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
