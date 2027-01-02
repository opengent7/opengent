import type { components } from "@opengent/sdk";
import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import {
  buildTenantMembershipMap,
  createNotificationTenantResolvers,
  NotificationsMenu,
  setNotificationsMenuContentLoaderForTest,
} from "~/features/notifications/components/NotificationsMenu";
import { i18n } from "~/i18n";
import { renderWithQueryClient } from "~/test/render";

type TenantMembership = components["schemas"]["TenantMembership"];

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children }: { children?: ReactNode }) => <a href="/">{children}</a>,
}));
vi.mock("~/features/shell/context", () => ({ useCurrentTenant: () => undefined }));

afterEach(() => {
  setNotificationsMenuContentLoaderForTest(null);
  vi.restoreAllMocks();
});

describe("NotificationsMenu", () => {
  it("switches between all and unread-only notifications via unread_only query", async () => {
    vi.spyOn(api.me, "get").mockResolvedValue({
      user: { id: "usr_1", email: "a@example.com", name: "A", is_super_admin: false },
      tenants: [],
    } as never);
    const listNotifications = vi
      .spyOn(api.me, "listMyNotifications")
      .mockImplementation(async (args) => {
        if (args?.query?.unread_only) {
          return { items: [], unread_count: 0 };
        }
        return {
          items: [
            {
              id: "ntf_1",
              type: "info",
              title: "Read notice",
              body: "Already seen",
              data: {},
              read_at: "2026-10-20T08:00:00Z",
              created_at: "2026-10-20T08:00:00Z",
            },
          ],
          unread_count: 0,
        };
      });
    const user = userEvent.setup();

    renderWithQueryClient(<NotificationsMenu />);
    await waitFor(() => expect(listNotifications).toHaveBeenCalledTimes(1));

    await user.click(screen.getByRole("button", { name: /通知/ }));
    expect(await screen.findByText("Read notice")).toBeVisible();

    await user.click(
      screen.getByRole("button", { name: i18n.t("shell:notifications.filterUnread") }),
    );
    await waitFor(() =>
      expect(listNotifications).toHaveBeenCalledWith({
        query: { page_size: 20, unread_only: true },
        signal: expect.any(AbortSignal),
      }),
    );
    expect(await screen.findByText(i18n.t("shell:notifications.emptyUnread"))).toBeVisible();
  });

  it("keeps an expanded unread notification visible in unread-only mode until collapsed", async () => {
    vi.spyOn(api.me, "get").mockResolvedValue({
      user: { id: "usr_1", email: "a@example.com", name: "A", is_super_admin: false },
      tenants: [],
    } as never);
    let isRead = false;
    const longBody =
      "Detailed maintenance notice covering multiple scheduled restart windows and recovery guidance.";
    const listNotifications = vi
      .spyOn(api.me, "listMyNotifications")
      .mockImplementation(async (args) => {
        const unreadItem = {
          id: "ntf_long",
          type: "info",
          title: "Maintenance window",
          body: longBody,
          data: {},
          ...(isRead ? { read_at: "2026-10-20T09:00:00Z" } : {}),
          created_at: "2026-10-20T08:00:00Z",
        };
        if (args?.query?.unread_only) {
          return { items: isRead ? [] : [unreadItem], unread_count: isRead ? 0 : 1 };
        }
        return { items: [unreadItem], unread_count: isRead ? 0 : 1 };
      });
    const markRead = vi.spyOn(api.me, "markNotificationRead").mockImplementation(async () => {
      isRead = true;
      return undefined as never;
    });
    const user = userEvent.setup();

    renderWithQueryClient(<NotificationsMenu />);
    await waitFor(() => expect(listNotifications).toHaveBeenCalledTimes(1));

    await user.click(screen.getByRole("button", { name: /通知/ }));
    await user.click(
      screen.getByRole("button", { name: i18n.t("shell:notifications.filterUnread") }),
    );

    const rowButton = await screen.findByRole("button", { name: /Maintenance window/ });
    expect(rowButton).toHaveAttribute("aria-expanded", "false");

    await user.click(rowButton);
    await waitFor(() =>
      expect(markRead).toHaveBeenCalledWith({ path: { notification: "ntf_long" } }),
    );
    await waitFor(() =>
      expect(
        screen.getByRole("button", { name: i18n.t("shell:notifications.markAllRead") }),
      ).toBeDisabled(),
    );

    expect(rowButton).toBeVisible();
    expect(rowButton).toHaveAttribute("aria-expanded", "true");
    expect(rowButton).toHaveFocus();
    expect(screen.getByText(longBody)).not.toHaveClass("line-clamp-2");

    await user.click(rowButton);
    expect(await screen.findByText(i18n.t("shell:notifications.emptyUnread"))).toBeVisible();
    expect(markRead).toHaveBeenCalledTimes(1);
  });

  it("clears expanded state when the notifications popover closes", async () => {
    vi.spyOn(api.me, "get").mockResolvedValue({
      user: { id: "usr_1", email: "a@example.com", name: "A", is_super_admin: false },
      tenants: [],
    } as never);
    vi.spyOn(api.me, "listMyNotifications").mockResolvedValue({
      items: [
        {
          id: "ntf_read",
          type: "info",
          title: "Release notes",
          body: "Long release notes body",
          data: {},
          read_at: "2026-10-20T09:00:00Z",
          created_at: "2026-10-20T08:00:00Z",
        },
      ],
      unread_count: 0,
    });
    const user = userEvent.setup();

    renderWithQueryClient(<NotificationsMenu />);
    const trigger = screen.getByRole("button", { name: /通知/ });
    await user.click(trigger);

    const row = await screen.findByRole("button", { name: /Release notes/ });
    expect(row).toHaveAttribute("aria-expanded", "false");
    await user.click(row);
    expect(row).toHaveAttribute("aria-expanded", "true");

    await user.keyboard("{Escape}");
    await user.click(trigger);
    const reopenedRow = await screen.findByRole("button", { name: /Release notes/ });
    expect(reopenedRow).toHaveAttribute("aria-expanded", "false");
  });

  it("defers popover list work while closed and resolves links accurately against large tenant maps when opened", async () => {
    const tenants: TenantMembership[] = Array.from({ length: 2000 }, (_, i) => ({
      id: `tnt_${i}`,
      slug: `tenant-${i}`,
      name: `Tenant ${i}`,
      status: "active",
      role: i === 1999 ? "tenant_admin" : "member",
      manages_projects: i === 1500,
    }));
    vi.spyOn(api.me, "get").mockResolvedValue({
      user: { id: "usr_1", email: "a@example.com", name: "A", is_super_admin: false },
      tenants,
    } as never);
    vi.spyOn(api.me, "listMyNotifications").mockResolvedValue({
      items: [
        {
          id: "ntf_admin_tail",
          tenant_id: "tnt_1999",
          type: "egress.request.created",
          title: "Tail admin egress",
          body: "Needs review",
          data: {},
          created_at: "2026-10-20T09:00:00Z",
        },
        {
          id: "ntf_project_admin",
          tenant_id: "tnt_1500",
          type: "instance.ready",
          title: "Project admin instance",
          body: "Instance running",
          data: { instance_id: "ins_1500" },
          created_at: "2026-10-20T08:30:00Z",
        },
        {
          id: "ntf_member_no_link",
          tenant_id: "tnt_1998",
          type: "egress.request.created",
          title: "Member non-linkable notice",
          body: "No admin permission",
          data: {},
          created_at: "2026-10-20T08:00:00Z",
        },
      ],
      unread_count: 150,
    });
    const user = userEvent.setup();

    renderWithQueryClient(<NotificationsMenu />);
    const trigger = await screen.findByRole("button", { name: /150 条未读/ });
    expect(trigger).toHaveTextContent("99+");
    expect(screen.queryByText("Tail admin egress")).toBeNull();

    await user.click(trigger);
    expect(await screen.findByRole("link", { name: /Tail admin egress/ })).toBeVisible();
    expect(screen.getByRole("link", { name: /Project admin instance/ })).toBeVisible();
    expect(screen.getByRole("button", { name: /Member non-linkable notice/ })).toBeVisible();
  });

  it("keeps the parent shell and bell trigger mounted when NotificationsMenuContent chunk fails and recovers on retry", async () => {
    vi.spyOn(api.me, "get").mockResolvedValue({
      user: { id: "usr_1", email: "a@example.com", name: "A", is_super_admin: false },
      tenants: [],
    } as never);
    vi.spyOn(api.me, "listMyNotifications").mockResolvedValue({
      items: [
        {
          id: "ntf_retry",
          type: "info",
          title: "Recovered notification",
          body: "Loaded after retry",
          data: {},
          created_at: "2026-10-20T08:00:00Z",
        },
      ],
      unread_count: 2,
    });
    let shouldFail = true;
    setNotificationsMenuContentLoaderForTest(async () => {
      if (shouldFail) {
        throw new Error("notifications chunk offline");
      }
      const mod = await import("~/features/notifications/components/NotificationsMenuContent");
      return { default: mod.NotificationsMenuContent };
    });

    const user = userEvent.setup();
    renderWithQueryClient(
      <div>
        <div data-testid="shell-header">Shell Header</div>
        <NotificationsMenu />
      </div>,
    );

    const trigger = await screen.findByRole("button", { name: /2 条未读/ });
    expect(trigger).toHaveTextContent("2");
    await user.click(trigger);

    const retryButton = await screen.findByRole("button", { name: i18n.t("common:actions.retry") });
    expect(retryButton).toBeVisible();
    expect(screen.getByTestId("shell-header")).toBeVisible();
    expect(trigger).toBeVisible();

    shouldFail = false;
    await user.click(retryButton);
    expect(await screen.findByText("Recovered notification")).toBeVisible();
    expect(screen.getByTestId("shell-header")).toBeVisible();
  });
});

describe("buildTenantMembershipMap & createNotificationTenantResolvers", () => {
  it("handles undefined, empty, and duplicate tenant IDs with first-match semantics", () => {
    expect(buildTenantMembershipMap(undefined).size).toBe(0);
    expect(buildTenantMembershipMap([]).size).toBe(0);

    const dup: TenantMembership[] = [
      {
        id: "tnt_dup",
        slug: "first-slug",
        name: "First",
        status: "active",
        role: "tenant_admin",
      },
      {
        id: "tnt_dup",
        slug: "second-slug",
        name: "Second",
        status: "active",
        role: "member",
      },
    ];
    const map = buildTenantMembershipMap(dup);
    expect(map.size).toBe(1);
    expect(map.get("tnt_dup")?.slug).toBe("first-slug");
    expect(map.get("tnt_dup")?.role).toBe("tenant_admin");
  });

  it.each([
    {
      name: "super admin on unlisted currentTenant",
      isSuperAdmin: true,
      tenantId: "tnt_current",
      expectedSlug: "current-slug",
      expectedManage: true,
      expectedImages: true,
    },
    {
      name: "tenant admin in 5000-tenant map",
      isSuperAdmin: false,
      tenantId: "tnt_0",
      expectedSlug: "slug-0",
      expectedManage: true,
      expectedImages: true,
    },
    {
      name: "project-managing member in 5000-tenant map",
      isSuperAdmin: false,
      tenantId: "tnt_4998",
      expectedSlug: "slug-4998",
      expectedManage: false,
      expectedImages: true,
    },
    {
      name: "regular member in 5000-tenant map",
      isSuperAdmin: false,
      tenantId: "tnt_4999",
      expectedSlug: "slug-4999",
      expectedManage: false,
      expectedImages: false,
    },
    {
      name: "unknown tenant ID",
      isSuperAdmin: false,
      tenantId: "tnt_missing",
      expectedSlug: undefined,
      expectedManage: false,
      expectedImages: false,
    },
  ])(
    "resolves $name accurately via O(1) map lookup",
    ({ isSuperAdmin, tenantId, expectedSlug, expectedManage, expectedImages }) => {
      const tenants: TenantMembership[] = Array.from({ length: 5000 }, (_, i) => ({
        id: `tnt_${i}`,
        slug: `slug-${i}`,
        name: `Tenant ${i}`,
        status: "active",
        role: i === 0 ? "tenant_admin" : "member",
        manages_projects: i === 4998,
      }));
      const map = buildTenantMembershipMap(tenants);
      const resolvers = createNotificationTenantResolvers(
        map,
        { id: "tnt_current", slug: "current-slug" },
        isSuperAdmin,
      );
      expect(resolvers.resolveSlug(tenantId)).toBe(expectedSlug);
      expect(resolvers.canManageTenant(tenantId)).toBe(expectedManage);
      expect(resolvers.canViewCustomImages(tenantId)).toBe(expectedImages);
    },
  );
});
