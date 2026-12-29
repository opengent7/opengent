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
  useImageAccessStatus,
  useImageReadOnly,
  useImageScopes,
  useImageWriteBlocked,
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
      status: useImageAccessStatus(),
      readOnly: useImageReadOnly(),
      writeBlocked: useImageWriteBlocked(),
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

describe("super admin image access state matrix", () => {
  it("fails closed while platform image settings are pending, then unlocks on full", async () => {
    mocks.access.mockReturnValue(VIA_PLATFORM);
    let resolve!: (v: components["schemas"]["ImageBuildSettings"]) => void;
    vi.spyOn(api.platform, "getImageBuildSettings").mockImplementation(
      () => new Promise((r) => (resolve = r)),
    );
    const { result } = renderAccess();

    expect(result.current).toMatchObject({
      status: "pending",
      readOnly: false,
      writeBlocked: true,
      manage: false,
      viewBuilds: true,
      approve: false,
      create: false,
      scopes: { tenantScope: false, projectIds: [] },
    });

    resolve({ ...SETTINGS, super_admin_tenant_image_access: "full" });
    await waitFor(() => expect(result.current.status).toBe("full"));
    expect(result.current).toMatchObject({
      readOnly: false,
      writeBlocked: false,
      manage: true,
      approve: true,
      create: true,
      scopes: { tenantScope: true, projectIds: "all" },
    });
  });

  it("fails closed when platform image settings fail to load", async () => {
    mocks.access.mockReturnValue(VIA_PLATFORM);
    vi.spyOn(api.platform, "getImageBuildSettings").mockRejectedValue(new Error("network down"));
    const { result } = renderAccess();

    await waitFor(() => expect(result.current.status).toBe("error"));
    expect(result.current).toMatchObject({
      readOnly: false,
      writeBlocked: true,
      manage: false,
      viewBuilds: true,
      approve: false,
      create: false,
      scopes: { tenantScope: false, projectIds: [] },
    });
  });

  it("removes write access for super admins outside their own tenants when read_only", async () => {
    mocks.access.mockReturnValue(VIA_PLATFORM);
    vi.spyOn(api.platform, "getImageBuildSettings").mockResolvedValue({
      ...SETTINGS,
      super_admin_tenant_image_access: "read_only",
    });
    const { result } = renderAccess();
    await waitFor(() => expect(result.current.readOnly).toBe(true));
    expect(result.current).toMatchObject({
      status: "read_only",
      writeBlocked: true,
      manage: false,
      viewBuilds: true,
      approve: false,
      create: false,
      scopes: { tenantScope: false, projectIds: [] },
    });
  });

  it("does not restrict super admins who are tenant admins, nor read platform settings", () => {
    mocks.access.mockReturnValue({
      ...VIA_PLATFORM,
      tenantRole: "tenant_admin",
      viaPlatform: false,
    });
    const get = vi.spyOn(api.platform, "getImageBuildSettings");
    const { result } = renderAccess();
    expect(result.current).toMatchObject({
      status: "full",
      readOnly: false,
      writeBlocked: false,
      manage: true,
      create: true,
    });
    expect(get).not.toHaveBeenCalled();
  });
});
