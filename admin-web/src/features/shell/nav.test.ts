import { describe, expect, it } from "vite-plus/test";

import {
  isNavActive,
  isNavItemActive,
  navLeaves,
  PLATFORM_COMMAND_ALIASES,
  PLATFORM_NAV,
  sectionTabs,
  TENANT_COMMAND_ALIASES,
  TENANT_NAV,
  tenantSection,
  visibleCommandAliases,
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
  it("groups service accounts alongside users under the access section with tenant admin permission", () => {
    const access = TENANT_NAV.flatMap((g) => g.items).find((item) => item.key === "access");
    expect(access?.children?.map((c) => c.key)).toEqual(["users", "serviceAccounts"]);
    expect(access?.children?.find((item) => item.key === "serviceAccounts")).toMatchObject({
      to: "/t/$tenantSlug/service-accounts",
      action: "service_accounts.view",
    });
  });
});

describe("merged navigation entries", () => {
  const modelGatewayOnly = (action: string | undefined) => action === "model_gateway.manage";
  const configOnly = (action: string | undefined) => action === "config.view";
  const auditorOnly = (action: string | undefined) => action === "model_gateway_policy.read";

  it("shows one entry per section linking to the first permitted child", () => {
    const items = visibleNav(TENANT_NAV, () => true).flatMap((g) => g.items);
    expect(items.map((i) => i.key)).toContain("machines");
    expect(items.map((i) => i.key)).toContain("secrets");
    expect(items.map((i) => i.key)).not.toContain("nodes");
    const models = items.find((i) => i.key === "models");
    expect(models?.to).toBe("/t/$tenantSlug/config/model-gateway");
    expect(models?.children?.map((c) => c.key)).toEqual([
      "modelGateway",
      "routeGroups",
      "modelGatewayPolicies",
      "modelVirtualKeys",
    ]);

    const legacyGatewayOff = visibleNav(TENANT_NAV, () => true, { gatewayEnabled: false }).flatMap(
      (g) => g.items,
    );
    expect(legacyGatewayOff.find((i) => i.key === "models")?.children?.map((c) => c.key)).toContain(
      "modelProviders",
    );

    const limited = visibleNav(TENANT_NAV, modelGatewayOnly).flatMap((g) => g.items);
    expect(limited.map((i) => i.key)).toEqual(["models"]);
    expect(limited[0]?.to).toBe("/t/$tenantSlug/config/model-gateway");
    expect(limited[0]?.children?.map((c) => c.key)).not.toContain("modelProviders");

    const legacyOnly = visibleNav(TENANT_NAV, configOnly).flatMap((g) => g.items);
    expect(legacyOnly.find((i) => i.key === "models")?.to).toBe(
      "/t/$tenantSlug/config/model-providers",
    );

    const auditorNav = visibleNav(TENANT_NAV, auditorOnly).flatMap((g) => g.items);
    expect(auditorNav.find((i) => i.key === "models")?.to).toBe(
      "/t/$tenantSlug/config/model-gateway-policies",
    );
  });

  it("hides a merged entry when no child is permitted", () => {
    const items = visibleNav(TENANT_NAV, (a) => a === "usage.view").flatMap((g) => g.items);
    expect(items.map((i) => i.key)).toEqual(["consumption"]);
    expect(items[0]?.to).toBe("/t/$tenantSlug/usage");
    expect(items[0]?.children?.map((c) => c.key)).toEqual(["usage"]);
  });

  it("keeps every child page reachable from the command palette", () => {
    const keys = navLeaves(TENANT_NAV).map((i) => i.key);
    expect(keys).toEqual(
      expect.arrayContaining([
        "targets",
        "nodes",
        "customImages",
        "instanceClasses",
        "lifecycle",
        "users",
        "serviceAccounts",
        "usage",
        "quotas",
        "routeGroups",
        "secrets",
      ]),
    );
    expect(keys).not.toContain("machines");
    expect(keys).not.toContain("instanceTemplates");

    const platformKeys = navLeaves(PLATFORM_NAV).map((i) => i.key);
    expect(platformKeys).toEqual(
      expect.arrayContaining([
        "tenants",
        "signupRequests",
        "allProjects",
        "allUsers",
        "plans",
        "pool",
      ]),
    );
    expect(platformKeys).not.toContain("tenantManagement");

    // Merged sub-views remain searchable via command aliases with permission guards.
    expect(visibleCommandAliases(TENANT_COMMAND_ALIASES, () => true).map((a) => a.key)).toEqual(
      expect.arrayContaining([
        "modelGatewayHealth",
        "modelGatewayPii",
        "modelGatewayPlugins",
        "modelGatewayMagpiePlugins",
        "modelGatewaySettings",
        "agentProviderRequests",
        "egressRequests",
        "egressBlocks",
        "capabilitiesMcp",
        "settingsSso",
        "settingsIntegrations",
        "userInvitations",
        "llmUsage",
      ]),
    );
    expect(
      visibleCommandAliases(TENANT_COMMAND_ALIASES, () => true, { gatewayEnabled: false }).map(
        (a) => a.key,
      ),
    ).not.toContain("modelGatewayHealth");
    expect(visibleCommandAliases(TENANT_COMMAND_ALIASES, auditorOnly)).toEqual([]);
    expect(PLATFORM_COMMAND_ALIASES.map((a) => a.key)).toEqual(
      expect.arrayContaining([
        "platformModelGatewayPlugins",
        "platformSettingsSecurity",
        "platformSettingsSandbox",
        "platformSettingsDesktop",
        "platformRuntimeRollouts",
        "platformRuntimePolicy",
        "platformImageBuildQueue",
      ]),
    );
  });

  it("highlights the merged entry on any child page, including details", () => {
    const machines = TENANT_NAV.flatMap((g) => g.items).find((i) => i.key === "machines")!;
    expect(isNavItemActive(machines, { tenantSlug: "acme" }, "/t/acme/nodes")).toBe(true);
    expect(isNavItemActive(machines, { tenantSlug: "acme" }, "/t/acme/targets/tgt_1")).toBe(true);
    expect(isNavItemActive(machines, { tenantSlug: "acme" }, "/t/acme/instances")).toBe(false);
    expect(
      isNavActive("/t/$tenantSlug/instances", { tenantSlug: "acme" }, "/t/acme/operations/op_1"),
    ).toBe(true);
    expect(tenantSection("/t/acme/operations/op_1")).toBe("/t/$tenantSlug/instances");

    const models = TENANT_NAV.flatMap((g) => g.items).find((i) => i.key === "models")!;
    expect(
      isNavItemActive(models, { tenantSlug: "acme" }, "/t/acme/config/model-gateway-policies"),
    ).toBe(true);
    expect(
      isNavItemActive(models, { tenantSlug: "acme" }, "/t/acme/config/route-groups/rg_1"),
    ).toBe(true);
  });

  it("shows section tabs on child list and detail pages", () => {
    const nav = visibleNav(TENANT_NAV, () => true);
    const params = { tenantSlug: "acme" };
    expect(sectionTabs(nav, params, "/t/acme/nodes").map((t) => t.key)).toEqual([
      "targets",
      "nodes",
    ]);
    expect(sectionTabs(nav, params, "/t/acme/targets/tgt_1").map((t) => t.key)).toEqual([
      "targets",
      "nodes",
    ]);
    expect(sectionTabs(nav, params, "/t/acme/config/custom-images").map((t) => t.key)).toEqual([
      "customImages",
      "instanceClasses",
      "lifecycle",
    ]);
    expect(
      sectionTabs(nav, params, "/t/acme/config/custom-images/cim_1").map((t) => t.key),
    ).toEqual(["customImages", "instanceClasses", "lifecycle"]);
    expect(sectionTabs(nav, params, "/t/acme/users").map((t) => t.key)).toEqual([
      "users",
      "serviceAccounts",
    ]);
    expect(sectionTabs(nav, params, "/t/acme/usage").map((t) => t.key)).toEqual([
      "usage",
      "quotas",
    ]);
    expect(sectionTabs(nav, params, "/t/acme/projects/prj_1")).toEqual([]);
    expect(sectionTabs(PLATFORM_NAV, {}, "/platform/tenants").map((t) => t.key)).toEqual([
      "tenants",
      "signupRequests",
    ]);
    expect(sectionTabs(PLATFORM_NAV, {}, "/platform/projects").map((t) => t.key)).toEqual([
      "allProjects",
      "allUsers",
    ]);
    expect(sectionTabs(PLATFORM_NAV, {}, "/platform/plans").map((t) => t.key)).toEqual([
      "plans",
      "pool",
    ]);
    expect(sectionTabs(PLATFORM_NAV, {}, "/platform/pool/tgt_1").map((t) => t.key)).toEqual([
      "plans",
      "pool",
    ]);
    expect(
      sectionTabs(visibleNav(TENANT_NAV, modelGatewayOnly), params, "/t/acme/config/route-groups"),
    ).toHaveLength(3);
    expect(sectionTabs(nav, params, "/t/acme/config/route-groups/rg_1").map((t) => t.key)).toEqual([
      "modelGateway",
      "routeGroups",
      "modelGatewayPolicies",
      "modelVirtualKeys",
    ]);
    expect(
      sectionTabs(nav, params, "/t/acme/config/model-gateway-policies").map((t) => t.key),
    ).toEqual(["modelGateway", "routeGroups", "modelGatewayPolicies", "modelVirtualKeys"]);
  });
});
