import "~/i18n";
import { fillInput } from "~/test/render";

import type { components } from "@opengent/sdk";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { McpDisabledToolsField } from "~/features/capabilities/components/McpDisabledToolsField";
import { i18n } from "~/i18n";

type Tool = components["schemas"]["McpServerTool"];

function makeTools(count: number): Tool[] {
  return Array.from({ length: count }, (_, i) => ({
    name: `tool_${String(i).padStart(4, "0")}`,
    description: i % 2 === 0 ? `Runs operation ${i}` : undefined,
  }));
}

function Harness({
  initialTools,
  initialDisabled = "",
  truncated = false,
}: {
  initialTools: Tool[] | null;
  initialDisabled?: string;
  truncated?: boolean;
}) {
  const [disabledText, setDisabledText] = useState(initialDisabled);
  const [discoveredTools, setDiscoveredTools] = useState<Tool[] | null>(initialTools);
  const [discovering, setDiscovering] = useState(false);
  const [isTruncated, setIsTruncated] = useState(truncated);

  return (
    <McpDisabledToolsField
      tenant="acme"
      initial={{
        id: "mcp_1",
        scope: "tenant",
        name: "linear",
        description: "",
        kind: "remote",
        delivery_mode: "gateway",
        remote: { url: "https://mcp.linear.app/mcp", transport: "streamable_http", headers: [] },
        applicable_agents: [],
        status: "active",
        mode: "default",
        config_version: 1,
        created_by: "usr_1",
        created_at: "",
        updated_at: "",
      }}
      disabledToolsText={disabledText}
      onDisabledToolsTextChange={setDisabledText}
      discoveringTools={discovering}
      onDiscoveringToolsChange={setDiscovering}
      discoveredTools={discoveredTools}
      onDiscoveredToolsChange={setDiscoveredTools}
      discoveredTruncated={isTruncated}
      onDiscoveredTruncatedChange={setIsTruncated}
      onError={vi.fn()}
    />
  );
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe("McpDisabledToolsField", () => {
  it("handles null and empty discovered tool lists without showing the filter input", () => {
    const { rerender } = render(<Harness initialTools={null} />);
    expect(screen.queryByPlaceholderText(i18n.t("common:search.placeholderGeneric"))).toBeNull();
    expect(screen.queryByText(i18n.t("capabilities:mcp.disabledTools.discoveredEmpty"))).toBeNull();

    rerender(<Harness key="empty" initialTools={[]} />);
    expect(
      screen.getByText(i18n.t("capabilities:mcp.disabledTools.discoveredEmpty")),
    ).toBeVisible();
    expect(screen.queryByPlaceholderText(i18n.t("common:search.placeholderGeneric"))).toBeNull();
  });

  it.each([
    { count: 1, expectFilter: false, expectVirtualized: false },
    { count: 8, expectFilter: false, expectVirtualized: false },
    { count: 9, expectFilter: true, expectVirtualized: false },
    { count: 40, expectFilter: true, expectVirtualized: false },
    { count: 41, expectFilter: true, expectVirtualized: true },
    { count: 2000, expectFilter: true, expectVirtualized: true },
  ])(
    "respects filter and virtualization thresholds at N=$count",
    ({ count, expectFilter, expectVirtualized }) => {
      const { container } = render(<Harness initialTools={makeTools(count)} />);
      const filterInput = screen.queryByPlaceholderText(i18n.t("common:search.placeholderGeneric"));
      expect(Boolean(filterInput)).toBe(expectFilter);

      const checkboxes = screen.getAllByRole("checkbox");
      const spacers = container.querySelectorAll('.overflow-y-auto > div[aria-hidden="true"]');
      if (expectVirtualized) {
        expect(checkboxes.length).toBeLessThan(25);
        expect(spacers.length).toBeGreaterThanOrEqual(1);
      } else {
        expect(checkboxes).toHaveLength(count);
        expect(spacers).toHaveLength(0);
      }
    },
  );

  it("syncs checkboxes with hoisted disabledSet, supports keyboard Space toggle, and scrolls virtual window", async () => {
    const user = userEvent.setup();
    const { container } = render(
      <Harness
        initialTools={makeTools(1500)}
        initialDisabled={"tool_0000, tool_0002，tool_0500\ntool_0000"}
      />,
    );

    const firstBox = screen.getByRole("checkbox", { name: /tool_0000/ });
    const secondBox = screen.getByRole("checkbox", { name: /tool_0001/ });
    const thirdBox = screen.getByRole("checkbox", { name: /tool_0002/ });
    expect(firstBox).not.toBeChecked();
    expect(secondBox).toBeChecked();
    expect(thirdBox).not.toBeChecked();

    firstBox.focus();
    await user.keyboard(" ");
    expect(firstBox).toBeChecked();
    const textarea = screen.getByLabelText(
      i18n.t("capabilities:mcp.disabledTools.label"),
    ) as HTMLTextAreaElement;
    expect(textarea.value.split("\n")).toEqual(["tool_0002", "tool_0500"]);

    await user.click(secondBox);
    expect(secondBox).not.toBeChecked();
    expect(textarea.value.split("\n")).toContain("tool_0001");

    const scroller = container.querySelector(".overflow-y-auto") as HTMLDivElement;
    expect(scroller).not.toBeNull();
    scroller.scrollTop = 500 * 48;
    fireEvent.scroll(scroller);

    const tool500 = await screen.findByRole("checkbox", { name: /tool_0500/ });
    expect(tool500).not.toBeChecked();
    await user.click(tool500);
    expect(tool500).toBeChecked();
    expect(scroller.scrollTop).toBe(500 * 48);
  });

  it("filters large discovered tool lists, shows no-match state, and resets scroll on filter change", async () => {
    const user = userEvent.setup();
    const { container } = render(<Harness initialTools={makeTools(1000)} />);

    const scroller = container.querySelector(".overflow-y-auto") as HTMLDivElement;
    scroller.scrollTop = 400 * 48;
    fireEvent.scroll(scroller);
    await screen.findByText("tool_0400");

    const filterInput = screen.getByPlaceholderText(i18n.t("common:search.placeholderGeneric"));
    await fillInput(user, filterInput, "tool_0999");
    expect(await screen.findByRole("checkbox", { name: /tool_0999/ })).toBeChecked();
    expect(screen.queryByText("tool_0400")).toBeNull();

    await user.clear(filterInput);
    await fillInput(user, filterInput, "nonexistent_tool_xyz");
    expect(await screen.findByText(i18n.t("common:table.noMatch"))).toBeVisible();

    await user.clear(filterInput);
    expect(await screen.findByText("tool_0000")).toBeVisible();
  });

  it("discovers remote MCP tools via API and renders virtualized results", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.mcpServers, "test").mockResolvedValue({
      ok: true,
      transport: "streamable_http",
      status_code: 200,
      latency_ms: 15,
      checked_at: "2026-12-30T00:00:00Z",
      tools: makeTools(120),
      tools_truncated: false,
    });

    render(<Harness initialTools={null} />);
    await user.click(
      screen.getByRole("button", { name: i18n.t("capabilities:mcp.disabledTools.discoverAction") }),
    );

    expect(
      await screen.findByText(
        i18n.t("capabilities:mcp.disabledTools.discoveredSummary", { count: 120 }),
      ),
    ).toBeVisible();
    await waitFor(() => expect(screen.getAllByRole("checkbox").length).toBeLessThan(25));
  });

  it("preserves scrollTop and reaches the last row when wrapped descriptions exceed estimated height", async () => {
    const user = userEvent.setup();
    const longTools: Tool[] = Array.from({ length: 200 }, (_, i) => ({
      name: `tool_${String(i).padStart(4, "0")}`,
      description: `Detailed multi-line description for operation ${i} explaining arguments and remote side effects`,
    }));
    const { container } = render(<Harness initialTools={longTools} />);

    const scroller = container.querySelector(".overflow-y-auto") as HTMLDivElement;
    Object.defineProperty(scroller, "clientHeight", { configurable: true, value: 192 });
    Object.defineProperty(scroller, "scrollHeight", { configurable: true, value: 14000 });

    const realBottom = 14000 - 192;
    scroller.scrollTop = realBottom;
    fireEvent.scroll(scroller);

    const lastBox = await screen.findByRole("checkbox", { name: /tool_0199/ });
    expect(scroller.scrollTop).toBe(realBottom);
    const lastItem = lastBox.closest('[role="listitem"]');
    expect(lastItem?.getAttribute("aria-setsize")).toBe("200");
    expect(lastItem?.getAttribute("aria-posinset")).toBe("200");

    await user.click(lastBox);
    expect(lastBox).not.toBeChecked();
    expect(scroller.scrollTop).toBe(realBottom);

    scroller.scrollTop = 15000;
    fireEvent.scroll(scroller);
    await waitFor(() => expect(scroller.scrollTop).toBe(realBottom));
  });

  it("exposes listitem ARIA positions and navigates off-window items via keyboard", async () => {
    const user = userEvent.setup();
    render(<Harness initialTools={makeTools(200)} />);

    const list = screen.getByRole("list", {
      name: i18n.t("capabilities:mcp.disabledTools.discoveredSummary", { count: 200 }),
    });
    const initialItems = list.querySelectorAll('[role="listitem"]');
    expect(initialItems.length).toBeGreaterThan(0);
    expect(initialItems.length).toBeLessThan(25);
    expect(initialItems[0]?.getAttribute("aria-setsize")).toBe("200");
    expect(initialItems[0]?.getAttribute("aria-posinset")).toBe("1");
    expect(screen.queryByRole("checkbox", { name: /tool_0199/ })).toBeNull();
    expect(screen.queryByRole("checkbox", { name: /tool_0013/ })).toBeNull();

    const firstBox = screen.getByRole("checkbox", { name: /tool_0000/ });
    firstBox.focus();

    await user.keyboard("{End}");
    const lastBox = await screen.findByRole("checkbox", { name: /tool_0199/ });
    await waitFor(() => expect(lastBox).toHaveFocus());
    expect(lastBox.closest('[role="listitem"]')?.getAttribute("aria-posinset")).toBe("200");

    await user.keyboard("{ArrowUp}");
    await waitFor(() => expect(screen.getByRole("checkbox", { name: /tool_0198/ })).toHaveFocus());

    await user.keyboard("{Home}");
    const topBox = await screen.findByRole("checkbox", { name: /tool_0000/ });
    await waitFor(() => expect(topBox).toHaveFocus());

    await user.keyboard("{ArrowDown}");
    await waitFor(() => expect(screen.getByRole("checkbox", { name: /tool_0001/ })).toHaveFocus());

    for (let step = 0; step < 3; step += 1) {
      await user.keyboard("{PageDown}");
    }
    const box13 = await screen.findByRole("checkbox", { name: /tool_0013/ });
    await waitFor(() => expect(box13).toHaveFocus());
    expect(box13.closest('[role="listitem"]')?.getAttribute("aria-posinset")).toBe("14");

    await user.keyboard("{PageUp}");
    const box9 = await screen.findByRole("checkbox", { name: /tool_0009/ });
    await waitFor(() => expect(box9).toHaveFocus());

    await user.keyboard(" ");
    expect(box9).not.toBeChecked();
  });
});
