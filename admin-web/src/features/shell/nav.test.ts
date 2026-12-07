import { describe, expect, it } from "vite-plus/test";

import {
  isNavActive,
  isNavItemActive,
  navLeaves,
  sectionTabs,
  TENANT_NAV,
  tenantSection,
  visibleNav,
} from "~/features/shell/nav";

describe("tenantSection", () => {
  it.each([
    ["/t/acme", "/t/$tenantSlug"],
    ["/t/acme/", "/t/$tenantSlug"],
    ["/t/acme/service-accounts", "/t/$tenantSlug/service-accounts"],
    ["/t/acme/projects", "/t/$tenantSlug/projects"],
    ["/t/acme/projects/prj_1", "/t/$tenantSlug/projects"],
    ["/t/acme/config/quotas", "/t/$tenantSlug/config/quotas"],
    ["/t/acme/config/custom-images/cim_1", "/t/$tenantSlug/config/custom-images"],
    ["/t/acme/nodes", "/t/$tenantSlug/nodes"],
    ["/t/acme/config/route-groups/rg_1", "/t/$tenantSlug/config/route-groups"],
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

describe("merged navigation entries", () => {
  const modelGatewayOnly = (action: string | undefined) => action === "model_gateway.manage";
  const configOnly = (action: string | undefined) => action === "config.view";

  it("shows one entry per section linking to the first permitted child", () => {
    const items = visibleNav(TENANT_NAV, () => true).flatMap((g) => g.items);
    expect(items.map((i) => i.key)).toContain("machines");
    expect(items.map((i) => i.key)).not.toContain("nodes");
    const models = items.find((i) => i.key === "models");
    expect(models?.to).toBe("/t/$tenantSlug/config/model-gateway");
    expect(models?.children?.map((c) => c.key)).toEqual([
      "modelGateway",
      "routeGroups",
      "modelGatewayPolicies",
      "modelGatewayPlugins",
      "modelVirtualKeys",
      "modelProviders",
    ]);

    const limited = visibleNav(TENANT_NAV, modelGatewayOnly).flatMap((g) => g.items);
    expect(limited.map((i) => i.key)).toEqual(["models"]);
    expect(limited[0]?.to).toBe("/t/$tenantSlug/config/model-gateway");
    expect(limited[0]?.children?.map((c) => c.key)).not.toContain("modelProviders");

    const legacyOnly = visibleNav(TENANT_NAV, configOnly).flatMap((g) => g.items);
    expect(legacyOnly.find((i) => i.key === "models")?.to).toBe(
      "/t/$tenantSlug/config/model-providers",
    );
  });

  it("hides a merged entry when no child is permitted", () => {
    const items = visibleNav(TENANT_NAV, (a) => a === "usage.view").flatMap((g) => g.items);
    expect(items.map((i) => i.key)).toEqual(["usage"]);
  });

  it("keeps every child page reachable from the command palette", () => {
    const keys = navLeaves(TENANT_NAV).map((i) => i.key);
    expect(keys).toEqual(expect.arrayContaining(["targets", "nodes", "routeGroups"]));
    expect(keys).not.toContain("machines");
  });

  it("highlights the merged entry on any child page, including details", () => {
    const machines = TENANT_NAV.flatMap((g) => g.items).find((i) => i.key === "machines")!;
    expect(isNavItemActive(machines, { tenantSlug: "acme" }, "/t/acme/nodes")).toBe(true);
    expect(isNavItemActive(machines, { tenantSlug: "acme" }, "/t/acme/targets/tgt_1")).toBe(true);
    expect(isNavItemActive(machines, { tenantSlug: "acme" }, "/t/acme/instances")).toBe(false);
  });

  it("shows section tabs on child list pages only", () => {
    const nav = visibleNav(TENANT_NAV, () => true);
    const params = { tenantSlug: "acme" };
    expect(sectionTabs(nav, params, "/t/acme/nodes").map((t) => t.key)).toEqual([
      "targets",
      "nodes",
    ]);
    expect(sectionTabs(nav, params, "/t/acme/targets/tgt_1")).toEqual([]);
    expect(sectionTabs(nav, params, "/t/acme/quotas")).toEqual([]);
    expect(
      sectionTabs(visibleNav(TENANT_NAV, modelGatewayOnly), params, "/t/acme/config/route-groups"),
    ).toHaveLength(4);
  });
});
