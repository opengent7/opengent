import { describe, expect, it } from "vite-plus/test";

import type { TenantAccess } from "~/features/access/permissions";
import {
  auditResourceLink,
  PLATFORM_POOL_TENANT_ID,
  platformAuditResourceLink,
} from "~/features/audit/auditResourceLink";

const TENANT = { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" as const };
const ADMIN: TenantAccess = {
  tenant: TENANT,
  isSuperAdmin: false,
  tenantRole: "tenant_admin",
  viaPlatform: false,
  managedProjectIds: [],
};
const AUDITOR: TenantAccess = { ...ADMIN, tenantRole: "auditor" };
const PROJECT_ADMIN: TenantAccess = {
  ...ADMIN,
  tenantRole: "member",
  managedProjectIds: ["prj_1"],
};

describe("auditResourceLink", () => {
  it("resolves deep links for permitted tenant admin resources", () => {
    expect(auditResourceLink("instance", "ins_1", "acme", ADMIN)).toEqual({
      to: "/t/$tenantSlug/instances/$instanceId",
      params: { tenantSlug: "acme", instanceId: "ins_1" },
    });
    expect(auditResourceLink("target", "tgt_1", "acme", ADMIN)).toEqual({
      to: "/t/$tenantSlug/targets/$targetId",
      params: { tenantSlug: "acme", targetId: "tgt_1" },
    });
    expect(auditResourceLink("model_route_group", "rg_1", "acme", ADMIN)).toEqual({
      to: "/t/$tenantSlug/config/route-groups/$routeGroupId",
      params: { tenantSlug: "acme", routeGroupId: "rg_1" },
    });
    expect(auditResourceLink("service_account", "sa_1", "acme", ADMIN)).toEqual({
      to: "/t/$tenantSlug/service-accounts",
      params: { tenantSlug: "acme" },
      search: { account: "sa_1" },
    });
    expect(auditResourceLink("tenant_domain", "dom_1", "acme", ADMIN)).toEqual({
      to: "/t/$tenantSlug/settings",
      params: { tenantSlug: "acme" },
      search: { tab: "sso" },
    });
    expect(auditResourceLink("alert_channel", "alc_1", "acme", ADMIN)).toEqual({
      to: "/t/$tenantSlug/settings",
      params: { tenantSlug: "acme" },
      search: { tab: "integrations" },
    });
    expect(auditResourceLink("otlp_exporter", "otl_1", "acme", ADMIN)).toEqual({
      to: "/t/$tenantSlug/settings",
      params: { tenantSlug: "acme" },
      search: { tab: "integrations" },
    });
    expect(auditResourceLink("invitation", "inv_1", "acme", ADMIN)).toEqual({
      to: "/t/$tenantSlug/users",
      params: { tenantSlug: "acme" },
      search: { tab: "invitations" },
    });
    expect(auditResourceLink("egress_rule_request", "egr_1", "acme", ADMIN)).toEqual({
      to: "/t/$tenantSlug/config/egress",
      params: { tenantSlug: "acme" },
      search: { tab: "requests" },
    });
    expect(auditResourceLink("eval_suite", "evs_1", "acme", ADMIN)).toEqual({
      to: "/t/$tenantSlug/eval/suites/$suiteId",
      params: { tenantSlug: "acme", suiteId: "evs_1" },
    });
    expect(auditResourceLink("eval_run", "evr_1", "acme", ADMIN)).toEqual({
      to: "/t/$tenantSlug/eval/runs/$runId",
      params: { tenantSlug: "acme", runId: "evr_1" },
    });
  });

  it("blocks links for roles that lack permission to open the target detail page", () => {
    expect(auditResourceLink("instance", "ins_1", "acme", AUDITOR)).toBeNull();
    expect(auditResourceLink("project", "prj_1", "acme", AUDITOR)).toBeNull();
    expect(auditResourceLink("target", "tgt_1", "acme", AUDITOR)).toBeNull();
    expect(auditResourceLink("service_account", "sa_1", "acme", AUDITOR)).toBeNull();
    expect(auditResourceLink("eval_suite", "evs_1", "acme", AUDITOR)).toBeNull();
    expect(auditResourceLink("alert_channel", "alc_1", "acme", AUDITOR)).toBeNull();
    expect(auditResourceLink("project", "prj_1", "acme", PROJECT_ADMIN)).toEqual({
      to: "/t/$tenantSlug/projects/$projectId",
      params: { tenantSlug: "acme", projectId: "prj_1" },
    });
    expect(auditResourceLink("project", "prj_other", "acme", PROJECT_ADMIN)).toBeNull();
  });

  it("returns null on platform audit (no tenant) or unknown resource types", () => {
    expect(auditResourceLink("instance", "ins_1", undefined, ADMIN)).toBeNull();
    expect(auditResourceLink("session", "ses_1", "acme", ADMIN)).toBeNull();
  });

  it("resolves platform-scoped and cross-tenant deep links for super-admin platform audit", () => {
    expect(
      platformAuditResourceLink("target", "tgt_pool", PLATFORM_POOL_TENANT_ID, undefined),
    ).toEqual({ to: "/platform/pool/$targetId", params: { targetId: "tgt_pool" } });
    expect(platformAuditResourceLink("runtime_version", "v0.4.0", undefined, undefined)).toEqual({
      to: "/platform/runtimes",
    });
    expect(platformAuditResourceLink("runtime_rollout", "rol_1", undefined, undefined)).toEqual({
      to: "/platform/runtimes",
      search: { tab: "rollouts" },
    });
    expect(platformAuditResourceLink("plan", "pln_1", undefined, undefined)).toEqual({
      to: "/platform/plans",
    });
    expect(platformAuditResourceLink("signup_request", "sr_1", undefined, undefined)).toEqual({
      to: "/platform/signup-requests",
    });
    expect(platformAuditResourceLink("tenant", "tnt_acme", "tnt_acme", "acme")).toEqual({
      to: "/t/$tenantSlug",
      params: { tenantSlug: "acme" },
    });
    expect(platformAuditResourceLink("instance", "ins_1", "tnt_acme", "acme")).toEqual({
      to: "/t/$tenantSlug/instances/$instanceId",
      params: { tenantSlug: "acme", instanceId: "ins_1" },
    });
    expect(platformAuditResourceLink("instance", "ins_1", "tnt_missing", undefined)).toBeNull();
  });
});
