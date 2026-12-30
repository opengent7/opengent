import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

vi.mock("@tanstack/react-router", () => ({
  useNavigate: () => vi.fn(),
}));

vi.mock("~/features/access/useCan", () => ({
  useCan: () => true,
}));

vi.mock("~/features/capabilities/components/SkillScanPolicyBar", () => ({
  SkillScanPolicyBar: () => <div data-testid="skill-scan-policy">Skill Policy</div>,
}));

vi.mock("~/features/capabilities/components/CapabilityTables", () => ({
  SkillsTable: () => <div data-testid="skills-table">Skills Table</div>,
  McpTable: () => <div data-testid="mcp-table">MCP Table</div>,
  PluginsTable: () => <div data-testid="plugins-table">Plugins Table</div>,
  InstructionsTable: () => <div data-testid="instructions-table">Instructions Table</div>,
  SubagentsTable: () => <div data-testid="subagents-table">Subagents Table</div>,
}));

import {
  clearLazyChunkCacheForTest,
  setLazyChunkInterceptorForTest,
} from "~/components/LazyChunkBoundary";
import { CapabilitiesPage } from "~/features/capabilities/components/CapabilitiesPage";

afterEach(() => {
  setLazyChunkInterceptorForTest(null);
  clearLazyChunkCacheForTest();
  vi.restoreAllMocks();
});

describe("CapabilitiesPage lazy section failure recovery", () => {
  it("keeps skills table and tabs intact when CapabilityDiscoverSection chunk fails and recovers on Retry", async () => {
    let attempt = 0;
    setLazyChunkInterceptorForTest(() => {
      attempt += 1;
      if (attempt === 1) {
        return Promise.reject(new TypeError("Failed to fetch CapabilityDiscoverSection chunk"));
      }
      return Promise.resolve({
        default: () => <div data-testid="discover-loaded">Discover Ready</div>,
      } as never);
    });

    const user = userEvent.setup();
    render(<CapabilitiesPage tenant="acme" tab="skills" />);

    expect(await screen.findByRole("alert")).toBeVisible();
    expect(screen.getByTestId("skill-scan-policy")).toBeVisible();
    expect(screen.getByTestId("skills-table")).toBeVisible();

    await user.click(screen.getByRole("button", { name: /重试|Retry/ }));
    expect(await screen.findByTestId("discover-loaded")).toBeVisible();
    expect(attempt).toBe(2);
  });

  it("keeps MCP table intact when lazy MCP sections fail and recovers on online event", async () => {
    let failLoads = true;
    let calls = 0;
    setLazyChunkInterceptorForTest(() => {
      calls += 1;
      if (failLoads) {
        return Promise.reject(new Error("Network offline"));
      }
      return Promise.resolve({
        default: () => <div data-testid="mcp-lazy-loaded">MCP Lazy Section</div>,
      } as never);
    });

    render(<CapabilitiesPage tenant="acme" tab="mcp" />);

    const alerts = await screen.findAllByRole("alert");
    expect(alerts).toHaveLength(2);
    expect(screen.getByTestId("mcp-table")).toBeVisible();

    failLoads = false;
    act(() => {
      window.dispatchEvent(new Event("online"));
    });

    const loaded = await screen.findAllByTestId("mcp-lazy-loaded");
    expect(loaded).toHaveLength(2);
    expect(calls).toBe(4);
  });
});
