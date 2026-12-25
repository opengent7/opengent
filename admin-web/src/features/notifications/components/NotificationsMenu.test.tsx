import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { NotificationsMenu } from "~/features/notifications/components/NotificationsMenu";
import { i18n } from "~/i18n";
import { renderWithQueryClient } from "~/test/render";

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children }: { children?: ReactNode }) => <a href="/">{children}</a>,
}));
vi.mock("~/features/shell/context", () => ({ useCurrentTenant: () => undefined }));

afterEach(() => vi.restoreAllMocks());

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
});
