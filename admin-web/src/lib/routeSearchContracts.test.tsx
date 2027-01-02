import { QueryClient } from "@tanstack/react-query";
import { createRouter } from "@tanstack/react-router";
import { describe, expect, it } from "vite-plus/test";

import { AGENT_TABS } from "~/features/agents/search";
import { RANGES } from "~/features/audit/range";
import { CAPABILITY_TABS } from "~/features/capabilities/search";
import { EGRESS_TABS } from "~/features/config/search";
import {
  FINDING_SORTS,
  IMAGE_SCOPES,
  IMAGE_STATUSES,
  SEVERITIES,
} from "~/features/custom-images/constants";
import {
  CUSTOM_IMAGE_LIST_TABS,
  IMAGE_TABS,
  TEMPLATE_CATALOG_FILTERS,
  TEMPLATE_VIEW_MODES,
} from "~/features/custom-images/search";
import { POOL_TARGET_TABS, TARGET_TABS } from "~/features/machines/search";
import {
  POLICIES_TABS,
  PROVIDER_TABS,
  ROUTE_GROUP_TABS,
  ROUTE_GROUPS_VIEWS,
} from "~/features/model-gateway/search";
import { OPERATION_ACTOR_TYPES, OPERATION_STATUSES } from "~/features/operations/search";
import { BUILD_STATUS_FILTERS } from "~/features/platform/imageBuild";
import { IMAGE_BUILD_TABS, RUNTIME_TABS, SYSTEM_SETTINGS_TABS } from "~/features/platform/search";
import { readRawSources } from "~/test/rawSources";
import { signupStatuses } from "~/features/platform/verification";
import { PROJECT_TABS } from "~/features/projects/search";
import { LEGACY_SETTINGS_TABS } from "~/features/settings/search";
import {
  GROUP_BY,
  LLM_ERROR_CLASSES,
  LLM_GRANULARITIES,
  LLM_GROUP_BY,
  LLM_REQUEST_STATUSES,
  LLM_VIEWS,
  USAGE_VIEWS,
} from "~/features/usage/search";
import { routeTree } from "~/routeTree.gen";

type AnyValidateSearch =
  | ((input: Record<string, unknown>) => Record<string, unknown>)
  | { parse: (input: unknown) => Record<string, unknown> };

type FieldSpec =
  | { readonly kind: "enum"; readonly allowed: readonly string[]; readonly fallback?: string }
  | { readonly kind: "numberEnum"; readonly allowed: readonly number[]; readonly fallback: number }
  | { readonly kind: "literal"; readonly value: string }
  | { readonly kind: "boolean" }
  | { readonly kind: "optionalString" }
  | { readonly kind: "requiredString"; readonly fallback: string }
  | { readonly kind: "trimmedString" }
  | { readonly kind: "stringArray" }
  | { readonly kind: "timeZone" };

type RouteContract = {
  validInput: Record<string, unknown>;
  expectedValid: Record<string, unknown>;
  expectedEmpty: Record<string, unknown>;
  fields: Record<string, FieldSpec>;
  acceptsNonObject?: boolean;
};

const OPT_STR: FieldSpec = { kind: "optionalString" };
const TRIM_STR: FieldSpec = { kind: "trimmedString" };
const BOOL: FieldSpec = { kind: "boolean" };
const STR_ARR: FieldSpec = { kind: "stringArray" };
const TZ: FieldSpec = { kind: "timeZone" };
const TREND_DAYS_SPEC: FieldSpec = { kind: "numberEnum", allowed: [7, 30], fallback: 7 };
const AUDIT_RESULTS = ["success", "failure"] as const;
const OAUTH_RESULTS = ["ok", "error"] as const;
const INSTANCE_FIELDS: Record<string, FieldSpec> = {
  project: TRIM_STR,
  state: STR_ARR,
  owner: TRIM_STR,
  target: TRIM_STR,
  target_id: TRIM_STR,
  q: TRIM_STR,
  cursor: TRIM_STR,
  create: BOOL,
  template: TRIM_STR,
};

const routeSources = {
  ...readRawSources(import.meta.url, {
    dir: "../routes",
    extensions: [".tsx"],
    exclude: (rel) => /\.test\.tsx?$/.test(rel),
  }),
  ...readRawSources(import.meta.url, {
    dir: "../features",
    extensions: [".ts"],
    exclude: (rel) => !/^\.\.\/features\/[^/]+\/search\.ts$/.test(rel),
  }),
};

const ROUTE_SEARCH_CONTRACTS: Record<string, RouteContract> = {
  "/change-password": {
    validInput: { redirect: "/t/acme" },
    expectedValid: { redirect: "/t/acme" },
    expectedEmpty: { redirect: undefined },
    fields: { redirect: OPT_STR },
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
    fields: {
      redirect: OPT_STR,
      sso_error: OPT_STR,
      sso_tenant: OPT_STR,
      return_to: OPT_STR,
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
    fields: {
      code_challenge: { kind: "requiredString", fallback: "" },
      code_challenge_method: { kind: "literal", value: "S256" },
      redirect_uri: { kind: "requiredString", fallback: "" },
      state: OPT_STR,
    },
  },
  "/no-access": {
    validInput: { tenant: "acme" },
    expectedValid: { tenant: "acme" },
    expectedEmpty: { tenant: undefined },
    fields: { tenant: OPT_STR },
  },
  "/break-glass/$grantId": {
    validInput: { tenant: "acme" },
    expectedValid: { tenant: "acme" },
    expectedEmpty: { tenant: "" },
    fields: { tenant: { kind: "requiredString", fallback: "" } },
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
    fields: {
      tenant: OPT_STR,
      from: OPT_STR,
      to: OPT_STR,
      granularity: { kind: "enum", allowed: LLM_GRANULARITIES },
      model: OPT_STR,
      virtual_key: OPT_STR,
      status: { kind: "enum", allowed: LLM_REQUEST_STATUSES },
      error_class: { kind: "enum", allowed: LLM_ERROR_CLASSES },
      retried: BOOL,
      cursor: OPT_STR,
    },
  },
  "/_app/account/model-keys": {
    validInput: { tenant: "acme", cursor: "c_1" },
    expectedValid: { tenant: "acme", cursor: "c_1" },
    expectedEmpty: { tenant: undefined, cursor: undefined },
    fields: { tenant: OPT_STR, cursor: OPT_STR },
  },
  "/_app/platform/": {
    validInput: { days: "30" },
    expectedValid: { days: 30 },
    expectedEmpty: { days: 7 },
    fields: { days: TREND_DAYS_SPEC },
  },
  "/_app/platform/agents": {
    validInput: { agent: "claude", status: "published", channel: "beta" },
    expectedValid: { agent: "claude", status: "published", channel: "beta" },
    expectedEmpty: { agent: undefined, status: undefined, channel: undefined },
    fields: {
      agent: OPT_STR,
      status: {
        kind: "enum",
        allowed: ["discovered", "testing", "verified", "published", "deprecated", "blocked"],
      },
      channel: { kind: "enum", allowed: ["stable", "beta"] },
    },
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
    fields: {
      range: { kind: "enum", allowed: RANGES, fallback: "7d" },
      tenant: OPT_STR,
      actor: OPT_STR,
      action: OPT_STR,
      resource_type: OPT_STR,
      result: { kind: "enum", allowed: AUDIT_RESULTS },
      cursor: OPT_STR,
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
    fields: {
      tab: { kind: "enum", allowed: IMAGE_BUILD_TABS, fallback: "settings" },
      status: { kind: "enum", allowed: BUILD_STATUS_FILTERS },
      tenant: OPT_STR,
      builder: OPT_STR,
      cursor: OPT_STR,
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
    fields: {
      q: OPT_STR,
      type: { kind: "enum", allowed: ["docker", "kubernetes", "ssh", "sandbox"] },
      status: { kind: "enum", allowed: ["pending", "ready", "not_ready"] },
      role: { kind: "enum", allowed: ["builder", "instances"] },
      grantTarget: OPT_STR,
    },
  },
  "/_app/platform/pool/$targetId": {
    validInput: { tab: "grants" },
    expectedValid: { tab: "grants" },
    expectedEmpty: { tab: "nodes" },
    fields: { tab: { kind: "enum", allowed: POOL_TARGET_TABS, fallback: "nodes" } },
  },
  "/_app/platform/projects": {
    validInput: { q: "web", tenant: "acme", status: "archived", cursor: "c_1" },
    expectedValid: { q: "web", tenant: "acme", status: "archived", cursor: "c_1" },
    expectedEmpty: { q: undefined, tenant: undefined, status: undefined, cursor: undefined },
    fields: {
      q: OPT_STR,
      tenant: OPT_STR,
      status: { kind: "enum", allowed: ["active", "archived"] },
      cursor: OPT_STR,
    },
  },
  "/_app/platform/runtimes": {
    validInput: { tab: "rollouts", status: "published" },
    expectedValid: { tab: "rollouts", status: "published" },
    expectedEmpty: { tab: "versions", status: undefined },
    fields: {
      tab: { kind: "enum", allowed: RUNTIME_TABS, fallback: "versions" },
      status: { kind: "enum", allowed: ["testing", "published", "deprecated", "blocked"] },
    },
  },
  "/_app/platform/settings": {
    validInput: { tab: "security" },
    expectedValid: { tab: "security" },
    expectedEmpty: { tab: "general" },
    fields: { tab: { kind: "enum", allowed: SYSTEM_SETTINGS_TABS, fallback: "general" } },
  },
  "/_app/platform/signup-requests": {
    validInput: { status: "approved", cursor: "c_1" },
    expectedValid: { status: "approved", cursor: "c_1" },
    expectedEmpty: { status: "pending_approval", cursor: undefined },
    fields: {
      status: {
        kind: "enum",
        allowed: [...signupStatuses, "all"],
        fallback: "pending_approval",
      },
      cursor: OPT_STR,
    },
  },
  "/_app/platform/tenants": {
    validInput: { q: "acme", status: "suspended", plan: "pro", cursor: "c_1" },
    expectedValid: { q: "acme", status: "suspended", plan: "pro", cursor: "c_1" },
    expectedEmpty: { q: undefined, status: undefined, plan: undefined, cursor: undefined },
    fields: {
      q: OPT_STR,
      status: { kind: "enum", allowed: ["active", "suspended", "deleting"] },
      plan: OPT_STR,
      cursor: OPT_STR,
    },
  },
  "/_app/platform/users": {
    validInput: { q: "alice", status: "disabled", role: "super_admin", cursor: "c_1" },
    expectedValid: { q: "alice", status: "disabled", role: "super_admin", cursor: "c_1" },
    expectedEmpty: { q: undefined, status: undefined, role: undefined, cursor: undefined },
    fields: {
      q: OPT_STR,
      status: { kind: "enum", allowed: ["active", "disabled"] },
      role: { kind: "enum", allowed: ["super_admin", "user"] },
      cursor: OPT_STR,
    },
  },
  "/_app/t/$tenantSlug/": {
    validInput: { days: 30 },
    expectedValid: { days: 30 },
    expectedEmpty: { days: 7 },
    fields: { days: TREND_DAYS_SPEC },
  },
  "/_app/t/$tenantSlug/agents": {
    validInput: { tab: "requests" },
    expectedValid: { tab: "requests" },
    expectedEmpty: { tab: "policy" },
    fields: { tab: { kind: "enum", allowed: AGENT_TABS, fallback: "policy" } },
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
    fields: {
      tab: { kind: "enum", allowed: ["logs", "mcp_proxy"] },
      range: { kind: "enum", allowed: RANGES, fallback: "7d" },
      actor: OPT_STR,
      action: OPT_STR,
      resource_type: OPT_STR,
      result: { kind: "enum", allowed: AUDIT_RESULTS },
      cursor: OPT_STR,
      mcp_status: {
        kind: "enum",
        allowed: ["ok", "denied", "upstream_error", "failed", "aborted"],
      },
      mcp_server_id: OPT_STR,
      mcp_cursor: OPT_STR,
    },
  },
  "/_app/t/$tenantSlug/capabilities": {
    validInput: { tab: "mcp", oauth: "ok" },
    expectedValid: { tab: "mcp", oauth: "ok" },
    expectedEmpty: { tab: "skills", oauth: undefined },
    fields: {
      tab: { kind: "enum", allowed: CAPABILITY_TABS, fallback: "skills" },
      oauth: { kind: "enum", allowed: OAUTH_RESULTS },
    },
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
    fields: {
      tab: { kind: "enum", allowed: CUSTOM_IMAGE_LIST_TABS, fallback: "images" },
      catalog: { kind: "enum", allowed: TEMPLATE_CATALOG_FILTERS, fallback: "all" },
      view: { kind: "enum", allowed: TEMPLATE_VIEW_MODES, fallback: "cards" },
      project: TRIM_STR,
      scope: { kind: "enum", allowed: IMAGE_SCOPES },
      status: { kind: "enum", allowed: IMAGE_STATUSES },
      q: TRIM_STR,
      approval: { kind: "enum", allowed: ["pending"] },
    },
  },
  "/_app/t/$tenantSlug/config/custom-images/$imageId": {
    validInput: { tab: "builds" },
    expectedValid: { tab: "builds" },
    expectedEmpty: { tab: "spec" },
    fields: { tab: { kind: "enum", allowed: IMAGE_TABS, fallback: "spec" } },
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
    fields: {
      tab: { kind: "enum", allowed: ["overview", "logs", "scan"], fallback: "overview" },
      severity: { kind: "enum", allowed: SEVERITIES },
      layer: { kind: "enum", allowed: ["base", "added"] },
      fixable: BOOL,
      q: TRIM_STR,
      sort: { kind: "enum", allowed: FINDING_SORTS },
    },
  },
  "/_app/t/$tenantSlug/config/custom-images/new": {
    validInput: { project: " prj_1 ", preset: " python ", from: " img_1 " },
    expectedValid: { project: "prj_1", preset: "python", from: "img_1" },
    expectedEmpty: { project: undefined, preset: undefined, from: undefined },
    fields: { project: TRIM_STR, preset: TRIM_STR, from: TRIM_STR },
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
    fields: {
      tab: { kind: "enum", allowed: EGRESS_TABS, fallback: "rules" },
      status: { kind: "enum", allowed: ["pending", "approved", "rejected"], fallback: "pending" },
      instance: OPT_STR,
      host: OPT_STR,
      since: OPT_STR,
      until: OPT_STR,
      cursor: OPT_STR,
    },
  },
  "/_app/t/$tenantSlug/config/model-gateway/": {
    validInput: { cursor: "c_1", q: "openai", drawer: "settings" },
    expectedValid: { cursor: "c_1", q: "openai", drawer: "settings" },
    expectedEmpty: { cursor: undefined, q: undefined, drawer: undefined },
    fields: {
      cursor: OPT_STR,
      q: OPT_STR,
      drawer: { kind: "enum", allowed: ["plugins", "settings", "magpie-plugins"] },
    },
  },
  "/_app/t/$tenantSlug/config/model-gateway/$providerId": {
    validInput: { tab: "models" },
    expectedValid: { tab: "models" },
    expectedEmpty: { tab: undefined },
    fields: { tab: { kind: "enum", allowed: PROVIDER_TABS } },
  },
  "/_app/t/$tenantSlug/config/model-gateway-policies": {
    validInput: { tab: "pii", cursor: "c_1" },
    expectedValid: { tab: "pii", cursor: "c_1" },
    expectedEmpty: { tab: "rules", cursor: undefined },
    fields: {
      tab: { kind: "enum", allowed: POLICIES_TABS, fallback: "rules" },
      cursor: OPT_STR,
    },
  },
  "/_app/t/$tenantSlug/config/model-providers": {
    validInput: { tab: "secrets" },
    expectedValid: { tab: "secrets" },
    expectedEmpty: { tab: "providers" },
    fields: { tab: { kind: "enum", allowed: ["providers", "secrets"], fallback: "providers" } },
  },
  "/_app/t/$tenantSlug/config/model-virtual-keys": {
    validInput: { project: "prj_1", user: "usr_1", cursor: "c_1" },
    expectedValid: { project: "prj_1", user: "usr_1", cursor: "c_1" },
    expectedEmpty: { project: undefined, user: undefined, cursor: undefined },
    fields: { project: OPT_STR, user: OPT_STR, cursor: OPT_STR },
  },
  "/_app/t/$tenantSlug/config/route-groups/": {
    validInput: { view: "health", cursor: "c_1", q: "prod" },
    expectedValid: { view: "health", cursor: "c_1", q: "prod" },
    expectedEmpty: { view: "groups", cursor: undefined, q: undefined },
    fields: {
      view: { kind: "enum", allowed: ROUTE_GROUPS_VIEWS, fallback: "groups" },
      cursor: OPT_STR,
      q: OPT_STR,
    },
  },
  "/_app/t/$tenantSlug/config/route-groups/$routeGroupId": {
    validInput: { tab: "revisions" },
    expectedValid: { tab: "revisions" },
    expectedEmpty: { tab: "members" },
    fields: { tab: { kind: "enum", allowed: ROUTE_GROUP_TABS, fallback: "members" } },
  },
  "/_app/t/$tenantSlug/eval/": {
    validInput: { project: "prj_1" },
    expectedValid: { project: "prj_1" },
    expectedEmpty: { project: undefined },
    fields: { project: OPT_STR },
  },
  "/_app/t/$tenantSlug/eval/suites/$suiteId": {
    validInput: { tab: "fixtures" },
    expectedValid: { tab: "fixtures" },
    expectedEmpty: { tab: undefined },
    fields: { tab: { kind: "enum", allowed: ["runs", "fixtures"] } },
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
    fields: INSTANCE_FIELDS,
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
    fields: {
      status: { kind: "enum", allowed: OPERATION_STATUSES },
      project: OPT_STR,
      actor_type: { kind: "enum", allowed: OPERATION_ACTOR_TYPES },
      cursor: OPT_STR,
    },
  },
  "/_app/t/$tenantSlug/projects/": {
    validInput: { q: "core", status: "active" },
    expectedValid: { q: "core", status: "active" },
    expectedEmpty: { q: "", status: "all" },
    fields: {
      q: { kind: "requiredString", fallback: "" },
      status: { kind: "enum", allowed: ["all", "active", "archived"], fallback: "all" },
    },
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
    fields: {
      ...INSTANCE_FIELDS,
      tab: { kind: "enum", allowed: PROJECT_TABS, fallback: "overview" },
      oauth: { kind: "enum", allowed: OAUTH_RESULTS },
    },
  },
  "/_app/t/$tenantSlug/service-accounts": {
    validInput: { account: "sa_1", q: "ci", status: "disabled" },
    expectedValid: { account: "sa_1", q: "ci", status: "disabled" },
    expectedEmpty: { account: undefined, q: undefined, status: undefined },
    fields: {
      account: OPT_STR,
      q: OPT_STR,
      status: { kind: "enum", allowed: ["active", "disabled"] },
    },
  },
  "/_app/t/$tenantSlug/settings": {
    validInput: { tab: "images" },
    expectedValid: { tab: "images" },
    expectedEmpty: { tab: "general" },
    fields: { tab: { kind: "enum", allowed: LEGACY_SETTINGS_TABS, fallback: "general" } },
  },
  "/_app/t/$tenantSlug/targets/": {
    validInput: { q: "sandbox", type: "sandbox", driver: "k8s" },
    expectedValid: { q: "sandbox", type: "sandbox", driver: "k8s" },
    expectedEmpty: { q: undefined, type: undefined, driver: undefined },
    fields: { q: OPT_STR, type: OPT_STR, driver: OPT_STR },
  },
  "/_app/t/$tenantSlug/targets/$targetId": {
    validInput: { tab: "access" },
    expectedValid: { tab: "access" },
    expectedEmpty: { tab: "nodes" },
    fields: { tab: { kind: "enum", allowed: TARGET_TABS, fallback: "nodes" } },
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
    fields: {
      view: { kind: "enum", allowed: USAGE_VIEWS, fallback: "resources" },
      llm_group_by: { kind: "enum", allowed: LLM_GROUP_BY, fallback: "member" },
      group_by: { kind: "enum", allowed: GROUP_BY, fallback: "project" },
      from: OPT_STR,
      to: OPT_STR,
      tz: TZ,
      project_id: OPT_STR,
      cursor: OPT_STR,
      llm_cursor: OPT_STR,
      llm_view: { kind: "enum", allowed: LLM_VIEWS, fallback: "report" },
      llm_granularity: { kind: "enum", allowed: LLM_GRANULARITIES },
      llm_user: OPT_STR,
      llm_model: OPT_STR,
      llm_status: { kind: "enum", allowed: LLM_REQUEST_STATUSES },
      llm_provider: OPT_STR,
      llm_route_group: OPT_STR,
      llm_virtual_key: OPT_STR,
      llm_error_class: { kind: "enum", allowed: LLM_ERROR_CLASSES },
      llm_retried: BOOL,
      req_cursor: OPT_STR,
      bc_provider: OPT_STR,
      bc_cursor: OPT_STR,
    },
  },
  "/_app/t/$tenantSlug/users": {
    validInput: { tab: "invitations", q: "bob", cursor: "c_1" },
    expectedValid: { tab: "invitations", q: "bob", cursor: "c_1" },
    expectedEmpty: { tab: "members", q: undefined, cursor: undefined },
    fields: {
      tab: { kind: "enum", allowed: ["members", "invitations"], fallback: "members" },
      q: OPT_STR,
      cursor: OPT_STR,
    },
  },
};

function runValidateSearch(validator: AnyValidateSearch, input: unknown): Record<string, unknown> {
  if (typeof validator === "function") {
    return validator(input as Record<string, unknown>);
  }
  return validator.parse(input);
}

function assertFieldAdversarialFallback(
  routeId: string,
  key: string,
  spec: FieldSpec,
  badVal: unknown,
  actual: unknown,
) {
  const ctx = `${routeId}.${key} (${spec.kind}) on ${JSON.stringify(badVal)}`;
  switch (spec.kind) {
    case "enum":
      expect(actual, ctx).toBe(spec.fallback);
      if (actual !== undefined) {
        expect(spec.allowed, ctx).toContain(actual);
      }
      break;
    case "numberEnum":
      expect(actual, ctx).toBe(spec.fallback);
      expect(spec.allowed, ctx).toContain(actual);
      break;
    case "literal":
      expect(actual, ctx).toBe(spec.value);
      break;
    case "boolean":
      if (typeof badVal === "boolean") {
        expect(actual, ctx).toBe(badVal);
      } else {
        expect(actual, ctx).toBeUndefined();
      }
      break;
    case "optionalString":
      if (typeof badVal === "string") {
        expect(actual, ctx).toBe(badVal);
      } else {
        expect(actual, ctx).toBeUndefined();
      }
      break;
    case "requiredString":
      if (typeof badVal === "string") {
        expect(actual, ctx).toBe(badVal);
      } else {
        expect(actual, ctx).toBe(spec.fallback);
      }
      break;
    case "trimmedString":
      if (typeof badVal === "string") {
        const trimmed = badVal.trim();
        expect(actual, ctx).toBe(trimmed.length > 0 ? trimmed : undefined);
      } else if (typeof badVal === "number" || typeof badVal === "boolean") {
        expect(actual, ctx).toBe(String(badVal));
      } else {
        expect(actual, ctx).toBeUndefined();
      }
      break;
    case "stringArray":
      if (typeof badVal === "string") {
        expect(actual, ctx).toEqual([badVal]);
      } else if (Array.isArray(badVal) && badVal.every((x) => typeof x === "string")) {
        expect(actual, ctx).toEqual(badVal);
      } else {
        expect(actual, ctx).toBeUndefined();
      }
      break;
    case "timeZone":
      expect(actual, ctx).toBeUndefined();
      break;
  }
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

  it("covers 100% of routes and fields defining validateSearch in routeTree", () => {
    const actualIds = routesWithSearch.map(([id]) => id);
    const contractIds = Object.keys(ROUTE_SEARCH_CONTRACTS).sort();
    expect(actualIds.length).toBeGreaterThanOrEqual(47);
    expect(actualIds).toEqual(contractIds);

    for (const [routeId, contract] of Object.entries(ROUTE_SEARCH_CONTRACTS)) {
      expect(Object.keys(contract.fields).sort(), `${routeId} field specs`).toEqual(
        Object.keys(contract.expectedEmpty).sort(),
      );
    }
  });

  it("enforces field-level fallbacks across valid, empty, adversarial, and prototype-pollution payloads for all 47 routes", () => {
    const protoKeys = ["__proto__", "constructor", "toString", "valueOf", "hasOwnProperty"];
    const invalidValues: unknown[] = [
      undefined,
      null,
      "",
      "   ",
      "__invalid_enum__",
      "2026-02-30",
      "Mars/Olympus",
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
      "true",
      ["a", 123],
      [null],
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

      const schemaKeys = Object.keys(contract.fields);
      for (const badVal of invalidValues) {
        const hostile: Record<string, unknown> = {};
        for (const key of schemaKeys) {
          hostile[key] = badVal;
        }
        const out = runValidateSearch(validator, hostile);
        expect(Object.keys(out).sort(), `${routeId} keys stable`).toEqual([...schemaKeys].sort());
        for (const key of schemaKeys) {
          const val = out[key];
          expect(typeof val, `${routeId}.${key} never returns function`).not.toBe("function");
          if (typeof val === "number") {
            expect(Number.isNaN(val), `${routeId}.${key} never returns NaN`).toBe(false);
          }
          if (routeId === "/_app/t/$tenantSlug/targets/" && key === "driver") {
            const expectedDriver =
              typeof badVal === "string" && (badVal === "" || badVal === "sandbox")
                ? badVal
                : undefined;
            expect(val, `${routeId}.driver conditional`).toBe(expectedDriver);
            continue;
          }
          assertFieldAdversarialFallback(routeId, key, contract.fields[key]!, badVal, val);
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
