import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { PolicyApplication } from "~/features/agents/components/PolicyApplication";
import { T3PolicyPreviewSheet } from "~/features/agents/components/T3PolicyPreviewSheet";
import { i18n } from "~/i18n";
import { renderWithQueryClient } from "~/test/render";

vi.mock("~/features/access/useCan", () => ({
  useCan: () => true,
}));

afterEach(() => {
  vi.restoreAllMocks();
});

describe("T3PolicyPreviewSheet & PolicyApplication bounds", () => {
  it("bounds large policy.json previews to 16KB/250 lines while Copy JSON copies the full JSON", async () => {
    const bigPolicy = {
      schemaVersion: 1,
      mcpServers: Object.fromEntries(
        Array.from({ length: 400 }, (_, i) => [
          `server_${i}`,
          { url: `https://mcp-${i}.example.com/sse`, transport: "streamable-http" },
        ]),
      ),
    };
    const expectedFull = JSON.stringify(bigPolicy, null, 2);
    expect(expectedFull.length).toBeGreaterThan(16 * 1024);

    vi.spyOn(api.instances, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.agents, "previewTenantT3Policy").mockResolvedValue({
      scope: "template",
      policy_json: bigPolicy,
      effective_digest: "sha256_big",
      desired_mcp_limitations: [],
      restart_required: false,
      locked_settings: [],
    } as never);

    const user = userEvent.setup();
    const writeText = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue(undefined);
    renderWithQueryClient(
      <T3PolicyPreviewSheet
        tenant="acme"
        open
        onOpenChange={() => {}}
        hasUnsavedChanges={false}
        draftValid
      />,
    );

    const pre = await screen.findByTestId("t3-policy-preview-json");
    const previewText = pre.textContent ?? "";
    expect(previewText.length).toBeLessThanOrEqual(16 * 1024);
    expect(previewText.split("\n").length).toBeLessThanOrEqual(250);
    expect(previewText.length).toBeLessThan(expectedFull.length);

    await user.click(screen.getByRole("button", { name: i18n.t("agents:t3Policy.preview.copy") }));
    await waitFor(() => expect(writeText).toHaveBeenCalledWith(expectedFull));

    await user.click(
      screen.getByRole("button", { name: i18n.t("agents:t3Policy.preview.showFullJson") }),
    );
    expect(pre.textContent).toBe(expectedFull);

    await user.click(
      screen.getByRole("button", { name: i18n.t("agents:t3Policy.preview.showPreviewJson") }),
    );
    expect(pre.textContent).toBe(previewText);
  });

  it("windows PolicyApplication LimitationList above 50 items via useRowWindow", () => {
    const limitations = Array.from({ length: 150 }, (_, i) => ({
      name: `mcp-${i}`,
      driver: "claudeAgent",
      reason: "tool_filter_unsupported",
    }));

    const { container } = renderWithQueryClient(
      <PolicyApplication receipt={{ state: "loaded", mcp_limitations: limitations }} />,
    );

    const renderedItems = container.querySelectorAll("li");
    expect(renderedItems.length).toBeGreaterThan(0);
    expect(renderedItems.length).toBeLessThan(40);
  });
});
