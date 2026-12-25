import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import type { TenantImagePolicyView } from "~/features/custom-images/api";
import { CustomImagesPage } from "~/features/custom-images/components/CustomImagesPage";
import type { CustomImageFilters } from "~/features/custom-images/search";
import { DEFAULT_IMAGE_SWITCHES } from "~/test/imagePolicy";

const mocks = vi.hoisted(() => ({ access: vi.fn() }));
vi.mock("@tanstack/react-router", () => ({
  Link: ({ children }: { children?: ReactNode }) => <a href="/">{children}</a>,
  useNavigate: () => vi.fn(),
}));
vi.mock("~/features/shell/context", () => ({ useCurrentAccess: mocks.access }));

const ADMIN: TenantAccess = {
  tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
  isSuperAdmin: false,
  tenantRole: "tenant_admin",
  viaPlatform: false,
  managedProjectIds: [],
};

const POLICY: TenantImagePolicyView = {
  require_project_approval: true,
  scan_block_severity: "HIGH",
  scan_block_unfixed: false,
  allow_scan_waiver: true,
  effective: { block_severity: "HIGH", block_unfixed: false, allow_waiver: true },
  platform_floor: { block_severity: "CRITICAL", block_unfixed: false, allow_waiver: true },
  ...DEFAULT_IMAGE_SWITCHES,
};

beforeEach(() => {
  mocks.access.mockReturnValue(ADMIN);
  vi.spyOn(api.customImages, "list").mockResolvedValue({ items: [] } as never);
  vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] } as never);
  vi.spyOn(api.tenants, "get").mockResolvedValue({
    id: "tnt_acme",
    slug: "acme",
    name: "Acme",
    security_policy: {},
  } as never);
  vi.spyOn(api.tenants, "getImagePolicy").mockResolvedValue(POLICY);
});
afterEach(() => vi.restoreAllMocks());

function setup(initial: Partial<CustomImageFilters> = {}) {
  const changes: CustomImageFilters[] = [];
  function Harness() {
    const [filters, setFilters] = useState<CustomImageFilters>({ tab: "images", ...initial });
    return (
      <CustomImagesPage
        tenant="acme"
        filters={filters}
        onFiltersChange={(f) => {
          changes.push(f);
          setFilters(f);
        }}
      />
    );
  }
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <Harness />
    </QueryClientProvider>,
  );
  return { changes };
}

describe("CustomImagesPage policy drawer", () => {
  it("opens image policy in a drawer from the page header instead of a tab", async () => {
    const user = userEvent.setup();
    const { changes } = setup();
    expect(screen.queryByRole("tab")).not.toBeInTheDocument();
    await user.click(await screen.findByRole("button", { name: "镜像策略" }));
    expect(changes.at(-1)?.tab).toBe("policy");
    expect(await screen.findByRole("region", { name: "自定义镜像策略" })).toBeInTheDocument();
  });

  it("auto-opens for the legacy ?tab=policy link and clears tab when closed untouched", async () => {
    const user = userEvent.setup();
    const { changes } = setup({ tab: "policy" });
    expect(await screen.findByRole("button", { name: "高危及以上" })).toBeInTheDocument();
    await user.keyboard("{Escape}");
    await waitFor(() => expect(changes.at(-1)?.tab).toBe("images"));
    expect(screen.queryByText("放弃未保存的修改？")).not.toBeInTheDocument();
  });

  it("asks before discarding an edited policy in the drawer", async () => {
    const user = userEvent.setup();
    const { changes } = setup({ tab: "policy" });
    await user.click(await screen.findByRole("button", { name: "中危及以上" }));
    await user.keyboard("{Escape}");
    expect(await screen.findByText("放弃未保存的修改？")).toBeInTheDocument();
    expect(changes).toHaveLength(0);
    await user.click(screen.getByRole("button", { name: "放弃修改" }));
    await waitFor(() => expect(changes.at(-1)?.tab).toBe("images"));
  });

  it("hides the drawer entry for members who cannot manage policy", async () => {
    mocks.access.mockReturnValue({ ...ADMIN, tenantRole: "member" });
    setup({ tab: "policy" });
    expect(await screen.findByText("还没有自定义镜像")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "镜像策略" })).not.toBeInTheDocument();
    expect(screen.queryByRole("region", { name: "自定义镜像策略" })).not.toBeInTheDocument();
  });
});
