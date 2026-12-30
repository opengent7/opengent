import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import { QuotasPage } from "~/features/config/components/QuotasPage";

const ADMIN: TenantAccess = {
  tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
  isSuperAdmin: false,
  tenantRole: "tenant_admin",
  viaPlatform: false,
  managedProjectIds: [],
};

vi.mock("~/features/shell/context", () => ({
  useCurrentAccess: () => ADMIN,
}));

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("QuotasPage ProjectQuotas debounced search", () => {
  it("debounces project search input by 250ms before querying project quotas", async () => {
    vi.useFakeTimers();
    const projects = Array.from({ length: 40 }, (_, i) => ({
      id: `prj_${i}`,
      name: i === 39 ? "payments-api" : `${"payments-api".slice(0, (i % 11) + 1)}-svc-${i}`,
      slug: `svc-${i}`,
      status: "active",
    }));

    vi.spyOn(api.tenants, "get").mockResolvedValue({
      id: "tnt_acme",
      slug: "acme",
      name: "Acme",
      plan_id: "pln_default",
    } as never);
    vi.spyOn(api.tenants, "listAvailablePlans").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.quotas, "getTenant").mockResolvedValue({
      tenant: { limits: {}, usage: { cpu_millis: 0, memory_bytes: 0, storage_bytes: 0 } },
      admin_member_defaults: {},
      member_defaults: {},
    } as never);
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: projects } as never);
    vi.spyOn(api.members, "listTenant").mockResolvedValue({ items: [] } as never);
    const getProject = vi.spyOn(api.quotas, "getProject").mockResolvedValue({
      limits: {},
      usage: { cpu_millis: 0, memory_bytes: 0, storage_bytes: 0 },
    } as never);

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { unmount } = render(
      <QueryClientProvider client={client}>
        <QuotasPage tenant="acme" />
      </QueryClientProvider>,
    );

    await act(async () => {
      await vi.advanceTimersByTimeAsync(100);
    });
    expect(getProject).toHaveBeenCalledTimes(10);

    getProject.mockClear();
    const input = screen.getByLabelText("搜索项目名称或标识…");
    const query = "payments-api";
    for (let i = 1; i <= query.length; i += 1) {
      fireEvent.change(input, { target: { value: query.slice(0, i) } });
      await act(async () => {
        await vi.advanceTimersByTimeAsync(40);
      });
    }

    expect(getProject).not.toHaveBeenCalled();

    await act(async () => {
      await vi.advanceTimersByTimeAsync(300);
    });
    expect(getProject).toHaveBeenCalledTimes(1);
    expect(getProject).toHaveBeenCalledWith(
      expect.objectContaining({
        path: { project: "prj_39" },
        headers: { "X-OpenGent-Tenant": "acme" },
      }),
    );

    fireEvent.click(screen.getByRole("button", { name: "重置筛选" }));
    expect(input).toHaveValue("");

    unmount();
    client.clear();
  });
});
