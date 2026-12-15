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

    const validIntegrity = `sha512-${"A".repeat(86)}==`;
    await user.click(screen.getByRole("button", { name: "添加 CLI 覆盖" }));
    const dialog = await screen.findByRole("dialog");
    await user.type(within(dialog).getByLabelText("版本"), "2.5.0");
    await user.type(within(dialog).getByLabelText("npm 规格"), "@anthropic-ai/claude-code@2.5.0");
    await user.type(within(dialog).getByLabelText("integrity"), "sha512-bad");
    expect(within(dialog).getByText(/integrity 必须是 sha512/)).toBeVisible();
    await user.clear(within(dialog).getByLabelText("integrity"));
    await user.type(within(dialog).getByLabelText("integrity"), validIntegrity);
    await user.click(within(dialog).getByRole("button", { name: "添加" }));

    await waitFor(() =>
      expect(createSpy).toHaveBeenCalledWith({
        body: {
          driver: "claudeAgent",
          version: "2.5.0",
          packages: {
            npm: "@anthropic-ai/claude-code@2.5.0",
            integrity: validIntegrity,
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

  it("uses the agent's npm package from the API and forces binary when it has none", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.platform, "listRuntimeCliOverrides").mockResolvedValue({ items: [] });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { unmount } = render(
      <QueryClientProvider client={client}>
        <RuntimeCliOverridesSection filterDriver="codex" npmPackage="@openai/codex" />
      </QueryClientProvider>,
    );
    await user.click(await screen.findByRole("button", { name: "添加 CLI 覆盖" }));
    let dialog = await screen.findByRole("dialog");
    await user.type(within(dialog).getByLabelText("版本"), "1.0.0");
    await user.type(within(dialog).getByLabelText("npm 规格"), "@other/pkg@1.0.0");
    expect(within(dialog).getByText(/npm 规格必须是条目的包名/)).toBeVisible();
    unmount();

    const createSpy = vi
      .spyOn(api.platform, "createRuntimeCliOverride")
      .mockResolvedValue({ id: "clo_agy" } as never);
    render(
      <QueryClientProvider client={client}>
        <RuntimeCliOverridesSection filterDriver="antigravity" npmPackage={null} />
      </QueryClientProvider>,
    );
    await user.click(await screen.findByRole("button", { name: "添加 CLI 覆盖" }));
    dialog = await screen.findByRole("dialog");
    expect(within(dialog).queryByLabelText("npm 规格")).toBeNull();
    expect(within(dialog).getByText("该驱动仅支持二进制分发包。")).toBeVisible();

    const sha512 = "b".repeat(128);
    const url =
      "https://storage.googleapis.com/antigravity-public/antigravity-cli/1.5.28-100/linux-x64/cli_linux_x64.tar.gz";
    await user.type(within(dialog).getByLabelText("版本"), "1.5.28");
    await user.type(within(dialog).getByLabelText("linux-x64 下载地址"), url);
    await user.type(
      within(dialog).getByLabelText("linux-x64 校验摘要（SHA-256 / SHA-512）"),
      sha512,
    );
    await user.type(within(dialog).getByLabelText("linux-x64 命令路径"), "antigravity");
    await user.click(within(dialog).getByRole("button", { name: "添加" }));
    await waitFor(() =>
      expect(createSpy).toHaveBeenCalledWith({
        body: {
          driver: "antigravity",
          version: "1.5.28",
          packages: {
            binary: {
              "linux-x64": { url, sha512, command: "antigravity" },
            },
          },
        },
      }),
    );
  });
});
