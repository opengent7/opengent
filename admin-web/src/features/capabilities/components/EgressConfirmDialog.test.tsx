import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { capKeys } from "~/features/capabilities/api";
import { EgressConfirmDialog } from "~/features/capabilities/components/EgressConfirmDialog";
import { renderWithQueryClient } from "~/test/render";

afterEach(() => {
  vi.restoreAllMocks();
});

async function flushAnimationFrame() {
  await act(async () => {
    await new Promise<void>((resolve) => requestAnimationFrame(() => resolve()));
  });
}

describe("EgressConfirmDialog", () => {
  it("windows 3,000 uncached domains, scrolls inside portal to the final domain, and submits exact selected domains", async () => {
    const user = userEvent.setup();
    const items = Array.from({ length: 3000 }, (_, i) => ({
      domain:
        i === 5 ? `${"very-long-subdomain-".repeat(6)}api-5.example.com` : `api-${i}.example.com`,
      port: 443,
      status: i === 2 ? ("allowed" as const) : ("missing" as const),
    }));
    vi.spyOn(api.mcpServers, "getEgress").mockResolvedValue({ items } as never);
    const allowEgress = vi.spyOn(api.mcpServers, "allowEgress").mockResolvedValue({} as never);
    const onClose = vi.fn();

    renderWithQueryClient(
      <EgressConfirmDialog tenant="acme" kind="mcp" id="mcp_1" name="demo" onClose={onClose} />,
    );

    const dialog = await screen.findByRole("dialog");
    expect(await screen.findByRole("button", { name: /2999/ })).toBeEnabled();
    const rows = dialog.querySelectorAll("li");
    expect(rows.length).toBeLessThan(60);
    expect(rows[0]).toHaveClass("h-9");

    const firstCb = screen.getByRole("checkbox", { name: "api-0.example.com:443" });
    expect(firstCb).toBeChecked();
    await user.click(firstCb);
    expect(firstCb).not.toBeChecked();
    expect(screen.getByRole("button", { name: /2998/ })).toBeEnabled();

    const list = screen.getByRole("list");
    const scroller = list.parentElement!;
    scroller.scrollTop = 3000 * 36;
    fireEvent.scroll(scroller);
    await flushAnimationFrame();

    const lastCb = await screen.findByRole("checkbox", { name: "api-2999.example.com:443" });
    expect(lastCb).toBeChecked();
    await user.click(lastCb);
    expect(lastCb).not.toBeChecked();
    expect(screen.getByRole("button", { name: /2997/ })).toBeEnabled();

    await user.click(screen.getByRole("button", { name: /2997/ }));
    await waitFor(() => expect(allowEgress).toHaveBeenCalledTimes(1));
    const submitted = allowEgress.mock.calls[0]?.[0]?.body?.domains ?? [];
    expect(submitted).toHaveLength(2997);
    expect(submitted).not.toContain("api-0.example.com");
    expect(submitted).not.toContain("api-2.example.com");
    expect(submitted).not.toContain("api-2999.example.com");
    expect(submitted).toContain("api-2998.example.com");
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("attaches scroll listener inside Base UI portal when 3,000 domains are already cached on mount", async () => {
    const user = userEvent.setup();
    const items = Array.from({ length: 3000 }, (_, i) => ({
      domain: `api-${i}.example.com`,
      port: 443,
      status: "missing" as const,
    }));
    vi.spyOn(api.mcpServers, "getEgress").mockResolvedValue({ items } as never);
    const qc = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: 60_000 } },
    });
    qc.setQueryData(capKeys.egress("acme", "mcp", "mcp_cached"), { items });

    render(
      <QueryClientProvider client={qc}>
        <EgressConfirmDialog
          tenant="acme"
          kind="mcp"
          id="mcp_cached"
          name="cached"
          onClose={vi.fn()}
        />
      </QueryClientProvider>,
    );

    const list = await screen.findByRole("list");
    expect(screen.queryByRole("checkbox", { name: "api-2999.example.com:443" })).toBeNull();

    const scroller = list.parentElement!;
    scroller.scrollTop = 3000 * 36;
    fireEvent.scroll(scroller);
    await flushAnimationFrame();

    const lastCb = await screen.findByRole("checkbox", { name: "api-2999.example.com:443" });
    await user.click(lastCb);
    expect(lastCb).not.toBeChecked();
    expect(screen.getByRole("button", { name: /2999/ })).toBeEnabled();
  });
});
