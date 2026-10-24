import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import {
  useCanApproveImages,
  useCanCreateImage,
  useCanManageImage,
  useCanViewImageBuilds,
  useImageReadOnly,
  useImageScopes,
} from "~/features/custom-images/useImageAccess";

const mocks = vi.hoisted(() => ({ access: vi.fn() }));
vi.mock("~/features/shell/context", () => ({ useCurrentAccess: mocks.access }));

const TENANT = { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" } as const;
const VIA_PLATFORM: TenantAccess = {
  tenant: TENANT,
  isSuperAdmin: true,
  tenantRole: null,
  viaPlatform: true,
  managedProjectIds: [],
};

const SETTINGS: components["schemas"]["ImageBuildSettings"] = {
  max_concurrent_per_tenant: 1,
  build_timeout_minutes: 30,
  total_timeout_minutes: 45,
  cpu_cores: 2,
  memory_gib: 4,
  disk_gib: 20,
  max_added_gib: 4,
  log_mib: 10,
  log_retention_days: 30,
  platforms: ["linux/amd64"],
  allow_scan_waiver: true,
  scan_min_block_severity: "CRITICAL",
  scan_block_unfixed: false,
};

function renderAccess() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  return renderHook(
    () => ({
      readOnly: useImageReadOnly(),
      manage: useCanManageImage({ scope: "tenant" }),
      viewBuilds: useCanViewImageBuilds({ scope: "tenant" }),
      approve: useCanApproveImages(),
      create: useCanCreateImage(),
      scopes: useImageScopes(),
    }),
    { wrapper },
  );
}

afterEach(() => vi.restoreAllMocks());

describe("super admin read-only (item 64)", () => {
  it("removes write access for super admins outside their own tenants", async () => {
    mocks.access.mockReturnValue(VIA_PLATFORM);
    vi.spyOn(api.platform, "getImageBuildSettings").mockResolvedValue({
      ...SETTINGS,
      super_admin_tenant_image_access: "read_only",
    });
    const { result } = renderAccess();
    await waitFor(() => expect(result.current.readOnly).toBe(true));
    expect(result.current).toMatchObject({
      manage: false,
      viewBuilds: true,
      approve: false,
      create: false,
      scopes: { tenantScope: false, projectIds: [] },
    });
  });

  it("keeps full access when the platform allows it", async () => {
    mocks.access.mockReturnValue(VIA_PLATFORM);
    const get = vi.spyOn(api.platform, "getImageBuildSettings").mockResolvedValue({
      ...SETTINGS,
      super_admin_tenant_image_access: "full",
    });
    const { result } = renderAccess();
    await waitFor(() => expect(get).toHaveBeenCalled());
    expect(result.current).toMatchObject({ readOnly: false, manage: true, approve: true });
  });

  it("does not restrict super admins who are tenant admins, nor read platform settings", () => {
    mocks.access.mockReturnValue({
      ...VIA_PLATFORM,
      tenantRole: "tenant_admin",
      viaPlatform: false,
    });
    const get = vi.spyOn(api.platform, "getImageBuildSettings");
    const { result } = renderAccess();
    expect(result.current).toMatchObject({ readOnly: false, manage: true, create: true });
    expect(get).not.toHaveBeenCalled();
  });
});
