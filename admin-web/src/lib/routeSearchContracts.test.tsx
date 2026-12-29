import { QueryClient } from "@tanstack/react-query";
import { createRouter } from "@tanstack/react-router";
import { describe, expect, it } from "vite-plus/test";

import { routeTree } from "~/routeTree.gen";

type AnyValidateSearch =
  | ((input: Record<string, unknown>) => Record<string, unknown>)
  | { parse: (input: unknown) => Record<string, unknown> };

type RouteContract = {
  validInput: Record<string, unknown>;
  expectedValid: Record<string, unknown>;
  expectedEmpty: Record<string, unknown>;
  acceptsNonObject?: boolean;
};

const routeSources = import.meta.glob<string>(
  ["../routes/**/*.tsx", "../features/*/search.ts", "!../**/*.test.{ts,tsx}"],
  { query: "?raw", import: "default", eager: true },
);

const ROUTE_SEARCH_CONTRACTS: Record<string, RouteContract> = {
  "/change-password": {
    validInput: { redirect: "/t/acme" },
    expectedValid: { redirect: "/t/acme" },
    expectedEmpty: { redirect: undefined },
  },
  "/login": {
    validInput: {
      redirect: "/t/acme/usage",
      sso_error: "expired",
      sso_tenant: "acme",
      return_to: "/t/acme",
    },
    expectedValid: {
      redirect: "/t/acme/usage",
      sso_error: "expired",
      sso_tenant: "acme",
      return_to: "/t/acme",
    },
    expectedEmpty: {
      redirect: undefined,
      sso_error: undefined,
      sso_tenant: undefined,
      return_to: undefined,
    },
  },
  "/native-login": {
    validInput: {
      code_challenge: "abc123",
      code_challenge_method: "S256",
      redirect_uri: "opengent://callback",
      state: "st_1",
    },
    expectedValid: {
      code_challenge: "abc123",
      code_challenge_method: "S256",
      redirect_uri: "opengent://callback",
      state: "st_1",
    },
    expectedEmpty: {
      code_challenge: "",
      code_challenge_method: "S256",
      redirect_uri: "",
      state: undefined,
    },
  },
  "/no-access": {
    validInput: { tenant: "acme" },
    expectedValid: { tenant: "acme" },
    expectedEmpty: { tenant: undefined },
  },
  "/break-glass/$grantId": {
    validInput: { tenant: "acme" },
    expectedValid: { tenant: "acme" },
    expectedEmpty: { tenant: "" },
    acceptsNonObject: false,
  },
  "/_app/account/llm-usage": {
    validInput: {
      tenant: "acme",
      from: "2026-01-01",
      to: "2026-01-31",
      granularity: "hour",
      model: "gpt-5",
      virtual_key: "vk_1",
      status: "succeeded",
      error_class: "upstream_http",
      retried: true,
      cursor: "c_1",
    },
    expectedValid: {
      tenant: "acme",
      from: "2026-01-01",
      to: "2026-01-31",
      granularity: "hour",
      model: "gpt-5",
      virtual_key: "vk_1",
      status: "succeeded",
      error_class: "upstream_http",
      retried: true,
      cursor: "c_1",
    },
    expectedEmpty: {
      tenant: undefined,
      from: undefined,
      to: undefined,
      granularity: undefined,
      model: undefined,
      virtual_key: undefined,
      status: undefined,
      error_class: undefined,
      retried: undefined,
      cursor: undefined,
    },
  },
  "/_app/account/model-keys": {
    validInput: { tenant: "acme", cursor: "c_1" },
    expectedValid: { tenant: "acme", cursor: "c_1" },
    expectedEmpty: { tenant: undefined, cursor: undefined },
  },
  "/_app/platform/": {
    validInput: { days: "30" },
    expectedValid: { days: 30 },
    expectedEmpty: { days: 7 },
  },
  "/_app/platform/agents": {
    validInput: { agent: "claude", status: "published", channel: "beta" },
    expectedValid: { agent: "claude", status: "published", channel: "beta" },
    expectedEmpty: { agent: undefined, status: undefined, channel: undefined },
  },
  "/_app/platform/audit": {
    validInput: {
      range: "30d",
      tenant: "acme",
      actor: "usr_1",
      action: "tenant.update",
      resource_type: "tenant",
      result: "failure",
      cursor: "c_2",
    },
    expectedValid: {
      range: "30d",
      tenant: "acme",
      actor: "usr_1",
      action: "tenant.update",
      resource_type: "tenant",
      result: "failure",
      cursor: "c_2",
    },
    expectedEmpty: {
      range: "7d",
      tenant: undefined,
      actor: undefined,
      action: undefined,
      resource_type: undefined,
      result: undefined,
      cursor: undefined,
    },
  },
  "/_app/platform/image-build": {
    validInput: {
      tab: "queue",
      status: "building",
      tenant: "acme",
      builder: "bld_1",
      cursor: "c_1",
    },
    expectedValid: {
      tab: "queue",
      status: "building",
      tenant: "acme",
      builder: "bld_1",
      cursor: "c_1",
    },
    expectedEmpty: {
      tab: "settings",
      status: undefined,
      tenant: undefined,
      builder: undefined,
      cursor: undefined,
    },
  },
  "/_app/platform/pool/": {
    validInput: {
      q: "gpu",
      type: "sandbox",
      status: "ready",
      role: "builder",
      grantTarget: "tgt_1",
    },
    expectedValid: {
      q: "gpu",
      type: "sandbox",
      status: "ready",
      role: "builder",
      grantTarget: "tgt_1",
    },
    expectedEmpty: {
      q: undefined,
      type: undefined,
      status: undefined,
      role: undefined,
      grantTarget: undefined,
    },
  },
  "/_app/platform/pool/$targetId": {
    validInput: { tab: "grants" },
    expectedValid: { tab: "grants" },
    expectedEmpty: { tab: "nodes" },
  },
  "/_app/platform/projects": {
    validInput: { q: "web", tenant: "acme", status: "archived", cursor: "c_1" },
    expectedValid: { q: "web", tenant: "acme", status: "archived", cursor: "c_1" },
    expectedEmpty: { q: undefined, tenant: undefined, status: undefined, cursor: undefined },
  },
  "/_app/platform/runtimes": {
    validInput: { tab: "rollouts", status: "published" },
    expectedValid: { tab: "rollouts", status: "published" },
    expectedEmpty: { tab: "versions", status: undefined },
  },
  "/_app/platform/settings": {
    validInput: { tab: "security" },
    expectedValid: { tab: "security" },
    expectedEmpty: { tab: "general" },
  },
  "/_app/platform/signup-requests": {
    validInput: { status: "approved", cursor: "c_1" },
    expectedValid: { status: "approved", cursor: "c_1" },
    expectedEmpty: { status: "pending_approval", cursor: undefined },
  },
  "/_app/platform/tenants": {
    validInput: { q: "acme", status: "suspended", plan: "pro", cursor: "c_1" },
    expectedValid: { q: "acme", status: "suspended", plan: "pro", cursor: "c_1" },
    expectedEmpty: { q: undefined, status: undefined, plan: undefined, cursor: undefined },
  },
  "/_app/platform/users": {
    validInput: { q: "alice", status: "disabled", role: "super_admin", cursor: "c_1" },
    expectedValid: { q: "alice", status: "disabled", role: "super_admin", cursor: "c_1" },
    expectedEmpty: { q: undefined, status: undefined, role: undefined, cursor: undefined },
  },
  "/_app/t/$tenantSlug/": {
    validInput: { days: 30 },
    expectedValid: { days: 30 },
    expectedEmpty: { days: 7 },
  },
  "/_app/t/$tenantSlug/agents": {
    validInput: { tab: "requests" },
    expectedValid: { tab: "requests" },
    expectedEmpty: { tab: "policy" },
  },
  "/_app/t/$tenantSlug/audit": {
    validInput: {
      tab: "mcp_proxy",
      range: "24h",
      actor: "usr_1",
      action: "skill.create",
      resource_type: "skill",
      result: "success",
      cursor: "c_1",
      mcp_status: "denied",
      mcp_server_id: "mcp_1",
      mcp_cursor: "mc_1",
    },
    expectedValid: {
      tab: "mcp_proxy",
      range: "24h",
      actor: "usr_1",
      action: "skill.create",
      resource_type: "skill",
      result: "success",
      cursor: "c_1",
      mcp_status: "denied",
      mcp_server_id: "mcp_1",
      mcp_cursor: "mc_1",
    },
    expectedEmpty: {
      tab: undefined,
      range: "7d",
      actor: undefined,
      action: undefined,
      resource_type: undefined,
      result: undefined,
      cursor: undefined,
      mcp_status: undefined,
      mcp_server_id: undefined,
      mcp_cursor: undefined,
    },
  },
  "/_app/t/$tenantSlug/capabilities": {
    validInput: { tab: "mcp", oauth: "ok" },
    expectedValid: { tab: "mcp", oauth: "ok" },
    expectedEmpty: { tab: "skills", oauth: undefined },
  },
  "/_app/t/$tenantSlug/config/custom-images/": {
    validInput: {
      tab: "policy",
      catalog: "presets",
      view: "table",
      project: " prj_1 ",
      scope: "tenant",
      status: "active",
      q: " node ",
      approval: "pending",
    },
    expectedValid: {
      tab: "policy",
      catalog: "presets",
      view: "table",
      project: "prj_1",
      scope: "tenant",
      status: "active",
      q: "node",
      approval: "pending",
    },
    expectedEmpty: {
      tab: "images",
      catalog: "all",
      view: "cards",
      project: undefined,
      scope: undefined,
      status: undefined,
      q: undefined,
      approval: undefined,
    },
  },
  "/_app/t/$tenantSlug/config/custom-images/$imageId": {
    validInput: { tab: "builds" },
    expectedValid: { tab: "builds" },
    expectedEmpty: { tab: "spec" },
  },
  "/_app/t/$tenantSlug/config/custom-images/builds/$buildId": {
    validInput: {
      tab: "scan",
      severity: "HIGH",
      layer: "added",
      fixable: true,
      q: " openssl ",
      sort: "package",
    },
    expectedValid: {
      tab: "scan",
      severity: "HIGH",
      layer: "added",
      fixable: true,
      q: "openssl",
      sort: "package",
    },
    expectedEmpty: {
      tab: "overview",
      severity: undefined,
      layer: undefined,
      fixable: undefined,
      q: undefined,
      sort: undefined,
    },
  },
  "/_app/t/$tenantSlug/config/custom-images/new": {
    validInput: { project: " prj_1 ", preset: " python ", from: " img_1 " },
    expectedValid: { project: "prj_1", preset: "python", from: "img_1" },
    expectedEmpty: { project: undefined, preset: undefined, from: undefined },
  },
  "/_app/t/$tenantSlug/config/egress": {
    validInput: {
      tab: "requests",
      status: "approved",
      instance: "ins_1",
      host: "api.example.com",
      since: "2026-01-01",
      until: "2026-01-02",
      cursor: "c_1",
    },
    expectedValid: {
      tab: "requests",
      status: "approved",
      instance: "ins_1",
      host: "api.example.com",
      since: "2026-01-01",
      until: "2026-01-02",
      cursor: "c_1",
    },
    expectedEmpty: {
      tab: "rules",
      status: "pending",
      instance: undefined,
      host: undefined,
      since: undefined,
      until: undefined,
      cursor: undefined,
    },
  },
  "/_app/t/$tenantSlug/config/model-gateway/": {
    validInput: { cursor: "c_1", q: "openai", drawer: "settings" },
    expectedValid: { cursor: "c_1", q: "openai", drawer: "settings" },
    expectedEmpty: { cursor: undefined, q: undefined, drawer: undefined },
  },
  "/_app/t/$tenantSlug/config/model-gateway/$providerId": {
    validInput: { tab: "models" },
    expectedValid: { tab: "models" },
    expectedEmpty: { tab: undefined },
  },
  "/_app/t/$tenantSlug/config/model-gateway-policies": {
    validInput: { tab: "pii", cursor: "c_1" },
    expectedValid: { tab: "pii", cursor: "c_1" },
    expectedEmpty: { tab: "rules", cursor: undefined },
  },
  "/_app/t/$tenantSlug/config/model-providers": {
    validInput: { tab: "secrets" },
    expectedValid: { tab: "secrets" },
    expectedEmpty: { tab: "providers" },
  },
  "/_app/t/$tenantSlug/config/model-virtual-keys": {
    validInput: { project: "prj_1", user: "usr_1", cursor: "c_1" },
    expectedValid: { project: "prj_1", user: "usr_1", cursor: "c_1" },
    expectedEmpty: { project: undefined, user: undefined, cursor: undefined },
  },
  "/_app/t/$tenantSlug/config/route-groups/": {
    validInput: { view: "health", cursor: "c_1", q: "prod" },
    expectedValid: { view: "health", cursor: "c_1", q: "prod" },
    expectedEmpty: { view: "groups", cursor: undefined, q: undefined },
  },
  "/_app/t/$tenantSlug/config/route-groups/$routeGroupId": {
    validInput: { tab: "revisions" },
    expectedValid: { tab: "revisions" },
    expectedEmpty: { tab: "members" },
  },
  "/_app/t/$tenantSlug/eval/": {
    validInput: { project: "prj_1" },
    expectedValid: { project: "prj_1" },
    expectedEmpty: { project: undefined },
  },
  "/_app/t/$tenantSlug/eval/suites/$suiteId": {
    validInput: { tab: "fixtures" },
    expectedValid: { tab: "fixtures" },
    expectedEmpty: { tab: undefined },
  },
  "/_app/t/$tenantSlug/instances/": {
    validInput: {
      project: " prj_1 ",
      state: ["running", "failed"],
      owner: " usr_1 ",
      target: " tgt_1 ",
      target_id: " tgt_2 ",
      q: " dev ",
      cursor: " c_1 ",
      create: true,
      template: " tpl_1 ",
    },
    expectedValid: {
      project: "prj_1",
      state: ["running", "failed"],
      owner: "usr_1",
      target: "tgt_1",
      target_id: "tgt_2",
      q: "dev",
      cursor: "c_1",
      create: true,
      template: "tpl_1",
    },
    expectedEmpty: {
      project: undefined,
      state: undefined,
      owner: undefined,
      target: undefined,
      target_id: undefined,
      q: undefined,
      cursor: undefined,
      create: undefined,
      template: undefined,
    },
  },
  "/_app/t/$tenantSlug/operations/": {
    validInput: {
      status: "running",
      project: "prj_1",
      actor_type: "system",
      cursor: "c_1",
    },
    expectedValid: {
      status: "running",
      project: "prj_1",
      actor_type: "system",
      cursor: "c_1",
    },
    expectedEmpty: {
      status: undefined,
      project: undefined,
      actor_type: undefined,
      cursor: undefined,
    },
  },
  "/_app/t/$tenantSlug/projects/": {
    validInput: { q: "core", status: "active" },
    expectedValid: { q: "core", status: "active" },
    expectedEmpty: { q: "", status: "all" },
  },
  "/_app/t/$tenantSlug/projects/$projectId": {
    validInput: {
      tab: "machines",
      oauth: "error",
      project: "prj_1",
      state: "running",
      create: true,
    },
    expectedValid: {
      project: "prj_1",
      state: ["running"],
      owner: undefined,
      target: undefined,
      target_id: undefined,
      q: undefined,
      cursor: undefined,
      create: true,
      template: undefined,
      tab: "compute",
      oauth: "error",
    },
    expectedEmpty: {
      project: undefined,
      state: undefined,
      owner: undefined,
      target: undefined,
      target_id: undefined,
      q: undefined,
      cursor: undefined,
      create: undefined,
      template: undefined,
      tab: "overview",
      oauth: undefined,
    },
  },
  "/_app/t/$tenantSlug/service-accounts": {
    validInput: { account: "sa_1", q: "ci", status: "disabled" },
    expectedValid: { account: "sa_1", q: "ci", status: "disabled" },
    expectedEmpty: { account: undefined, q: undefined, status: undefined },
  },
  "/_app/t/$tenantSlug/settings": {
    validInput: { tab: "images" },
    expectedValid: { tab: "images" },
    expectedEmpty: { tab: "general" },
  },
  "/_app/t/$tenantSlug/targets/": {
    validInput: { q: "sandbox", type: "sandbox", driver: "k8s" },
    expectedValid: { q: "sandbox", type: "sandbox", driver: "k8s" },
    expectedEmpty: { q: undefined, type: undefined, driver: undefined },
  },
  "/_app/t/$tenantSlug/targets/$targetId": {
    validInput: { tab: "access" },
    expectedValid: { tab: "access" },
    expectedEmpty: { tab: "nodes" },
  },
  "/_app/t/$tenantSlug/usage": {
    validInput: {
      view: "llm",
      llm_group_by: "model",
      group_by: "custom_image",
      from: "2026-01-01",
      to: "2026-01-31",
      tz: "Asia/Shanghai",
      project_id: "prj_1",
      cursor: "c_1",
      llm_cursor: "lc_1",
      llm_view: "requests",
      llm_granularity: "hour",
      llm_user: "usr_1",
      llm_model: "gpt-5",
      llm_status: "denied",
      llm_provider: "prov_1",
      llm_route_group: "rg_1",
      llm_virtual_key: "vk_1",
      llm_error_class: "upstream_http",
      llm_retried: true,
      req_cursor: "rc_1",
      bc_provider: "prov_1",
      bc_cursor: "bc_1",
    },
    expectedValid: {
      view: "llm",
      llm_group_by: "model",
      group_by: "custom_image",
      from: "2026-01-01",
      to: "2026-01-31",
      tz: "Asia/Shanghai",
      project_id: "prj_1",
      cursor: "c_1",
      llm_cursor: "lc_1",
      llm_view: "requests",
      llm_granularity: "hour",
      llm_user: "usr_1",
      llm_model: "gpt-5",
      llm_status: "denied",
      llm_provider: "prov_1",
      llm_route_group: "rg_1",
      llm_virtual_key: "vk_1",
      llm_error_class: "upstream_http",
      llm_retried: true,
      req_cursor: "rc_1",
      bc_provider: "prov_1",
      bc_cursor: "bc_1",
    },
    expectedEmpty: {
      view: "resources",
      llm_group_by: "member",
      group_by: "project",
      from: undefined,
      to: undefined,
      tz: undefined,
      project_id: undefined,
      cursor: undefined,
      llm_cursor: undefined,
      llm_view: "report",
      llm_granularity: undefined,
      llm_user: undefined,
      llm_model: undefined,
      llm_status: undefined,
      llm_provider: undefined,
      llm_route_group: undefined,
      llm_virtual_key: undefined,
      llm_error_class: undefined,
      llm_retried: undefined,
      req_cursor: undefined,
      bc_provider: undefined,
      bc_cursor: undefined,
    },
  },
  "/_app/t/$tenantSlug/users": {
    validInput: { tab: "invitations", q: "bob", cursor: "c_1" },
    expectedValid: { tab: "invitations", q: "bob", cursor: "c_1" },
    expectedEmpty: { tab: "members", q: undefined, cursor: undefined },
  },
};

function runValidateSearch(validator: AnyValidateSearch, input: unknown): Record<string, unknown> {
  if (typeof validator === "function") {
    return validator(input as Record<string, unknown>);
  }
  return validator.parse(input);
}

describe("all-route validateSearch mechanical contracts", () => {
  const router = createRouter({
    routeTree,
    context: { queryClient: new QueryClient() },
  });
  const routesWithSearch = Object.entries(router.routesById)
    .filter(([, route]) => Boolean(route.options.validateSearch))
    .sort(([a], [b]) => a.localeCompare(b));

  it("ensures zero route files or feature search modules import zod", () => {
    const offending: string[] = [];
    for (const [file, source] of Object.entries(routeSources)) {
      if (/from\s+["']zod(?:\/[^"']*)?["']/.test(source)) {
        offending.push(file);
      }
    }
    expect(offending).toEqual([]);
  });

  it("covers 100% of routes defining validateSearch in routeTree", () => {
    const actualIds = routesWithSearch.map(([id]) => id);
    const contractIds = Object.keys(ROUTE_SEARCH_CONTRACTS).sort();
    expect(actualIds.length).toBeGreaterThanOrEqual(47);
    expect(actualIds).toEqual(contractIds);
  });

  it("validates valid, empty, adversarial, and prototype-pollution payloads safely across every route", () => {
    const protoKeys = ["__proto__", "constructor", "toString", "valueOf", "hasOwnProperty"];
    const invalidValues: unknown[] = [
      undefined,
      null,
      "",
      "   ",
      "__invalid_enum__",
      "2026-02-30",
      "toString",
      "constructor",
      "__proto__",
      "valueOf",
      "<script>alert(1)</script>",
      Number.NaN,
      Number.POSITIVE_INFINITY,
      -999,
      999999,
      1.5,
      true,
      false,
      ["a", 123],
      { nested: true },
    ];

    for (const [routeId, route] of routesWithSearch) {
      const validator = route.options.validateSearch as AnyValidateSearch;
      const contract = ROUTE_SEARCH_CONTRACTS[routeId]!;

      expect(runValidateSearch(validator, contract.validInput), `${routeId} valid`).toEqual(
        contract.expectedValid,
      );
      expect(runValidateSearch(validator, {}), `${routeId} empty`).toEqual(contract.expectedEmpty);

      if (contract.acceptsNonObject !== false) {
        for (const nonObj of [undefined, null, "raw", 123, true, ["x"]]) {
          expect(runValidateSearch(validator, nonObj), `${routeId} non-object`).toEqual(
            contract.expectedEmpty,
          );
        }
      }

      const polluted = JSON.parse(
        '{"__proto__":{"polluted":"yes"},"constructor":{"prototype":{"polluted":"yes"}},"toString":"evil","valueOf":"evil","hasOwnProperty":"evil"}',
      ) as Record<string, unknown>;
      const pollutedOut = runValidateSearch(validator, polluted);
      expect(pollutedOut, `${routeId} polluted`).toEqual(contract.expectedEmpty);
      for (const badKey of protoKeys) {
        expect(Object.prototype.hasOwnProperty.call(pollutedOut, badKey)).toBe(false);
      }
      expect(({} as Record<string, unknown>).polluted).toBeUndefined();

      const nullProtoInput = Object.assign(Object.create(null), contract.validInput);
      expect(runValidateSearch(validator, nullProtoInput), `${routeId} null-proto`).toEqual(
        contract.expectedValid,
      );

      const schemaKeys = Object.keys(contract.expectedEmpty);
      for (const badVal of invalidValues) {
        const hostile: Record<string, unknown> = {};
        for (const key of schemaKeys) {
          hostile[key] = badVal;
        }
        const out = runValidateSearch(validator, hostile);
        expect(Object.keys(out).sort(), `${routeId} keys stable`).toEqual([...schemaKeys].sort());
        for (const val of Object.values(out)) {
          expect(typeof val, `${routeId} never returns function`).not.toBe("function");
          if (typeof val === "number") {
            expect(Number.isNaN(val), `${routeId} never returns NaN`).toBe(false);
          }
        }
      }
    }
  });

  it("enforces special conditional contracts on targets and projects routes", () => {
    const targetsValidator = router.routesById["/_app/t/$tenantSlug/targets/"]!.options
      .validateSearch as AnyValidateSearch;
    expect(runValidateSearch(targetsValidator, { type: "docker", driver: "k8s" })).toEqual({
      q: undefined,
      type: "docker",
      driver: undefined,
    });
    expect(runValidateSearch(targetsValidator, { driver: "k8s" })).toEqual({
      q: undefined,
      type: undefined,
      driver: "k8s",
    });

    const projectValidator = router.routesById["/_app/t/$tenantSlug/projects/$projectId"]!.options
      .validateSearch as AnyValidateSearch;
    expect(runValidateSearch(projectValidator, { tab: "toString" }).tab).toBe("overview");
    expect(runValidateSearch(projectValidator, { tab: "constructor" }).tab).toBe("overview");
    expect(runValidateSearch(projectValidator, { tab: "__proto__" }).tab).toBe("overview");
    expect(runValidateSearch(projectValidator, { tab: "egress" }).tab).toBe("environment");
  });
});
