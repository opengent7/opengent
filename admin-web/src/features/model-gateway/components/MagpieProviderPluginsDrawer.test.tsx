import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import * as access from "~/features/access/useCan";
import { MagpieProviderPluginsDrawerButton } from "~/features/model-gateway/components/MagpieProviderPluginsDrawer";
import { renderWithQueryClient } from "~/test/render";

vi.mock("~/features/access/useCan", () => ({
  useCan: vi.fn(() => true),
}));

afterEach(() => {
  vi.restoreAllMocks();
  vi.mocked(access.useCan).mockReset().mockReturnValue(true);
});

describe("MagpieProviderPluginsDrawerButton", () => {
  it("renders safe https external website links in marketplace and drops unsafe protocols", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.modelGatewayPlugins, "listModelGatewayProviderPlugins").mockResolvedValue({
      items: [],
      d129_platform_enabled: true,
      d129_tenant_enabled: true,
      d129_effective: true,
    });
    vi.spyOn(api.modelGatewayPlugins, "listModelGatewayProviderPluginCatalog").mockResolvedValue({
      remote_loaded: false,
      d129_platform_enabled: true,
      d129_tenant_enabled: true,
      d129_effective: true,
      items: [
        {
          spec: "@magpie-community/opencode-copilot-auth",
          package: "@magpie-community/opencode-copilot-auth",
          repo: "magpie-community/opencode-copilot-auth",
          name: "GitHub Copilot",
          provider_id: "github-copilot",
          description: "Copilot plugin",
          website: "https://github.com/features/copilot",
          installed: false,
          allowed: true,
        },
        {
          spec: "@magpie-community/xss",
          package: "@magpie-community/xss",
          repo: "magpie-community/xss",
          name: "Unsafe JS Plugin",
          provider_id: "xss-plugin",
          description: "Bad javascript URL",
          website: "javascript:alert(1)",
          installed: false,
          allowed: false,
        },
        {
          spec: "@magpie-community/http",
          package: "@magpie-community/http",
          repo: "magpie-community/http",
          name: "Plain HTTP Plugin",
          provider_id: "http-plugin",
          description: "Insecure http URL",
          website: "http://example.com/plugin",
          installed: false,
          allowed: false,
        },
      ],
    });

    renderWithQueryClient(<MagpieProviderPluginsDrawerButton tenant="acme" />);

    await user.click(screen.getByRole("button", { name: "Magpie 插件供应商" }));
    await user.click(await screen.findByRole("tab", { name: "社区插件市场" }));

    const copilotLink = await screen.findByRole("link", { name: "打开 GitHub Copilot 官网" });
    expect(copilotLink).toHaveAttribute("href", "https://github.com/features/copilot");
    expect(copilotLink).toHaveAttribute("target", "_blank");
    expect(copilotLink).toHaveAttribute("rel", "noopener noreferrer");

    await waitFor(() => {
      expect(screen.getByText("Unsafe JS Plugin")).toBeVisible();
      expect(screen.getByText("Plain HTTP Plugin")).toBeVisible();
    });
    expect(screen.queryByRole("link", { name: /Unsafe JS Plugin/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: /Plain HTTP Plugin/ })).not.toBeInTheDocument();
  });
});
