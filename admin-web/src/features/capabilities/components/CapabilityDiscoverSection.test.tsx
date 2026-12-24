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

  it("lists plugin items with category badge and imports them as optional pending_review", async () => {
    listMarketplace.mockResolvedValueOnce({
      items: [
        {
          id: "plugin:acme/review-bot",
          kind: "plugin",
          suggested_name: "review-bot",
          title: "Review Bot",
          description: "Automated review plugin",
          category: "workflow",
          installed: true,
        },
      ],
      categories: ["workflow", "development"],
      total: 1,
      counts: { mcp: 0, skill: 0, plugin: 1 },
    });
    installMarketplaceItem.mockResolvedValueOnce({
      kind: "plugin",
      resource_id: "plg_01",
      name: "review-bot",
      status: "pending_review",
    });

    renderSection("plugin");

    expect(await screen.findByText("Review Bot")).toBeInTheDocument();
    expect(screen.getByText("workflow")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: /^再次安装$|^Install again$/ }));
    fireEvent.click(await screen.findByRole("button", { name: /确认安装|^Install$/ }));

    await waitFor(() => {
      expect(installMarketplaceItem).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        body: {
          id: "plugin:acme/review-bot",
          scope: "tenant",
          name: "review-bot",
          mode: "optional",
        },
      });
    });
  });
});
