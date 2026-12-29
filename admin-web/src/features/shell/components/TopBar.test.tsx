import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { TooltipProvider } from "~/components/ui/tooltip";
import type { TenantAccess } from "~/features/access/permissions";
import { dashboardKeys } from "~/features/dashboard/api";
import { TopBar } from "~/features/shell/components/TopBar";

const mocks = vi.hoisted(() => ({
  access: null as TenantAccess | null,
  platform: false,
}));

vi.mock("~/features/shell/context", () => ({
  useCurrentAccess: () => mocks.access,
  useIsPlatformArea: () => mocks.platform,
}));

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children, ...props }: { children?: ReactNode; [key: string]: unknown }) => (
    <a href="/" {...props}>
      {children}
    </a>
  ),
}));

vi.mock("~/components/ui/sidebar", () => ({
  SidebarTrigger: () => <button type="button">sidebar</button>,
}));
vi.mock("~/features/shell/components/TenantSwitcher", () => ({ TenantSwitcher: () => null }));
vi.mock("~/features/shell/components/LocaleThemeToggles", () => ({
  LocaleThemeToggles: () => null,
}));
vi.mock("~/features/notifications/components/NotificationsMenu", () => ({
  NotificationsMenu: () => null,
}));
vi.mock("~/features/shell/components/UserMenu", () => ({ UserMenu: () => null }));

const ADMIN_ACCESS: TenantAccess = {
  tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
  isSuperAdmin: false,
  tenantRole: "tenant_admin",
  viaPlatform: false,
  managedProjectIds: [],
};

afterEach(() => {
  mocks.access = null;
  mocks.platform = false;
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("TopBar RunningInstancesCapsule", () => {
  it("fetches instance stats once without 30s idle polling and refreshes when invalidated", async () => {
    vi.useFakeTimers();
    mocks.access = ADMIN_ACCESS;
    mocks.platform = false;
    const getStats = vi
      .spyOn(api.instances, "getStats")
      .mockResolvedValueOnce({ total: 5, by_state: { running: 2, hibernated: 2, stopped: 1 } })
      .mockResolvedValueOnce({ total: 5, by_state: { running: 3, hibernated: 1, stopped: 1 } });

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { unmount } = render(
      <QueryClientProvider client={client}>
        <TooltipProvider>
          <TopBar />
        </TooltipProvider>
      </QueryClientProvider>,
    );

    await act(async () => {
      await vi.advanceTimersByTimeAsync(100);
    });
    expect(getStats).toHaveBeenCalledTimes(1);
    expect(screen.getByRole("link", { name: /2 \/ 5/ })).toBeVisible();

    await act(async () => {
      await vi.advanceTimersByTimeAsync(300_000);
    });
    expect(getStats).toHaveBeenCalledTimes(1);

    await act(async () => {
      await client.invalidateQueries({ queryKey: dashboardKeys.instanceStats("acme") });
      await vi.advanceTimersByTimeAsync(50);
    });
    expect(getStats).toHaveBeenCalledTimes(2);
    expect(screen.getByRole("link", { name: /3 \/ 5/ })).toBeVisible();

    unmount();
    client.clear();
  });

  it("polls every 15s while transitional instances exist and stops once settled", async () => {
    vi.useFakeTimers();
    mocks.access = ADMIN_ACCESS;
    mocks.platform = false;
    const getStats = vi
      .spyOn(api.instances, "getStats")
      .mockResolvedValueOnce({ total: 3, by_state: { running: 2, starting: 1 } })
      .mockResolvedValueOnce({ total: 3, by_state: { running: 3, starting: 0 } });

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { unmount } = render(
      <QueryClientProvider client={client}>
        <TooltipProvider>
          <TopBar />
        </TooltipProvider>
      </QueryClientProvider>,
    );

    await act(async () => {
      await vi.advanceTimersByTimeAsync(100);
    });
    expect(getStats).toHaveBeenCalledTimes(1);
    expect(screen.getByRole("link", { name: /2 \/ 3/ })).toBeVisible();

    await act(async () => {
      await vi.advanceTimersByTimeAsync(15_200);
    });
    expect(getStats).toHaveBeenCalledTimes(2);
    expect(screen.getByRole("link", { name: /3 \/ 3/ })).toBeVisible();

    await act(async () => {
      await vi.advanceTimersByTimeAsync(120_000);
    });
    expect(getStats).toHaveBeenCalledTimes(2);

    unmount();
    client.clear();
  });

  it("does not query instance stats in platform area or when lacking instances.view", async () => {
    const getStats = vi.spyOn(api.instances, "getStats");

    mocks.access = ADMIN_ACCESS;
    mocks.platform = true;
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { rerender, unmount } = render(
      <QueryClientProvider client={client}>
        <TooltipProvider>
          <TopBar />
        </TooltipProvider>
      </QueryClientProvider>,
    );
    expect(getStats).not.toHaveBeenCalled();

    mocks.platform = false;
    mocks.access = { ...ADMIN_ACCESS, tenantRole: "auditor" };
    rerender(
      <QueryClientProvider client={client}>
        <TooltipProvider>
          <TopBar />
        </TooltipProvider>
      </QueryClientProvider>,
    );
    expect(getStats).not.toHaveBeenCalled();

    unmount();
    client.clear();
  });
});
