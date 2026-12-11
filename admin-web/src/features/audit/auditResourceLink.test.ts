import { describe, expect, it } from "vite-plus/test";

import type { TenantAccess } from "~/features/access/permissions";
import { auditResourceLink } from "~/features/audit/auditResourceLink";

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
      to: "/t/$tenantSlug/config/route-groups/$groupId",
      params: { tenantSlug: "acme", groupId: "rg_1" },
    });
  });

  it("blocks links for roles that lack permission to open the target detail page", () => {
    expect(auditResourceLink("instance", "ins_1", "acme", AUDITOR)).toBeNull();
    expect(auditResourceLink("project", "prj_1", "acme", AUDITOR)).toBeNull();
    expect(auditResourceLink("target", "tgt_1", "acme", AUDITOR)).toBeNull();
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
});
