import { beforeEach, describe, expect, it } from "vite-plus/test";

import { requireCan } from "~/features/access/guard";
import type { TenantAccess } from "~/features/access/permissions";
import { useShellStore } from "~/features/shell/store";

const AUDITOR: TenantAccess = {
  tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
  isSuperAdmin: false,
  tenantRole: "auditor",
  viaPlatform: false,
  managedProjectIds: [],
};

describe("requireCan", () => {
  beforeEach(() => {
    useShellStore.setState({ permissionDeniedNotice: 0 });
  });

  it("notifies permission denied and redirects on real navigation", () => {
    const guard = requireCan("users.view");
    expect(() => guard({ context: { access: AUDITOR } })).toThrow();
    expect(useShellStore.getState().permissionDeniedNotice).toBe(1);
  });

  it("skips the permission denied toast during intent preload", () => {
    const guard = requireCan("users.view");
    expect(() => guard({ context: { access: AUDITOR }, preload: true })).toThrow();
    expect(useShellStore.getState().permissionDeniedNotice).toBe(0);
  });

  it("allows navigation when the access grants the requested action", () => {
    const guard = requireCan("audit.view");
    expect(() => guard({ context: { access: AUDITOR } })).not.toThrow();
    expect(useShellStore.getState().permissionDeniedNotice).toBe(0);
  });
});
