import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, beforeAll, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import { McpProxyAuditPanel } from "~/features/audit/components/McpProxyAuditPanel";

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children, to }: { children?: ReactNode; to?: string }) => (
    <a href={to ?? "/"}>{children}</a>
  ),
}));

const accessRef = vi.hoisted(() => ({ current: null as TenantAccess | null }));
vi.mock("~/features/shell/context", async (importOriginal) => ({
  ...(await importOriginal<typeof import("~/features/shell/context")>()),
  useCurrentAccess: () => accessRef.current,
}));

beforeAll(() => {
  globalThis.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
  Element.prototype.scrollIntoView ??= () => {};
});

afterEach(() => {
  vi.restoreAllMocks();
  accessRef.current = null;
});

const ADMIN: TenantAccess = {
  tenant: { id: "tnt_1", slug: "acme", name: "Acme", status: "active" },
  isSuperAdmin: false,
  tenantRole: "tenant_admin",
  viaPlatform: false,
  managedProjectIds: [],
};

describe("McpProxyAuditPanel closed-popover deferral", () => {
  it("defers mcpQuery on mount until the server filter popover opens", async () => {
    const user = userEvent.setup();
    accessRef.current = ADMIN;
    const listServers = vi.spyOn(api.mcpServers, "list").mockResolvedValue({
      items: [
        { id: "mcp_linear", name: "linear" },
        { id: "mcp_github", name: "github" },
      ],
    } as never);
    const listProxy = vi.spyOn(api.mcpServers, "listMcpProxyRequests").mockResolvedValue({
      items: [],
    } as never);
    const onSearch = vi.fn();
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });

    render(
      <QueryClientProvider client={qc}>
        <McpProxyAuditPanel tenant="acme" search={{ range: "7d" }} onSearch={onSearch} />
      </QueryClientProvider>,
    );

    await waitFor(() => expect(listProxy).toHaveBeenCalledTimes(1));
    expect(listServers).not.toHaveBeenCalled();

    await user.click(screen.getByRole("combobox", { name: "MCP Server" }));
    await waitFor(() => expect(listServers).toHaveBeenCalledTimes(1));
    await user.click(await screen.findByRole("option", { name: "linear (mcp_linear)" }));
    expect(onSearch).toHaveBeenLastCalledWith(
      expect.objectContaining({ tab: "mcp_proxy", mcp_server_id: "mcp_linear" }),
    );
  });

  it("loads mcpQuery on mount when mcp_server_id is deep-linked in URL so the friendly server name resolves", async () => {
    accessRef.current = ADMIN;
    const listServers = vi.spyOn(api.mcpServers, "list").mockResolvedValue({
      items: [{ id: "mcp_linear", name: "linear" }],
    } as never);
    vi.spyOn(api.mcpServers, "listMcpProxyRequests").mockResolvedValue({ items: [] } as never);
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });

    render(
      <QueryClientProvider client={qc}>
        <McpProxyAuditPanel
          tenant="acme"
          search={{ range: "7d", mcp_server_id: "mcp_linear" }}
          onSearch={vi.fn()}
        />
      </QueryClientProvider>,
    );

    await waitFor(() => expect(listServers).toHaveBeenCalledTimes(1));
    await waitFor(() =>
      expect(screen.getByRole("combobox", { name: /MCP Server/ })).toHaveTextContent(
        "linear (mcp_linear)",
      ),
    );
  });

  it("retries failed mcpQuery automatically when the server picker is reopened", async () => {
    const user = userEvent.setup();
    accessRef.current = ADMIN;
    const listServers = vi
      .spyOn(api.mcpServers, "list")
      .mockRejectedValueOnce(new Error("mcp list down"))
      .mockResolvedValueOnce({ items: [{ id: "mcp_linear", name: "linear" }] } as never);
    vi.spyOn(api.mcpServers, "listMcpProxyRequests").mockResolvedValue({ items: [] } as never);
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });

    render(
      <QueryClientProvider client={qc}>
        <McpProxyAuditPanel tenant="acme" search={{ range: "7d" }} onSearch={vi.fn()} />
      </QueryClientProvider>,
    );

    const trigger = screen.getByRole("combobox", { name: "MCP Server" });
    await user.click(trigger);
    await waitFor(() => expect(listServers).toHaveBeenCalledTimes(1));
    await user.keyboard("{Escape}");

    await user.click(trigger);
    await waitFor(() => expect(listServers).toHaveBeenCalledTimes(2));
    expect(await screen.findByRole("option", { name: "linear (mcp_linear)" })).toBeVisible();
  });
});
