import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { RuntimeCliOverridesSection } from "~/features/platform/components/RuntimeCliOverridesSection";
import "~/i18n";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

function renderSection() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <RuntimeCliOverridesSection />
    </QueryClientProvider>,
  );
}

describe("RuntimeCliOverridesSection", () => {
  it("lists overrides and creates a new npm CLI override", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.platform, "listRuntimeCliOverrides").mockResolvedValue({
      items: [
        {
          id: "clo_1",
          driver: "opencode",
          key: "opencode",
          bin: "opencode",
          version: "2.4.7",
          packages: { npm: "opencode-ai@2.4.7", integrity: "sha512-abc" },
          status: "published",
          created_at: "2026-10-10T08:00:00Z",
          updated_at: "2026-10-10T08:00:00Z",
        },
      ],
    });
    const createSpy = vi
      .spyOn(api.platform, "createRuntimeCliOverride")
      .mockResolvedValue({ id: "clo_2" } as never);

    renderSection();

    expect(await screen.findByText("opencode-ai@2.4.7")).toBeVisible();

    await user.click(screen.getByRole("button", { name: "添加 CLI 覆盖" }));
    const dialog = await screen.findByRole("dialog");
    await user.type(within(dialog).getByLabelText("版本"), "2.5.0");
    await user.type(within(dialog).getByLabelText("npm 规格"), "@anthropic-ai/claude-code@2.5.0");
    await user.type(within(dialog).getByLabelText("integrity"), "sha512-deadbeef==");
    await user.click(within(dialog).getByRole("button", { name: "添加" }));

    await waitFor(() =>
      expect(createSpy).toHaveBeenCalledWith({
        body: {
          driver: "claudeAgent",
          version: "2.5.0",
          packages: {
            npm: "@anthropic-ai/claude-code@2.5.0",
            integrity: "sha512-deadbeef==",
          },
        },
      }),
    );
  });

  it("blocks and deletes an existing CLI override with confirmation", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.platform, "listRuntimeCliOverrides").mockResolvedValue({
      items: [
        {
          id: "clo_1",
          driver: "opencode",
          key: "opencode",
          bin: "opencode",
          version: "2.4.7",
          packages: { npm: "opencode-ai@2.4.7", integrity: "sha512-abc" },
          status: "published",
          created_at: "2026-10-10T08:00:00Z",
          updated_at: "2026-10-10T08:00:00Z",
        },
      ],
    });
    const blockSpy = vi
      .spyOn(api.platform, "blockRuntimeCliOverride")
      .mockResolvedValue({ id: "clo_1", status: "blocked" } as never);
    const deleteSpy = vi
      .spyOn(api.platform, "deleteRuntimeCliOverride")
      .mockResolvedValue(undefined as never);

    renderSection();
    expect(await screen.findByText("opencode-ai@2.4.7")).toBeVisible();

    await user.click(screen.getByRole("button", { name: "opencode 2.4.7 的操作" }));
    await user.click(await screen.findByRole("menuitem", { name: "拉黑" }));
    const blockDialog = await screen.findByRole("dialog");
    await user.type(within(blockDialog).getByRole("textbox"), "CVE-2026-9999");
    await user.click(within(blockDialog).getByRole("button", { name: "拉黑" }));
    await waitFor(() =>
      expect(blockSpy).toHaveBeenCalledWith({
        path: { override: "clo_1" },
        body: { reason: "CVE-2026-9999" },
      }),
    );

    await user.click(screen.getByRole("button", { name: "opencode 2.4.7 的操作" }));
    await user.click(await screen.findByRole("menuitem", { name: "删除" }));
    const delDialog = await screen.findByRole("alertdialog");
    await user.click(within(delDialog).getByRole("button", { name: "删除" }));
    await waitFor(() => expect(deleteSpy).toHaveBeenCalledWith({ path: { override: "clo_1" } }));
  });

  it("filters by driver when filterDriver is provided", async () => {
    vi.spyOn(api.platform, "listRuntimeCliOverrides").mockResolvedValue({
      items: [
        {
          id: "clo_1",
          driver: "opencode",
          key: "opencode",
          bin: "opencode",
          version: "2.4.7",
          packages: { npm: "@opencode/cli@2.4.7", integrity: "sha512-abc" },
          status: "published",
          created_at: "2026-10-10T08:00:00Z",
          updated_at: "2026-10-10T08:00:00Z",
        },
        {
          id: "clo_2",
          driver: "claudeAgent",
          key: "claude-code",
          bin: "claude",
          version: "2.1.340",
          packages: { npm: "@anthropic-ai/claude-code@2.1.340", integrity: "sha512-def" },
          status: "published",
          created_at: "2026-10-11T08:00:00Z",
          updated_at: "2026-10-11T08:00:00Z",
        },
      ],
    });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <RuntimeCliOverridesSection filterDriver="claudeAgent" />
      </QueryClientProvider>,
    );
    expect(await screen.findByText("@anthropic-ai/claude-code@2.1.340")).toBeVisible();
    expect(screen.queryByText("@opencode/cli@2.4.7")).toBeNull();
  });
});
