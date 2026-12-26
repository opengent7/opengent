import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";

import { CapabilityDiscoverSection } from "~/features/capabilities/components/CapabilityDiscoverSection";
import "~/i18n";

vi.mock("~/features/access/useCan", () => ({
  useCan: () => false,
}));

const { listMarketplace, installMarketplaceItem, listSecrets } = vi.hoisted(() => ({
  listMarketplace: vi.fn(),
  installMarketplaceItem: vi.fn(),
  listSecrets: vi.fn(),
}));

vi.mock("~/api/client", () => ({
  api: {
    capabilities: {
      listMarketplace,
      installMarketplaceItem,
    },
    secrets: {
      list: listSecrets,
    },
  },
}));

function renderSection(kind: "skill" | "mcp" | "plugin") {
  const qc = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  return render(
    <QueryClientProvider client={qc}>
      <CapabilityDiscoverSection tenant="acme" kind={kind} />
    </QueryClientProvider>,
  );
}

beforeEach(() => {
  vi.clearAllMocks();
  listSecrets.mockResolvedValue({
    items: [{ id: "sec_1", name: "CONTEXT7_KEY", type: "env" }],
  });
  listMarketplace.mockResolvedValue({
    items: [
      {
        id: "mcp:io.github.upstash/context7",
        kind: "mcp",
        suggested_name: "context7",
        title: "Context7",
        description: "Up-to-date docs for AI coding agents",
        category: "remote",
        stars: 12000,
        mcp_remote: {
          url: "https://mcp.context7.com/mcp",
          transport: "streamable_http",
          headers: [],
        },
        installed: false,
      },
    ],
    next_page_token: "page-2",
    categories: ["remote", "stdio"],
    total: 1,
    counts: { mcp: 420, skill: 772, plugin: 304 },
  });
  installMarketplaceItem.mockResolvedValue({
    kind: "mcp",
    resource_id: "mcp_01",
    name: "context7",
    status: "active",
  });
});

afterEach(() => {
  cleanup();
});

describe("CapabilityDiscoverSection", () => {
  it("lists MCP marketplace items and installs a remote MCP via gateway mode", async () => {
    renderSection("mcp");

    expect(await screen.findByText("Context7")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: /^安装$|^Install$/ }));

    const submit = await screen.findByRole("button", { name: /确认安装|^Install$/ });
    const name = screen.getByDisplayValue("context7");
    fireEvent.change(name, { target: { value: "1".repeat(64) } });
    expect(screen.getByText(/T3.*48.*t3-code-direct/)).toBeVisible();
    expect(submit).toBeEnabled();
    fireEvent.change(name, { target: { value: "context7" } });
    expect(screen.queryByText(/T3.*48.*t3-code-direct/)).toBeNull();
    fireEvent.click(submit);

    await waitFor(() => {
      expect(installMarketplaceItem).toHaveBeenCalledTimes(1);
    });
    expect(installMarketplaceItem).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      body: {
        id: "mcp:io.github.upstash/context7",
        scope: "tenant",
        name: "context7",
        mode: "default",
        mcp_transport: "remote",
        delivery_mode: "gateway",
      },
    });
  });
});

it("ignores a second Next click while the previous marketplace page is visible", async () => {
  renderSection("mcp");
  await screen.findByText("Context7");
  listMarketplace.mockImplementationOnce(() => new Promise(() => {}));
  const next = screen.getByRole("button", { name: /下一页|Next/ });
  fireEvent.click(next);
  expect(next).toBeDisabled();
  fireEvent.click(next);
  expect(listMarketplace).toHaveBeenCalledTimes(2);
  fireEvent.click(screen.getByRole("button", { name: /上一页|Previous/ }));
  expect(screen.getByRole("button", { name: /上一页|Previous/ })).toBeDisabled();
});
