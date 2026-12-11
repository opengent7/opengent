import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { MySessionsPage } from "~/features/auth/components/MySessionsPage";
import "~/i18n";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MySessionsPage />
    </QueryClientProvider>,
  );
}

describe("MySessionsPage", () => {
  it("lists active sessions, marks current device, and revokes another device with confirmation", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.me, "listMySessions").mockResolvedValue({
      items: [
        {
          id: "ses_cur",
          device: "MacBook Pro",
          ip: "192.0.2.1",
          user_agent: "Mozilla/5.0",
          created_at: "2026-10-10T08:00:00Z",
          last_used_at: "2026-10-10T09:00:00Z",
          expires_at: "2026-11-10T08:00:00Z",
          current: true,
        },
        {
          id: "ses_other",
          device: "Linux CLI",
          ip: "198.51.100.7",
          user_agent: "ogctl/1.0",
          created_at: "2026-10-09T08:00:00Z",
          last_used_at: "2026-10-09T10:00:00Z",
          expires_at: "2026-11-09T08:00:00Z",
          current: false,
        },
      ],
    });
    const revokeSpy = vi.spyOn(api.me, "revokeMySession").mockResolvedValue(undefined);

    renderPage();

    const curRow = await screen.findByRole("row", { name: /MacBook Pro/ });
    expect(within(curRow).getByText("当前设备")).toBeVisible();
    expect(within(curRow).queryByRole("button", { name: "注销设备" })).toBeNull();

    const otherRow = screen.getByRole("row", { name: /Linux CLI/ });
    await user.click(within(otherRow).getByRole("button", { name: "注销设备" }));

    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent("Linux CLI");
    await user.click(within(dialog).getByRole("button", { name: "注销设备" }));

    await waitFor(() => expect(revokeSpy).toHaveBeenCalledWith({ path: { session: "ses_other" } }));
  });
});
